// Package inbound reads the emails that people send back.
package inbound

import (
	"bytes"
	"encoding/base64"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"

	"golang.org/x/net/html/charset"
)

const (
	maxDepth = 8  // parts inside parts
	maxParts = 50 // in the whole email
)

// Email is the useful part of a received email.
type Email struct {
	From, Name  string
	Subject     string
	MessageID   string
	Text        string // what the person wrote, without the email they answered
	Attachments int
	Automatic   bool // an out-of-office answer, a bounce or a mailing list
}

// Parse reads a raw email.
func Parse(raw []byte) (*Email, error) {
	m, err := mail.ReadMessage(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	words := mime.WordDecoder{CharsetReader: charset.NewReaderLabel}
	from, err := (&mail.AddressParser{WordDecoder: &words}).Parse(m.Header.Get("From"))
	if err != nil {
		return nil, errors.New("the sender is missing")
	}
	e := &Email{From: from.Address, Name: from.Name, MessageID: strings.Trim(strings.TrimSpace(m.Header.Get("Message-Id")), "<>"), Automatic: automatic(m.Header, from.Address)}
	if e.Subject, err = words.DecodeHeader(m.Header.Get("Subject")); err != nil {
		e.Subject = m.Header.Get("Subject")
	}
	r := reader{}
	r.read(textproto.MIMEHeader(m.Header), m.Body, 0)
	e.Attachments = r.attachments
	plain := strings.TrimSpace(r.plain)
	if plain == "" {
		plain = htmlText(r.html)
	}
	e.Text = strings.TrimSpace(withoutQuote(plain))
	return e, nil
}

func automatic(h mail.Header, from string) bool {
	if v := strings.ToLower(strings.TrimSpace(h.Get("Auto-Submitted"))); v != "" && v != "no" {
		return true
	}
	switch strings.ToLower(h.Get("Precedence")) {
	case "bulk", "junk", "list", "auto_reply":
		return true
	}
	local, _, _ := strings.Cut(strings.ToLower(from), "@")
	return h.Get("X-Autoreply") != "" || h.Get("X-Autorespond") != "" || h.Get("List-Id") != "" || h.Get("Return-Path") == "<>" ||
		local == "mailer-daemon" || local == "postmaster"
}

// reader collects the first plain and the first HTML version of the content.
type reader struct {
	plain, html        string
	attachments, parts int
}

func (r *reader) read(h textproto.MIMEHeader, body io.Reader, depth int) {
	if r.parts++; r.parts > maxParts || depth > maxDepth {
		return
	}
	kind, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil {
		kind, params = "text/plain", nil
	}
	if strings.HasPrefix(kind, "multipart/") && params["boundary"] != "" {
		for mr := multipart.NewReader(body, params["boundary"]); ; {
			p, err := mr.NextRawPart()
			if err != nil {
				return
			}
			r.read(p.Header, p, depth+1)
		}
	}
	disposition, details, _ := mime.ParseMediaType(h.Get("Content-Disposition"))
	inlinePicture := disposition == "inline" || h.Get("Content-Id") != ""
	if disposition == "attachment" || details["filename"] != "" || !strings.HasPrefix(kind, "text/") {
		if !inlinePicture || disposition == "attachment" {
			r.attachments++
		}
		return
	}
	text := decode(body, h.Get("Content-Transfer-Encoding"), params["charset"])
	switch {
	case kind == "text/html" && r.html == "":
		r.html = text
	case kind == "text/plain" && r.plain == "":
		r.plain = text
	}
}

func decode(body io.Reader, encoding, set string) string {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "base64":
		body = base64.NewDecoder(base64.StdEncoding, body)
	case "quoted-printable":
		body = quotedprintable.NewReader(body)
	}
	if set != "" {
		if converted, err := charset.NewReaderLabel(set, body); err == nil {
			body = converted
		}
	}
	b, _ := io.ReadAll(body) // keep what was readable
	return strings.ReplaceAll(strings.ToValidUTF8(string(b), "\uFFFD"), "\x00", "")
}
