// Package provider hands finished emails to email providers.
//
// To add one that isn't reached over SMTP, implement Sender and return it from
// New. Nothing outside this package needs to change.
package provider

import (
	"context"
	"errors"
	"net/textproto"
	"strings"
)

// Sender hands one email to a provider. A failure should be an *Error, so the
// caller knows whether it is safe to try again elsewhere.
type Sender interface {
	Send(ctx context.Context, m Envelope) error
}

// Envelope is a finished email and its addresses.
type Envelope struct {
	From, To string
	Data     []byte
	// OnTransmit, if set, runs just before the message itself is handed over.
	OnTransmit func() error
}

// Outcome decides what happens after an attempt: stop, fail over or retry.
type Outcome string

// The names are stored with each attempt.
const (
	Sent        Outcome = "sent"
	Unavailable Outcome = "provider_error" // nothing was accepted: safe to try another provider or retry
	Rejected    Outcome = "rejected"       // the message or recipient was refused for good
	Unconfirmed Outcome = "unconfirmed"    // the body was sent but no answer came back: retrying could duplicate it
)

// Error is a failed attempt.
type Error struct {
	Outcome Outcome
	Stage   string
	Err     error
}

func (e *Error) Error() string { return e.Stage + ": " + e.Err.Error() }
func (e *Error) Unwrap() error { return e.Err }

// OutcomeOf classifies the result of Send.
func OutcomeOf(err error) Outcome {
	if err == nil {
		return Sent
	}
	var pe *Error
	if errors.As(err, &pe) {
		return pe.Outcome
	}
	return Unavailable
}

// UnknownRecipient reports whether the provider said the mailbox does not exist.
func UnknownRecipient(err error) bool {
	var pe *Error
	if !errors.As(err, &pe) || pe.Stage != "recipient" || pe.Outcome != Rejected {
		return false
	}
	return strings.Contains(err.Error(), "5.1.1") || strings.Contains(err.Error(), "5.1.10")
}

// RefusedLogin reports whether the provider turned the login down for good.
func RefusedLogin(err error) bool {
	var pe *Error
	var reply *textproto.Error
	return errors.As(err, &pe) && pe.Stage == "authentication" && errors.As(err, &reply) && reply.Code >= 500
}

// replyError classifies an SMTP reply: 5xx is final, 4xx is temporary, and
// anything that is not a reply gets the given outcome.
func replyError(stage string, err error, noReply Outcome) error {
	outcome := noReply
	var reply *textproto.Error
	if errors.As(err, &reply) {
		outcome = Unavailable
		if reply.Code >= 500 {
			outcome = Rejected
		}
	}
	return &Error{Outcome: outcome, Stage: stage, Err: err}
}
