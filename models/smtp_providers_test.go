package models

import (
	"net"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/dhawalhost/leapmailr/sender"
)

var placeholder = regexp.MustCompile(`\{(\w+)\}`)

// hosts fills in every combination of a provider's choices.
func hosts(t *testing.T, p SMTPProvider) []string {
	t.Helper()
	out := []string{p.Host}
	for _, m := range placeholder.FindAllStringSubmatch(p.Host, -1) {
		var values []string
		for _, f := range p.Fields {
			if f.Key != m[1] {
				continue
			}
			for _, o := range f.Options {
				values = append(values, o.Value)
			}
			if f.Default != "" {
				values = append(values, f.Default)
			}
			if !f.Required {
				t.Errorf("%s: %s is part of the server name, so it has to be required", p.ID, f.Key)
			}
		}
		if len(values) == 0 {
			t.Fatalf("%s: nothing fills in %s", p.ID, m[0])
		}
		var next []string
		for _, h := range out {
			for _, v := range values {
				next = append(next, strings.ReplaceAll(h, m[0], v))
			}
		}
		out = next
	}
	return out
}

func TestServerNamesCanBeFilledIn(t *testing.T) {
	for _, p := range GetSMTPProviders() {
		for _, h := range hosts(t, p) {
			if strings.ContainsAny(h, "{} ") {
				t.Errorf("%s: %q", p.ID, h)
			}
			if p.ID == "zoho" && strings.HasPrefix(h, "smtp.") && !sender.SignedIn("me@zohomail.com", sender.Mailbox("zohomail.com"), h, "me@zohomail.com") {
				t.Errorf("a personal Zoho address is refused on %s", h)
			}
			if os.Getenv("CHECK_DNS") != "" && h != "" {
				if _, err := net.LookupHost(h); err != nil {
					t.Error(err)
				}
			}
		}
	}
}
