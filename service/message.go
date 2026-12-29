package service

import (
	"bytes"
	"encoding/base64"
	"fmt"
	htmltemplate "html/template"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"regexp"
	"strings"
	texttemplate "text/template"
	"time"

	"github.com/dhawalhost/leapmailr/models"
	"github.com/google/uuid"
)

var (
	// {{name}} is accepted as a shorthand for {{.name}}.
	bareVariable = regexp.MustCompile(`\{\{\s*([A-Za-z_]\w*)\s*\}\}`)
	fieldName    = regexp.MustCompile(`\.([A-Za-z_]\w*)`)
	// Outlook conditional comments. html/template removes comments, so these
	// are swapped for markers while rendering.
	outlookComment = regexp.MustCompile(`(?i)<!--\[if [^\]]*\]>(?:<!-->|-->)?|(?:<!--)?<!\[endif\]-->`)
	lineBreaks     = strings.NewReplacer("\r", " ", "\n", " ", "\x00", "")
)

var templateKeywords = map[string]bool{"end": true, "else": true, "break": true, "continue": true}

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
	return out
}

func renderText(src string, params map[string]interface{}) (string, error) {
	src = normaliseTemplate(src)
	t, err := texttemplate.New("text").Parse(src)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	if err := t.Execute(&b, withDefaults(src, params)); err != nil {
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
	t, err := htmltemplate.New("html").Parse(src)
	if err != nil {
		return "", err
	}
	var b bytes.Buffer
	if err := t.Execute(&b, withDefaults(src, params)); err != nil {
		return "", err
	}
	out := b.String()
	for i, c := range comments {
		out = strings.Replace(out, fmt.Sprintf("%s%dX", prefix, i), c, 1)
	}
	return out, nil
}

type renderedEmail struct{ Subject, HTML, Text string }

func renderEmail(t models.Template, subject string, params map[string]interface{}) (renderedEmail, error) {
	var out renderedEmail
	var err error
	if subject == "" {
		subject = t.Subject
	}
	if out.Subject, err = renderText(subject, params); err != nil {
		return out, fmt.Errorf("subject: %w", err)
	}
	out.Subject = strings.TrimSpace(lineBreaks.Replace(out.Subject))
	if out.HTML, err = renderHTML(t.HTMLContent, params); err != nil {
		return out, fmt.Errorf("HTML content: %w", err)
	}
	if out.Text, err = renderText(t.TextContent, params); err != nil {
		return out, fmt.Errorf("text content: %w", err)
	}
	if out.HTML == "" && out.Text == "" {
		return out, fmt.Errorf("the template has no content")
	}
	return out, nil
}

// outgoing is everything needed to build one message.
type outgoing struct {
	FromEmail, FromName string
	ToEmail, ToName     string
	ReplyTo             string
	Subject, HTML, Text string
	MessageID           string
	UnsubscribeURL      string
	Attachments         []models.EmailAttachment
}

func cleanHeader(s string) string { return strings.TrimSpace(lineBreaks.Replace(s)) }

func formatAddress(name, email string) string {
	return (&mail.Address{Name: cleanHeader(name), Address: cleanHeader(email)}).String()
}

func buildMessage(m outgoing) ([]byte, error) {
	var b bytes.Buffer
	header := func(k, v string) { fmt.Fprintf(&b, "%s: %s\r\n", k, cleanHeader(v)) }

	header("From", formatAddress(m.FromName, m.FromEmail))
	header("To", formatAddress(m.ToName, m.ToEmail))
	if m.ReplyTo != "" {
		header("Reply-To", formatAddress("", m.ReplyTo))
	}
	header("Subject", mime.QEncoding.Encode("utf-8", cleanHeader(m.Subject)))
	header("Date", time.Now().Format(time.RFC1123Z))
	header("Message-ID", "<"+m.MessageID+">")
	if m.UnsubscribeURL != "" {
		header("List-Unsubscribe", "<"+m.UnsubscribeURL+">")
		header("List-Unsubscribe-Post", "List-Unsubscribe=One-Click")
	}
	header("MIME-Version", "1.0")

	if len(m.Attachments) == 0 {
		h, body, err := bodyPart(m)
		if err != nil {
			return nil, err
		}
		for _, k := range []string{"Content-Type", "Content-Transfer-Encoding"} {
			if v := h.Get(k); v != "" {
				header(k, v)
			}
		}
		b.WriteString("\r\n")
		b.Write(body)
		return b.Bytes(), nil
	}

	mw := multipart.NewWriter(&b)
	header("Content-Type", fmt.Sprintf("multipart/mixed; boundary=%q", mw.Boundary()))
	b.WriteString("\r\n")
	h, body, err := bodyPart(m)
	if err != nil {
		return nil, err
	}
	w, err := mw.CreatePart(h)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(body); err != nil {
		return nil, err
	}
	for _, a := range m.Attachments {
		mediaType, params, err := mime.ParseMediaType(a.ContentType)
		if err != nil {
			mediaType, params = "application/octet-stream", map[string]string{}
		}
		h := textproto.MIMEHeader{}
		h.Set("Content-Type", mime.FormatMediaType(mediaType, params))
		h.Set("Content-Transfer-Encoding", "base64")
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": cleanHeader(a.Filename)}))
		w, err := mw.CreatePart(h)
		if err != nil {
			return nil, err
		}
		if err := writeBase64(w, a.Content); err != nil {
			return nil, err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// bodyPart returns the text, the HTML, or both as alternatives.
func bodyPart(m outgoing) (textproto.MIMEHeader, []byte, error) {
	h := textproto.MIMEHeader{}
	if m.HTML == "" || m.Text == "" {
		kind, content := "text/html", m.HTML
		if m.HTML == "" {
			kind, content = "text/plain", m.Text
		}
		body, err := quotedPrintable(content)
		h.Set("Content-Type", kind+"; charset=utf-8")
		h.Set("Content-Transfer-Encoding", "quoted-printable")
		return h, body, err
	}
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	h.Set("Content-Type", fmt.Sprintf("multipart/alternative; boundary=%q", mw.Boundary()))
	for _, p := range [][2]string{{"text/plain", m.Text}, {"text/html", m.HTML}} {
		ph := textproto.MIMEHeader{}
		ph.Set("Content-Type", p[0]+"; charset=utf-8")
		ph.Set("Content-Transfer-Encoding", "quoted-printable")
		w, err := mw.CreatePart(ph)
		if err != nil {
			return nil, nil, err
		}
		body, err := quotedPrintable(p[1])
		if err != nil {
			return nil, nil, err
		}
		if _, err := w.Write(body); err != nil {
			return nil, nil, err
		}
	}
	err := mw.Close()
	return h, b.Bytes(), err
}

func quotedPrintable(s string) ([]byte, error) {
	var b bytes.Buffer
	w := quotedprintable.NewWriter(&b)
	if _, err := w.Write([]byte(s)); err != nil {
		return nil, err
	}
	err := w.Close()
	return b.Bytes(), err
}

func writeBase64(w interface{ Write([]byte) (int, error) }, content []byte) error {
	enc := base64.StdEncoding.EncodeToString(content)
	for len(enc) > 0 {
		n := min(76, len(enc))
		if _, err := w.Write([]byte(enc[:n] + "\r\n")); err != nil {
			return err
		}
		enc = enc[n:]
	}
	return nil
}
