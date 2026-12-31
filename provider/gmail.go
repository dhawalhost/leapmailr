package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"net/textproto"
	"strings"
)

// Gmail is the kind of a Google mailbox that was connected with a button. It is
// reached through Google's API, which can be allowed to send and nothing else.
const Gmail = "gmail"

// ErrDisconnected means Google no longer accepts the connection.
var ErrDisconnected = errors.New("google no longer accepts this connection, connect Gmail again")

// GmailAPI is what the Gmail sender needs from the rest of the app.
type GmailAPI struct {
	// Token returns an access token, or ErrDisconnected.
	Token   func(ctx context.Context, refreshToken string) (string, error)
	Address func() string
}

var (
	gmailAPI  GmailAPI
	gmailHTTP = &http.Client{Timeout: sendTimeout}
)

// UseGmail connects the Gmail sender. Call it once, before anything is sent.
func UseGmail(api GmailAPI) { gmailAPI = api }

type gmailSender struct{ address, refreshToken string }

func newGmail(settings map[string]interface{}) (Sender, error) {
	address, _ := settings["email"].(string)
	token, _ := settings["refresh_token"].(string)
	if address == "" || token == "" {
		return nil, errors.New("connect Gmail again")
	}
	return gmailSender{address, token}, nil
}

func (s gmailSender) Send(ctx context.Context, m Envelope) error {
	fail := func(o Outcome, stage string, err error) error { return &Error{Outcome: o, Stage: stage, Err: err} }
	refused := func(err error) error { // looks like a refused SMTP login, so the owner is told straight away
		return fail(Unavailable, "authentication", &textproto.Error{Code: 535, Msg: err.Error()})
	}
	if gmailAPI.Token == nil {
		return fail(Unavailable, "configuration", errors.New("gmail is not set up on this server"))
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	token, err := gmailAPI.Token(ctx, s.refreshToken)
	if errors.Is(err, ErrDisconnected) {
		return refused(err)
	}
	if err != nil {
		return fail(Unavailable, "connect", err)
	}

	// The recipient is only in the headers here, which message.Build writes.
	wrote := false
	trace := &httptrace.ClientTrace{WroteHeaders: func() { wrote = true }}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodPost, gmailAPI.Address()+"?uploadType=media", bytes.NewReader(m.Data))
	if err != nil {
		return fail(Unavailable, "configuration", err)
	}
	req.GetBody = nil // never sent twice by the HTTP client itself
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "message/rfc822")
	if m.OnTransmit != nil {
		if err := m.OnTransmit(); err != nil {
			return fail(Unavailable, "message", err)
		}
	}
	res, err := gmailHTTP.Do(req)
	if err != nil {
		if wrote {
			return fail(Unconfirmed, "message", err)
		}
		return fail(Unavailable, "connect", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode == http.StatusOK {
		return nil
	}
	var answer struct {
		Error struct {
			Message string `json:"message"`
			Errors  []struct {
				Reason string `json:"reason"`
			} `json:"errors"`
		} `json:"error"`
	}
	_ = json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&answer)
	reason := ""
	if len(answer.Error.Errors) > 0 {
		reason = answer.Error.Errors[0].Reason
	}
	problem := fmt.Errorf("gmail answered %d: %s", res.StatusCode, answer.Error.Message)
	switch {
	case res.StatusCode == http.StatusTooManyRequests, res.StatusCode == http.StatusServiceUnavailable, strings.Contains(strings.ToLower(reason), "limitexceeded"):
		return fail(Unavailable, "sender", problem)
	case res.StatusCode == http.StatusUnauthorized, res.StatusCode == http.StatusForbidden:
		return refused(problem)
	case res.StatusCode >= 500:
		return fail(Unconfirmed, "message", problem)
	}
	return fail(Rejected, "message", problem)
}
