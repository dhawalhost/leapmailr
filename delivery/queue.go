// Package delivery takes queued emails to a provider: it picks the route,
// fails over, retries, and never sends an email twice.
//
// It knows nothing about templates, forms or alerts. Those hear about it
// through Observer.
package delivery

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/dhawalhost/leapmailr/message"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/provider"
	"github.com/dhawalhost/leapmailr/worker"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"golang.org/x/time/rate"
)

// Priorities for models.EmailJob. Lower numbers go first.
const (
	PriorityNormal = 0
	PriorityBulk   = 10
)

const defaultPerSecond = 10

// retrySteps multiply the base delay: 30s, 2m, 10m, 1h, 4h with defaults.
var retrySteps = []int{1, 4, 20, 120, 480}

// Blocklist holds the addresses each customer must not email.
type Blocklist interface {
	Blocked(address string, userID uuid.UUID) (bool, error)
	Block(address, reason string, userID uuid.UUID) error
}

// Senders knows which addresses each customer has proved are theirs.
type Senders interface {
	// Refused says why a provider can't be used to send from an address, or "".
	Refused(address string, p models.EmailService, userID uuid.UUID) (string, error)
}

// Attempt is one try at one provider.
type Attempt struct {
	UserID    uuid.UUID
	Provider  models.EmailService
	Err       error // nil if the provider accepted the email
	HasBackup bool
}

// Observer hears what happened to emails. Calls block the worker, so slow work
// belongs in a goroutine.
type Observer interface {
	Attempted(a Attempt)
	Finished(email models.EmailLog, r Result)
}

// Options configure a Queue. Store, Blocklist, Senders, Observer and Open are
// required.
type Options struct {
	Store     Store
	Blocklist Blocklist
	Senders   Senders
	Observer  Observer
	Open      func(kind, stored string) (provider.Sender, error)
	Log       *zap.Logger
	Workers   int           // 10 by default
	RetryBase time.Duration // 30 seconds by default
}

// Queue delivers stored emails. Several servers can run one each.
type Queue struct {
	Options
	*worker.Pool[models.EmailJob]
	limiters sync.Map // provider ID -> *rate.Limiter
	breakers *breakers
}

// New creates a queue. Call Run to start it.
func New(o Options) *Queue {
	if o.Workers <= 0 {
		o.Workers = 10
	}
	if o.RetryBase <= 0 {
		o.RetryBase = 30 * time.Second
	}
	if o.Log == nil {
		o.Log = zap.NewNop()
	}
	q := &Queue{Options: o, breakers: newBreakers(2 * o.RetryBase)}
	q.Pool = worker.New(o.Workers, o.Log, worker.Jobs[models.EmailJob]{
		Claim:    o.Store.Claim,
		Customer: func(job models.EmailJob) uuid.UUID { return job.UserID },
		Do:       q.process,
		GiveBack: func(job models.EmailJob) { q.note(job, "postpone", o.Store.Postpone(job, 0)) },
	})
	return q
}

// note logs a failed write. The lease runs out later and the job is picked up
// again, so nothing else has to happen.
func (q *Queue) note(job models.EmailJob, step string, err error) {
	if err != nil {
		q.Log.Error("queue write failed", zap.String("step", step), zap.Stringer("email", job.EmailLogID), zap.Error(err))
	}
}

func (q *Queue) finish(job models.EmailJob, email models.EmailLog, r Result) {
	if err := q.Store.Finish(job, r); err != nil {
		q.note(job, "finish as "+r.Status, err)
		return
	}
	q.Observer.Finished(email, r)
}

func (q *Queue) fail(job models.EmailJob, email models.EmailLog, reason string) {
	q.finish(job, email, Result{Status: models.StatusFailed, Reason: reason})
}

