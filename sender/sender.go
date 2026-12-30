// Package sender decides which addresses a customer may send from. It knows
// about addresses, domains and DNS, and nothing about accounts.
package sender

import (
	"context"
	"errors"
	"net"
	"os"
	"regexp"
	"strings"
	"time"

	"golang.org/x/net/idna"
	"golang.org/x/net/publicsuffix"
)

const (
	recordHost   = "_leapmailr."
	recordPrefix = "leapmailr-verify="
	lookupTime   = 10 * time.Second
)

// ErrDomain means the text is not a domain that someone can own.
var ErrDomain = errors.New("that is not a domain you can own")

// Strict on purpose: anything unusual could be read as another address by the
// provider or the person who gets the email.
var local = regexp.MustCompile("^[A-Za-z0-9.!#$%&'*+/=?^_`{|}~-]{1,64}$")

// Split returns the lowercase address and its domain, or false if the address
// is not a plain name@domain.
func Split(address string) (clean, domain string, ok bool) {
	name, host, found := strings.Cut(address, "@")
	if !found || !local.MatchString(name) {
		return "", "", false
	}
	domain, err := normalize(host)
	if err != nil {
		return "", "", false
	}
	return strings.ToLower(name) + "@" + domain, domain, true
}

func normalize(domain string) (string, error) {
	d, err := idna.Lookup.ToASCII(strings.TrimSuffix(strings.TrimSpace(domain), "."))
	if err != nil || len(d) > 253 || !strings.Contains(d, ".") || net.ParseIP(d) != nil {
		return "", ErrDomain
	}
	return strings.ToLower(d), nil
}

// ParseDomain accepts a domain or an address at it. It refuses names that many
// people share, such as co.uk or github.io.
func ParseDomain(text string) (string, error) {
	d, err := normalize(text[strings.LastIndex(text, "@")+1:])
	if err != nil {
		return "", err
	}
	if _, err := publicsuffix.EffectiveTLDPlusOne(d); err != nil {
		return "", ErrDomain
	}
	return d, nil
}

// Covers lists the domains whose verification is enough for this one: itself
// and every domain above it.
func Covers(domain string) (out []string) {
	for d := domain; ; {
		if _, err := publicsuffix.EffectiveTLDPlusOne(d); err != nil {
			return out
		}
		out = append(out, d)
		_, parent, ok := strings.Cut(d, ".")
		if !ok {
			return out
		}
		d = parent
	}
}

// Record is the TXT record that proves a domain.
func Record(domain, token string) (name, value string) {
	return recordHost + domain, recordPrefix + token
}

// Report is what DNS says about a domain.
type Report struct {
	Found bool // our record is there
	SPF   bool
	DMARC bool
}

func resolver() *net.Resolver {
	server := os.Getenv("DNS_SERVER") // host:port, for example 1.1.1.1:53
	if server == "" {
		return net.DefaultResolver
	}
	return &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, network, server)
	}}
}

// Lookup reads the DNS records of a domain. An error means DNS gave no answer,
// which says nothing about the record.
func Lookup(ctx context.Context, domain, token string) (r Report, err error) {
	ctx, cancel := context.WithTimeout(ctx, lookupTime)
	defer cancel()
	res := resolver()
	has := func(name string, match func(string) bool) (bool, error) {
		// The final dot stops the resolver from trying the server's own search domains.
		records, err := res.LookupTXT(ctx, name+".")
		var dns *net.DNSError
		if errors.As(err, &dns) && dns.IsNotFound {
			return false, nil
		}
		for _, v := range records {
			if match(strings.TrimSpace(v)) {
				return true, nil
			}
		}
		return false, err
	}
	name, value := Record(domain, token)
	if r.Found, err = has(name, func(v string) bool { return v == value }); err != nil {
		return r, err
	}
	// Advice only, so a failed lookup here just means "not found".
	r.SPF, _ = has(domain, func(v string) bool { return strings.HasPrefix(strings.ToLower(v), "v=spf1") })
	isDMARC := func(v string) bool { return strings.HasPrefix(strings.ToLower(v), "v=dmarc1") }
	if r.DMARC, _ = has("_dmarc."+domain, isDMARC); !r.DMARC {
		if org, err := publicsuffix.EffectiveTLDPlusOne(domain); err == nil && org != domain {
			r.DMARC, _ = has("_dmarc."+org, isDMARC)
		}
	}
	return r, nil
}
