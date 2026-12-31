// Package message turns templates into finished emails.
package message

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"
	"time"

	"github.com/dhawalhost/leapmailr/models"
	"github.com/google/uuid"
)

// Message is everything needed to build one email.
type Message struct {
	FromEmail, FromName string
	ToEmail, ToName     string
	ReplyTo             string
	Subject, HTML, Text string
	MessageID           string
	UnsubscribeURL      string
	Attachments         []models.EmailAttachment
	References          []string // the emails this one answers, oldest first
}

func cleanHeader(s string) string { return strings.TrimSpace(lineBreaks.Replace(s)) }

func formatAddress(name, email string) string {
	return (&mail.Address{Name: cleanHeader(name), Address: cleanHeader(email)}).String()
}

// Build returns the email as it is sent over the wire.
func Build(m Message) ([]byte, error) {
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
	if n := len(m.References); n > 0 {
		header("In-Reply-To", "<"+m.References[n-1]+">")
		header("References", "<"+strings.Join(m.References, ">\r\n <")+">")
	}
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
func bodyPart(m Message) (textproto.MIMEHeader, []byte, error) {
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

func writeBase64(w io.Writer, content []byte) error {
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

// NewID returns a Message-ID in the sender's domain.
func NewID(from string) string {
	domain := "leapmailr.local"
	if i := strings.LastIndex(from, "@"); i >= 0 && i < len(from)-1 {
		domain = cleanHeader(from[i+1:])
	}
	return uuid.NewString() + "@" + domain
}