func (q *Queue) process(job models.EmailJob) {
	email, err := q.Store.Email(job)
	if errors.Is(err, ErrGone) {
		q.note(job, "drop", q.Store.Drop(job))
		return
	}
	if err != nil {
		q.note(job, "read", err)
		return
	}
	if job.Transmitting {
		// A worker stopped while handing this message over. Sending again could
		// deliver it twice, so leave the decision to the customer.
		q.finish(job, email, Result{Status: models.StatusUnconfirmed, Reason: "The server stopped while sending. The email may have been delivered."})
		return
	}
	if blocked, err := q.Blocklist.Blocked(email.ToEmail, job.UserID); err != nil {
		q.note(job, "check blocked addresses", err)
		return
	} else if blocked {
		q.fail(job, email, "The recipient is on your list of blocked addresses.")
		return
	}
	payload, err := openPayload(job.Payload)
	if err != nil {
		q.fail(job, email, "The queued message can't be read.")
		return
	}
	providers, err := q.Store.Providers(job)
	if err != nil {
		q.note(job, "find providers", err)
		return
	}
	if len(providers) == 0 {
		q.fail(job, email, "The email service was deleted or turned off.")
		return
	}
	providers, refused, err := q.allowed(job, email, payload, providers)
	if err != nil {
		q.note(job, "check senders", err)
		return
	}
	if len(providers) == 0 {
		q.fail(job, email, refused[0].reason)
		return
	}
	if !q.limiter(providers[0]).Allow() {
		q.note(job, "postpone", q.Store.Postpone(job, 100*time.Millisecond+time.Duration(rand.IntN(900))*time.Millisecond))
		return
	}
	if err := q.Store.Start(&job); err != nil {
		q.note(job, "start", err)
		return
	}
	for _, r := range refused {
		q.record(job, r.provider, models.OutcomeSkipped, r.reason, 0)
	}
	q.send(job, email, payload, providers)
}

type refusal struct {
	provider models.EmailService
	reason   string
}

// allowed leaves out providers that would send from an address the customer
// hasn't proved is theirs. It may have been fine when the email was queued.
func (q *Queue) allowed(job models.EmailJob, email models.EmailLog, payload Payload, all []models.EmailService) (ok []models.EmailService, refused []refusal, err error) {
	for _, p := range all {
		from, _ := senderFor(job, email, payload, p)
		reason, err := q.Senders.Refused(from, p, job.UserID)
		if err != nil {
			return nil, nil, err
		}
		if reason == "" {
			ok = append(ok, p)
		} else {
			refused = append(refused, refusal{p, reason})
		}
	}
	return ok, refused, nil
}

// senderFor returns the sender to use with a provider. Each one is set up for
// its own, unless the email asks for a certain address.
func senderFor(job models.EmailJob, email models.EmailLog, payload Payload, p models.EmailService) (from, name string) {
	if p.ID != job.ServiceID && !payload.FixedFrom {
		return p.FromEmail, p.FromName
	}
	return email.FromEmail, email.FromName
}

func (q *Queue) limiter(p models.EmailService) *rate.Limiter {
	perSecond := p.MaxPerSecond
	if perSecond <= 0 {
		perSecond = defaultPerSecond
	}
	v, _ := q.limiters.LoadOrStore(p.ID, rate.NewLimiter(rate.Limit(perSecond), perSecond))
	l := v.(*rate.Limiter)
	if l.Burst() != perSecond {
		l.SetLimit(rate.Limit(perSecond))
		l.SetBurst(perSecond)
	}
	return l
}

