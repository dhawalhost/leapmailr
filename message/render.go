package message

import (
	"errors"
	"fmt"
	htmltemplate "html/template"
	"regexp"
	"strings"
	texttemplate "text/template"

	"github.com/google/uuid"
)

var (
	// {{name}} is accepted as a shorthand for {{.name}}.
	bareVariable = regexp.MustCompile(`\{\{\s*([A-Za-z_]\w*)\s*\}\}`)
	fieldName    = regexp.MustCompile(`\.([A-Za-z_]\w*)`)
	listName     = regexp.MustCompile(`\{\{-?\s*range\s+(?:\$\w+\s*(?:,\s*\$\w+\s*)?:=\s*)?\.([A-Za-z_]\w*)`)
	// Outlook conditional comments. html/template removes comments, so these
	// are swapped for markers while rendering.
	outlookComment = regexp.MustCompile(`(?i)<!--\[if [^\]]*\]>(?:<!-->|-->)?|(?:<!--)?<!\[endif\]-->`)
	lineBreaks     = strings.NewReplacer("\r", " ", "\n", " ", "\x00", "")
)

var templateKeywords = map[string]bool{"end": true, "else": true, "if": true, "range": true, "with": true, "break": true, "continue": true}

func normaliseTemplate(src string) string {
	return bareVariable.ReplaceAllStringFunc(src, func(m string) string {
		name := bareVariable.FindStringSubmatch(m)[1]
		if templateKeywords[name] {
			return m
		}
		return "{{." + name + "}}"
	})
}

// withDefaults makes variables that the caller left out render as empty.
func withDefaults(src string, params map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(params))
	for k, v := range params {
		if v == nil {
			v = ""
		}
		out[k] = v
	}
	for _, m := range fieldName.FindAllStringSubmatch(src, -1) {
		if _, ok := out[m[1]]; !ok {
			out[m[1]] = ""
		}
	}
	// {{range}} can go over a missing value, but not over an empty text.
	for _, m := range listName.FindAllStringSubmatch(src, -1) {
		if out[m[1]] == "" {
			delete(out, m[1])
		}
	}
	return out
}

func renderText(src string, params map[string]interface{}) (string, error) {
	src = normaliseTemplate(src)
	t, err := texttemplate.New("text").Funcs(safeFuncs()).Parse(src)
	if err != nil {
		return "", err
	}
	for _, named := range t.Templates() {
		countSteps(named.Tree)
	}
	b := newLimited()
	if err := t.Execute(b, withDefaults(src, params)); err != nil {
		return "", err
	}
	return b.String(), nil
}

// renderHTML escapes every value for the place it appears in, so a form
// visitor can't inject markup into someone's email.
func renderHTML(src string, params map[string]interface{}) (string, error) {
	src = normaliseTemplate(src)
	prefix := "LMX" + strings.ReplaceAll(uuid.NewString(), "-", "") + "X"
	var comments []string
	src = outlookComment.ReplaceAllStringFunc(src, func(m string) string {
		comments = append(comments, m)
		return fmt.Sprintf("%s%dX", prefix, len(comments)-1)
	})
	t, err := htmltemplate.New("html").Funcs(safeFuncs()).Parse(src)
	if err != nil {
		return "", err
	}
	for _, named := range t.Templates() {
		countSteps(named.Tree)
	}
	b := newLimited()
	if err := t.Execute(b, withDefaults(src, params)); err != nil {
		return "", err
	}
	out := b.String()
	for i, c := range comments {
		out = strings.Replace(out, fmt.Sprintf("%s%dX", prefix, i), c, 1)
	}
	return out, nil
}

// Content is the part of an email that a template describes.
type Content struct{ Subject, HTML, Text string }

// Clean prepares content that isn't a template.
func Clean(c Content) Content {
	c.Subject = cleanHeader(c.Subject)
	return c
}

// Render fills in a template. Variables without a value become empty.
func Render(t Content, params map[string]interface{}) (Content, error) {
	var out Content
	var err error
	if out.Subject, err = renderText(t.Subject, params); err != nil {
		return out, fmt.Errorf("subject: %w", err)
	}
	out.Subject = cleanHeader(out.Subject)
	if out.HTML, err = renderHTML(t.HTML, params); err != nil {
		return out, fmt.Errorf("HTML content: %w", err)
	}
	if out.Text, err = renderText(t.Text, params); err != nil {
		return out, fmt.Errorf("text content: %w", err)
	}
	if out.HTML == "" && out.Text == "" {
		return out, errors.New("the template has no content")
	}
	return out, nil
}
