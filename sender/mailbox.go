package sender

import (
	"regexp"
	"strings"
)

// Nobody but Google can verify gmail.com. An address at such a company is
// proved by signing in to that company's own server with it, because the
// company checks the password and refuses other senders.
var mailboxes = func() map[string][]string {
	out := map[string][]string{}
	for servers, domains := range map[string]string{
		"smtp.gmail.com smtp.googlemail.com":                     "gmail.com googlemail.com",
		"smtp-mail.outlook.com smtp.office365.com smtp.live.com": "outlook.com outlook.in outlook.fr outlook.de outlook.es outlook.it hotmail.com hotmail.co.uk hotmail.fr hotmail.it hotmail.es live.com live.co.uk live.in msn.com",
		"smtp.mail.yahoo.com":                                    "yahoo.com yahoo.co.in yahoo.in yahoo.co.uk yahoo.fr yahoo.de yahoo.es yahoo.it yahoo.ca yahoo.com.au yahoo.com.br ymail.com rocketmail.com",
		"smtp.mail.me.com":                                       "icloud.com me.com mac.com",
		"smtp.aol.com":                                           "aol.com",
		"smtp.zoho.com smtp.zoho.in smtp.zoho.eu":                "zohomail.com zohomail.in zohomail.eu zoho.com",
		"mail.gmx.com mail.gmx.net":                              "gmx.com gmx.net gmx.de gmx.at gmx.ch gmx.us",
		"smtp.web.de":                                            "web.de",
		"smtp.mail.com":                                          "mail.com",
		"smtp.fastmail.com":                                      "fastmail.com fastmail.fm",
		"smtp.yandex.com smtp.yandex.ru":                         "yandex.com yandex.ru",
		"smtp.rediffmail.com":                                    "rediffmail.com",
		"smtp.protonmail.ch":                                     "proton.me protonmail.com pm.me",
	} {
		for _, d := range strings.Fields(domains) {
			out[d] = strings.Fields(servers)
		}
	}
	return out
}()

// Mailbox returns the servers of a company that gives out personal addresses
// at this domain, or nil if it is an ordinary domain.
func Mailbox(domain string) (servers []string) { return mailboxes[domain] }

// SignedIn reports whether this login proves a personal address.
func SignedIn(address string, servers []string, host, username string) bool {
	name, _, _ := strings.Cut(address, "@")
	if !strings.EqualFold(username, address) && !strings.EqualFold(username, name) {
		return false
	}
	for _, s := range servers {
		if strings.EqualFold(strings.TrimSuffix(host, "."), s) {
			return true
		}
	}
	return false
}

// These companies refuse mail from senders their customer hasn't verified with
// them, so asking for our record too would only repeat it. Add a company here
// only if it does that for every account and every message.
var strict = regexp.MustCompile(`^(smtp(\.eu)?\.sendgrid\.net|email-smtp(-fips)?\.[a-z0-9-]+\.amazonaws\.com|smtp(-broadcasts)?\.postmarkapp\.com|smtp\.resend\.com)$`)

// ChecksSenders reports whether the company behind a server verifies senders itself.
func ChecksSenders(host string) bool {
	return strict.MatchString(strings.ToLower(strings.TrimSuffix(host, ".")))
}
