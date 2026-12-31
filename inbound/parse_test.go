package inbound

import (
	"strings"
	"testing"
)

func read(t *testing.T, raw string) *Email {
	t.Helper()
	e, err := Parse([]byte(strings.ReplaceAll(raw, "\n", "\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestParse(t *testing.T) {
	e := read(t, `From: =?utf-8?q?Zo=C3=AB?= <zoe@example.com>
Subject: =?iso-8859-1?q?Re:_caf=E9?=
Message-ID: <a1@example.com>
Content-Type: multipart/mixed; boundary=x

--x
Content-Type: multipart/alternative; boundary=y

--y
Content-Type: text/plain; charset=iso-8859-1
Content-Transfer-Encoding: quoted-printable

Yes, two caf=E9 tables please.
Thanks

On Wed, 30 Dec 2026 at 12:00, Fern and Kiln
<hello@fernandkiln.com> wrote:

> Which one?
> > Older
--y
Content-Type: text/html; charset=utf-8

<p>other</p>
--y--
--x
Content-Type: application/pdf
Content-Disposition: attachment; filename="a.pdf"

x
--x
Content-Type: image/png
Content-ID: <logo>

x
--x--
`)
	if e.From != "zoe@example.com" || e.Name != "Zoë" || e.Subject != "Re: café" || e.MessageID != "a1@example.com" || e.Text != "Yes, two café tables please.\nThanks" || e.Attachments != 1 || e.Automatic {
		t.Fatalf("%+v", e)
	}
}

func TestHTMLOnly(t *testing.T) {
	e := read(t, `From: a@example.com
Content-Type: text/html; charset=utf-8

<html><head><style>p{}</style></head><body><div>Hello&nbsp;there</div><p>Two &lt;b&gt;
lines</p><script>x()</script><div class="gmail_quote">On … wrote: old</div></body></html>
`)
	if e.Text != "Hello there\nTwo <b> lines" {
		t.Fatalf("%q", e.Text)
	}
}

func TestQuotes(t *testing.T) {
	for in, want := range map[string]string{
		"Fine.\n\n-----Original Message-----\nFrom: x":                      "Fine.",
		"Answers:\n> one?\nyes\n> two?\nno":                                 "Answers:\n> one?\nyes\n> two?\nno",
		"On Monday I will come:\nat nine":                                   "On Monday I will come:\nat nine",
		"> only a quote":                                                    "> only a quote",
		"Ja\n\nAm 30.12.2026 um 12:00 schrieb Laden:\n> Frage":              "Ja",
		"Ok\n________________________________\nFrom: Shop\nSent: Wednesday": "Ok",
	} {
		if got := strings.TrimSpace(withoutQuote(in)); got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
}

func TestAutomatic(t *testing.T) {
	for _, h := range []string{"Auto-Submitted: auto-replied", "Precedence: bulk", "List-Id: <x>", "Return-Path: <>"} {
		if !read(t, "From: a@example.com\n"+h+"\n\nx\n").Automatic {
			t.Error(h)
		}
	}
	if !read(t, "From: MAILER-DAEMON@example.com\n\nx\n").Automatic || read(t, "From: a@example.com\nAuto-Submitted: no\n\nx\n").Automatic {
		t.Error("wrong")
	}
	if _, err := Parse([]byte("Subject: x\r\n\r\ny")); err == nil {
		t.Error("an email without a sender was accepted")
	}
}

func FuzzParse(f *testing.F) {
	f.Add([]byte("From: a@b.c\r\nContent-Type: multipart/mixed; boundary=x\r\n\r\n--x\r\n\r\nhi\r\n--x--"))
	f.Fuzz(func(_ *testing.T, b []byte) { _, _ = Parse(b) })
}