// send tries each provider until one settles the email, or plans a retry.
func (q *Queue) send(job models.EmailJob, email models.EmailLog, payload Payload, providers []models.EmailService) {
	ready, last := q.breakers.order(providers)
	if len(ready) > 0 {
		for _, p := range last {
			q.record(job, p, models.OutcomeSkipped, "It failed several times in a row, so another provider went first.", 0)
		}
	}
	var lastErr error
	try := func(p models.EmailService, viaBreaker bool) (settled bool) {
		q.note(job, "renew", q.Store.Renew(job))
		started := time.Now()
		var from, name string
		deliver := func() (err error) {
			from, name, err = q.deliver(job, email, payload, p)
			return err
		}
		var err error
		if viaBreaker {
			var busy bool
			if err, busy = q.breakers.run(p, deliver); busy {
				last = append(last, p)
				return false
			}
		} else if err = deliver(); err == nil {
			q.breakers.reset(p.ID)
		}

		outcome, reason := provider.OutcomeOf(err), ""
		if err != nil {
			reason = err.Error()
		}
		q.record(job, p, string(outcome), reason, time.Since(started))
		q.Observer.Attempted(Attempt{UserID: job.UserID, Provider: p, Err: err, HasBackup: len(providers) > 1})

		switch outcome {
		case provider.Sent:
			if p.Status == "error" || p.LastError != "" {
				q.note(job, "clear error", q.Store.ProviderWorks(p.ID))
			}
			q.finish(job, email, Result{Status: models.StatusSent, SentBy: &p.ID, FromEmail: from, FromName: name})
			return true
		case provider.Rejected:
			q.finish(job, email, Result{Status: models.StatusFailed, Reason: reason, SentBy: &p.ID})
			if provider.UnknownRecipient(err) {
				q.note(job, "block address", q.Blocklist.Block(email.ToEmail, reason, job.UserID))
			}
			return true
		case provider.Unconfirmed:
			q.finish(job, email, Result{Status: models.StatusUnconfirmed, Reason: "The provider didn't confirm delivery: " + reason, SentBy: &p.ID})
			return true
		}
		lastErr = err
		q.note(job, "clear transmitting", q.Store.Transmitting(job, false))
		q.note(job, "save provider error", q.Store.ProviderFailed(p.ID, reason))
		return false
	}

	for _, p := range ready {
		if try(p, true) {
			return
		}
	}
	for _, p := range last {
		if try(p, false) {
			return
		}
	}
	if job.Attempts > len(retrySteps) {
		q.fail(job, email, lastErr.Error())
		return
	}
	q.note(job, "retry", q.Store.Retry(job, q.RetryBase*time.Duration(retrySteps[job.Attempts-1]), lastErr.Error()))
}

func (q *Queue) record(job models.EmailJob, p models.EmailService, outcome, reason string, took time.Duration) {
	q.note(job, "record attempt", q.Store.Record(models.EmailAttempt{EmailLogID: job.EmailLogID, ServiceID: &p.ID, ServiceName: p.Name,
		Provider: p.Provider, Attempt: job.Attempts, Outcome: outcome, Error: reason, DurationMs: took.Milliseconds()}))
}

// deliver builds the email for one provider and hands it over. It returns the
// sender that was used.
func (q *Queue) deliver(job models.EmailJob, email models.EmailLog, payload Payload, p models.EmailService) (from, name string, err error) {
	from, name = senderFor(job, email, payload, p)
	replyTo := payload.ReplyTo
	if replyTo == "" {
		replyTo = p.ReplyToEmail
	}
	sender, err := q.Open(p.Provider, p.Configuration)
	if err != nil {
		return from, name, &provider.Error{Outcome: provider.Unavailable, Stage: "configuration", Err: err}
	}
	data, err := message.Build(message.Message{FromEmail: from, FromName: name, ToEmail: email.ToEmail, ToName: email.ToName,
		ReplyTo: replyTo, Subject: email.Subject, HTML: payload.HTML, Text: payload.Text, MessageID: email.MessageID,
		UnsubscribeURL: payload.UnsubscribeURL, Attachments: payload.Attachments, References: payload.References})
	if err != nil {
		return from, name, &provider.Error{Outcome: provider.Rejected, Stage: "message", Err: err}
	}
	return from, name, sender.Send(context.Background(), provider.Envelope{From: from, To: email.ToEmail, Data: data,
		OnTransmit: func() error { return q.Store.Transmitting(job, true) }})
}
