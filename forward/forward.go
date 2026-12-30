// Package forward hands form messages to other apps: Slack, Discord or any web
// address. To add an app, give it a kind in this file and a function that turns
// a Message into a request.
package forward

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/netguard"
	"github.com/google/uuid"
)

// Message is what a visitor sent through a form.
type Message struct {
	ID         uuid.UUID
	FormID     uuid.UUID
	FormName   string
	Name       string
	Email      string
	Fields     map[string]any
	ReceivedAt time.Time
	Link       string // where the owner can read it
}

// Target is a destination, ready to use.
type Target struct {
	Kind    string
	Address string
	Secret  string
}

// kinds lists the apps. Hosts and path limit where an address may point.
var kinds = map[string]struct {
	name  string
	hosts []string
	path  string
	body  func(Message) any
}{
	models.DestinationSlack:   {"Slack", []string{"hooks.slack.com", "hooks.slack-gov.com"}, "/services/", slackBody},
	models.DestinationDiscord: {"Discord", []string{"discord.com", "discordapp.com", "ptb.discord.com", "canary.discord.com"}, "/api/webhooks/", discordBody},
	models.DestinationWebhook: {"The web address", nil, "", webhookBody},
}

// Check explains what is wrong with an address, in words for the customer.
func Check(kind, address string) error {
	k, ok := kinds[kind]
	if !ok {
		return fmt.Errorf("unknown destination %q", kind)
	}
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" {
		return errors.New("that is not a web address")
	}
	if netguard.AllowPrivate() {
		return nil
	}
	if u.Scheme != "https" {
		return errors.New("the address must start with https://")
	}
	if u.User != nil {
		return errors.New("the address can't contain a username or password")
	}
	if k.hosts == nil {
		return nil
	}
	for _, host := range k.hosts {
		if strings.EqualFold(u.Host, host) && strings.HasPrefix(u.Path, k.path) {
			return nil
		}
	}
	return fmt.Errorf("that is not a %s webhook address. It starts with https://%s%s", k.name, k.hosts[0], k.path)
}

// Error is a failed attempt. Its text is shown to the customer.
type Error struct {
	Reason string
	Final  bool          // trying again won't help
	Wait   time.Duration // the app asked to slow down for this long
}

func (e *Error) Error() string { return e.Reason }

const maxWait = time.Hour

var client = &http.Client{
	Timeout: 10 * time.Second,
	// A redirect could turn the request into something else, so it counts as a failure.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Transport: &http.Transport{ // no Proxy, so nothing gets around netguard
		DialContext:            (&net.Dialer{Timeout: 5 * time.Second, Control: netguard.Control}).DialContext,
		TLSHandshakeTimeout:    5 * time.Second,
		IdleConnTimeout:        30 * time.Second,
		MaxResponseHeaderBytes: 64 << 10,
		ForceAttemptHTTP2:      true,
	},
}

// Send makes one attempt. id stays the same when an attempt is repeated, so
// the receiver can recognise a message it already has.
func (t Target) Send(ctx context.Context, id uuid.UUID, m Message) error {
	if err := Check(t.Kind, t.Address); err != nil {
		return &Error{Reason: err.Error(), Final: true}
	}
	k := kinds[t.Kind]
	body, err := json.Marshal(k.body(m))
	if err != nil {
		return &Error{Reason: "the message can't be converted", Final: true}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.Address, bytes.NewReader(body))
	if err != nil {
		return &Error{Reason: "that is not a web address", Final: true}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "LeapMailr")
	if t.Kind == models.DestinationWebhook {
		now := strconv.FormatInt(time.Now().Unix(), 10)
		req.Header.Set("Idempotency-Key", id.String())
		req.Header.Set("X-Webhook-Timestamp", now)
		req.Header.Set("X-Webhook-Signature", sign(body, now, t.Secret))
	}
	res, err := client.Do(req)
	if err != nil {
		return &Error{Reason: k.name + " " + unreachable(err)}
	}
	defer func() { _ = res.Body.Close() }()
	_, _ = io.CopyN(io.Discard, res.Body, 4<<10) // lets the connection be used again
	return t.verdict(res)
}

// sign uses the format that gokit/webhook checks. That package itself would add
// Redis and tracing to this program.
func sign(body []byte, timestamp, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// unreachable never repeats the address, because it can be a secret.
func unreachable(err error) string {
	var dns *net.DNSError
	var timeout net.Error
	var u *url.Error
	switch {
	case errors.As(err, &dns) && dns.IsNotFound:
		return "has a host name that doesn't exist"
	case errors.As(err, &timeout) && timeout.Timeout():
		return "didn't answer in time"
	case errors.As(err, &u):
		return "could not be reached: " + u.Err.Error()
	}
	return "could not be reached"
}

func (t Target) verdict(res *http.Response) error {
	name, code := kinds[t.Kind].name, res.StatusCode
	switch {
	case code >= 200 && code < 300:
		return nil
	case code == http.StatusTooManyRequests:
		wait, _ := strconv.ParseFloat(res.Header.Get("Retry-After"), 64)
		d := min(maxWait, max(time.Second, time.Duration(min(wait, maxWait.Seconds())*float64(time.Second))))
		return &Error{Reason: name + " is getting too many messages", Wait: d}
	case code >= 300 && code < 400:
		return &Error{Reason: name + " redirects somewhere else. Use the final address instead", Final: true}
	case code == http.StatusGone:
		return &Error{Reason: name + " no longer accepts messages there (410)", Final: true}
	case t.Kind != models.DestinationWebhook && (code == http.StatusForbidden || code == http.StatusNotFound || code == http.StatusUnauthorized):
		return &Error{Reason: fmt.Sprintf("%s doesn't know this webhook any more, or doesn't allow it to post (%d)", name, code), Final: true}
	case t.Kind != models.DestinationWebhook && code >= 400 && code < 500 && code != http.StatusRequestTimeout:
		return &Error{Reason: fmt.Sprintf("%s refused the message (%d)", name, code), Final: true}
	}
	// Someone's own server may answer with any error while it is being fixed.
	return &Error{Reason: fmt.Sprintf("%s answered with an error (%d)", name, code)}
}
