package forward

import (
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// webhookBody is a public format. Only add to it.
func webhookBody(m Message) any {
	return map[string]any{
		"event":       "form.message",
		"id":          m.ID,
		"form":        map[string]any{"id": m.FormID, "name": m.FormName},
		"name":        m.Name,
		"email":       m.Email,
		"fields":      m.Fields,
		"received_at": m.ReceivedAt.UTC().Format(time.RFC3339),
	}
}

const (
	maxAnswers  = 20
	slackText   = 2900 // Slack allows 3000 in a section
	discordText = 3800 // Discord allows 4096 in a description
)

func slackBody(m Message) any {
	esc := func(r rune) string {
		switch r { // this also turns <!channel> and other commands into plain text
		case '&':
			return "&amp;"
		case '<':
			return "&lt;"
		case '>':
			return "&gt;"
		}
		return string(r)
	}
	text := func(s string) map[string]any { return map[string]any{"type": "mrkdwn", "text": s, "verbatim": true} }
	blocks := []any{map[string]any{"type": "header", "text": map[string]any{"type": "plain_text", "text": fit(title(m), 150, nil)}}}
	list, more := answers(m)
	for _, a := range list {
		blocks = append(blocks, map[string]any{"type": "section", "text": text("*" + fit(a.label, 100, esc) + "*\n" + fit(a.value, slackText-600, esc))})
	}
	last := ""
	if more > 0 {
		last = fmt.Sprintf("%d more in LeapMailr. ", more)
	}
	blocks = append(blocks, map[string]any{"type": "context", "elements": []any{text(last + "<" + m.Link + "|Open in LeapMailr>")}})
	return map[string]any{"text": fit(title(m), 300, esc), "blocks": blocks}
}

func discordBody(m Message) any {
	esc := func(r rune) string {
		if strings.ContainsRune("\\*[]`~|", r) { // no links that hide where they go
			return "\\" + string(r)
		}
		return string(r)
	}
	var b strings.Builder
	room := discordText
	list, more := answers(m)
	for i, a := range list {
		if room < 300 {
			more += len(list) - i
			break
		}
		part := "**" + fit(a.label, 100, esc) + "**\n" + fit(a.value, room-250, esc) + "\n\n"
		room -= length(part)
		b.WriteString(part)
	}
	if more > 0 {
		fmt.Fprintf(&b, "%d more in LeapMailr.", more)
	}
	return map[string]any{
		"allowed_mentions": map[string]any{"parse": []string{}},
		"embeds": []any{map[string]any{"title": fit(title(m), 250, esc), "url": m.Link, "description": strings.TrimSpace(b.String()),
			"timestamp": m.ReceivedAt.UTC().Format(time.RFC3339)}},
	}
}

func title(m Message) string {
	who := m.Name
	if who == "" {
		who = m.Email
	}
	if who == "" {
		return "New message in " + m.FormName
	}
	return "New message from " + who + " in " + m.FormName
}

type answer struct{ label, value string }

// answers lists the filled-in fields: who it is first, then by name. The second
// result is how many were left out.
func answers(m Message) (out []answer, more int) {
	rank := func(k string) int {
		switch strings.ToLower(k) {
		case "name", "from_name", "full_name":
			return 0
		case "email", "from_email":
			return 1
		}
		return 2
	}
	keys := make([]string, 0, len(m.Fields))
	for k, v := range m.Fields {
		if v != nil && strings.TrimSpace(fmt.Sprint(v)) != "" {
			keys = append(keys, k)
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if a, b := rank(keys[i]), rank(keys[j]); a != b {
			return a < b
		}
		return keys[i] < keys[j]
	})
	if len(keys) > maxAnswers {
		more, keys = len(keys)-maxAnswers, keys[:maxAnswers]
	}
	for _, k := range keys {
		value := fmt.Sprint(m.Fields[k])
		switch v := m.Fields[k].(type) {
		case bool:
			value = map[bool]string{true: "Yes", false: "No"}[v]
		case float64:
			value = fmt.Sprintf("%v", v)
			if v == float64(int64(v)) {
				value = fmt.Sprintf("%d", int64(v))
			}
		}
		label := strings.TrimSpace(strings.NewReplacer("_", " ", "-", " ").Replace(k))
		if label == "" {
			label = k
		}
		r, n := utf8.DecodeRuneInString(label)
		out = append(out, answer{string(unicode.ToUpper(r)) + label[n:], strings.TrimSpace(value)})
	}
	return out, more
}

// length counts the way Slack and Discord do, where an emoji is two characters.
func length(s string) (n int) {
	for _, r := range s {
		n += utf16.RuneLen(r)
	}
	return n
}

// fit escapes s and cuts it to at most limit characters, never inside an escape.
func fit(s string, limit int, esc func(rune) string) string {
	var b strings.Builder
	used := 0
	for _, r := range s {
		part := string(r)
		if esc != nil {
			part = esc(r)
		}
		if n := length(part); used+n <= limit-1 {
			used += n
			b.WriteString(part)
			continue
		}
		return b.String() + "…"
	}
	return b.String()
}
