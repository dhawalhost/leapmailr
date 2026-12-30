package sender

import (
	"slices"
	"testing"
)

func TestSplit(t *testing.T) {
	for in, want := range map[string]string{
		"Hello@Example.COM":            "hello@example.com|example.com",
		"a+b@news.example.com":         "a+b@news.example.com|news.example.com",
		"x@bücher.de":                  "x@xn--bcher-kva.de|xn--bcher-kva.de",
		"x@example.com.":               "x@example.com|example.com",
		`"a@bank.com"@example.com`:     "",
		"ceo@bank.com,x@example.com":   "",
		"<ceo@bank.com> x@example.com": "",
		"x@bank.com@example.com":       "",
		"x@example.com\r\nBcc: y":      "",
		"x@example.com (y)":            "",
		"x@localhost":                  "",
		"x@[127.0.0.1]":                "",
		"x@127.0.0.1":                  "",
		"@example.com":                 "",
		"x@":                           "",
		"":                             "",
	} {
		clean, domain, ok := Split(in)
		got := clean + "|" + domain
		if !ok {
			got = ""
		}
		if got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestCovers(t *testing.T) {
	for in, want := range map[string][]string{
		"a.b.example.co.uk": {"a.b.example.co.uk", "b.example.co.uk", "example.co.uk"},
		"example.com":       {"example.com"},
		"me.github.io":      {"me.github.io"},
		"github.io":         nil,
		"co.uk":             nil,
	} {
		if got := Covers(in); !slices.Equal(got, want) {
			t.Errorf("%s: %v", in, got)
		}
	}
}

func TestChecksSenders(t *testing.T) {
	for host, want := range map[string]bool{
		"smtp.sendgrid.net": true, "SMTP.SendGrid.net.": true, "smtp.eu.sendgrid.net": true, "email-smtp.ap-south-1.amazonaws.com": true,
		"smtp.postmarkapp.com": true, "smtp-broadcasts.postmarkapp.com": true, "smtp.resend.com": true,
		"smtp.mailgun.org": false, "smtp-relay.brevo.com": false, "smtp.sendgrid.net.evil.test": false, "evil-smtp.resend.com": false,
		"ec2-1-2-3-4.compute-1.amazonaws.com": false, "email-smtp.x.evil.amazonaws.com": false, "": false,
	} {
		if got := ChecksSenders(host); got != want {
			t.Errorf("%q: %v", host, got)
		}
	}
}

func TestPersonalAddressNeedsItsOwnServer(t *testing.T) {
	gmail := Mailbox("gmail.com")
	for _, c := range []struct {
		host, username string
		ok             bool
	}{
		{"smtp.gmail.com", "Me@gmail.com", true},
		{"SMTP.gmail.com.", "me", true},
		{"smtp.gmail.com", "other@gmail.com", false},
		{"smtp.gmail.com", "", false},
		{"smtp.gmail.com.evil.test", "me@gmail.com", false},
		{"smtp.sendgrid.net", "me@gmail.com", false},
	} {
		if got := SignedIn("me@gmail.com", gmail, c.host, c.username); got != c.ok {
			t.Errorf("%+v", c)
		}
	}
	if Mailbox("example.com") != nil {
		t.Error("example.com is not a mailbox company")
	}
}
