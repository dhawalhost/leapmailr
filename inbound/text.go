package inbound

import (
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

var (
	manyLines = regexp.MustCompile(`\n{3,}`)
	wrote     = regexp.MustCompile(`(?s)^(On|Am|Le|El|Il|Op|Em) .{5,300}:$`)
	outlook   = regexp.MustCompile(`^-{3,} ?(Original Message|Forwarded message|Ursprüngliche Nachricht|Message d'origine) ?-{3,}$|^_{20,}$`)
)

// withoutQuote drops the email that was answered, which mail programs copy
// below the answer. If nothing would be left, it keeps everything.
func withoutQuote(s string) string {
	lines := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	end := len(lines)
	for i, l := range lines {
		if outlook.MatchString(strings.TrimSpace(l)) {
			end = i
			break
		}
		// "On Monday, Asha wrote:" can run over up to three lines.
		if head := strings.TrimSpace(l); head != "" {
			for n := i; n < min(i+3, len(lines)); n++ {
				if n > i {
					head += " " + strings.TrimSpace(lines[n])
				}
				if wrote.MatchString(head) && quoteFollows(lines[n+1:]) {
					end = i
					break
				}
			}
		}
		if end == i {
			break
		}
	}
	for end > 0 && (strings.TrimSpace(lines[end-1]) == "" || strings.HasPrefix(lines[end-1], ">")) {
		end--
	}
	if kept := strings.TrimSpace(strings.Join(lines[:end], "\n")); kept != "" {
		return kept
	}
	return s
}

func quoteFollows(lines []string) bool {
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			return strings.HasPrefix(l, ">")
		}
	}
	return true
}

var blocks = map[string]bool{"p": true, "div": true, "br": true, "li": true, "tr": true, "h1": true, "h2": true, "h3": true, "h4": true, "table": true, "ul": true, "ol": true}

// htmlText returns the words of an HTML email. Quoted emails are left out.
func htmlText(s string) string {
	root, err := html.Parse(strings.NewReader(s))
	if err != nil {
		return ""
	}
	var b strings.Builder
	var walk func(n *html.Node, depth int)
	walk = func(n *html.Node, depth int) {
		if depth > 200 {
			return
		}
		if n.Type == html.TextNode {
			b.WriteString(strings.Join(strings.FieldsFunc(n.Data, func(r rune) bool { return r == '\n' || r == '\r' || r == '\t' }), " "))
			return
		}
		if n.Type == html.ElementNode {
			switch n.Data {
			case "script", "style", "head", "title", "blockquote":
				return
			}
			for _, a := range n.Attr {
				if a.Key == "class" && strings.Contains(a.Val, "gmail_quote") || a.Key == "id" && (a.Val == "divRplyFwdMsg" || a.Val == "appendonsend") {
					return
				}
			}
			if blocks[n.Data] {
				b.WriteString("\n")
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, depth+1)
		}
	}
	walk(root, 0)
	lines := strings.Split(b.String(), "\n")
	for i := range lines {
		lines[i] = strings.TrimSpace(strings.ReplaceAll(lines[i], "\u00a0", " "))
	}
	return strings.TrimSpace(manyLines.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}
