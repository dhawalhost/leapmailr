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

	"github.com/dhawalhost/gokit/bulkhead"
	"github.com/dhawalhost/leapmailr/message"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/provider"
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

// Options configure a Queue. Store, Blocklist, Observer and Open are required.
type Options struct {
	Store     Store
	Blocklist Blocklist
	Observer  Observer
	Open      func(kind, stored string) (provider.Sender, error)
	Log       *zap.Logger
	Workers   int           // 10 by default
	RetryBase time.Duration // 30 seconds by default
}

// Queue delivers stored emails. Several servers can run one each.
type Queue struct {
	Options
	wake     chan struct{}
	limiters sync.Map // provider ID -> *rate.Limiter
	breakers *breakers

	// One customer can't use every worker, so a slow provider of theirs never
	// holds up everyone else.
	perCustomer *bulkhead.PartitionedBulkhead
	mu          sync.Mutex
	full        map[uuid.UUID]time.Time // customers at their limit, until when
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
	return &Queue{Options: o, wake: make(chan struct{}, 1), full: map[uuid.UUID]time.Time{},
		breakers:    newBreakers(2 * o.RetryBase),
		perCustomer: bulkhead.NewPartitionedBulkhead(bulkhead.Config{MaxConcurrent: max(1, o.Workers-o.Workers/5)})}
}

// Wake makes the queue look for new emails now instead of within a second.
func (q *Queue) Wake() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// Run delivers emails until ctx ends, then waits for those being sent.
func (q *Queue) Run(ctx context.Context) {
	slots := make(chan struct{}, q.Workers)
	var wg sync.WaitGroup
	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	for ctx.Err() == nil {
		free := q.Workers - len(slots)
		var jobs []models.EmailJob
		if free > 0 {
			var err error
			if jobs, err = q.Store.Claim(free, q.atLimit()); err != nil {
				q.Log.Error("could not claim emails", zap.Error(err))
			}
		}
		for _, job := range jobs {
			slots <- struct{}{}
			wg.Add(1)
			go func() {
				defer func() {
					if r := recover(); r != nil {
						q.Log.Error("delivery panicked", zap.Stringer("job", job.ID), zap.Any("panic", r), zap.Stack("stack"))
					}
					<-slots
					wg.Done()
					q.Wake()
				}()
				q.take(job)
			}()
		}
		if len(jobs) > 0 && len(jobs) == free {
			continue
		}
		select {
		case <-ctx.Done():
		case <-q.wake:
		case <-tick.C:
		}
	}
	wg.Wait()
}

// atLimit lists customers who had too many emails running a moment ago.
func (q *Queue) atLimit() []uuid.UUID {
	q.mu.Lock()
	defer q.mu.Unlock()
	var ids []uuid.UUID
	for id, until := range q.full {
		if time.Now().After(until) {
			delete(q.full, id)
		} else {
			ids = append(ids, id)
		}
	}
	return ids
}

func (q *Queue) setFull(id uuid.UUID, full bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if full {
		// This may be set just after their last email finished, so it expires.
		q.full[id] = time.Now().Add(time.Second)
	} else {
		delete(q.full, id)
	}
}

// take processes a job unless its customer has too many running already.
func (q *Queue) take(job models.EmailJob) {
	err := q.perCustomer.Get(job.UserID.String()).Execute(context.Background(), func() error {
		defer q.setFull(job.UserID, false)
		q.process(job)
		return nil
	})
	if errors.Is(err, bulkhead.ErrBulkheadFull) {
		q.setFull(job.UserID, true)
		q.note(job, "postpone", q.Store.Postpone(job, 0))
	}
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
	if !q.limiter(providers[0]).Allow() {
		q.note(job, "postpone", q.Store.Postpone(job, 100*time.Millisecond+time.Duration(rand.IntN(900))*time.Millisecond))
		return
	}
	if err := q.Store.Start(&job); err != nil {
		q.note(job, "start", err)
		return
	}
	q.send(job, email, payload, providers)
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
	from, name = email.FromEmail, email.FromName
	if p.ID != job.ServiceID && !payload.FixedFrom {
		// Each provider is set up for its own sender.
		from, name = p.FromEmail, p.FromName
	}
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
		UnsubscribeURL: payload.UnsubscribeURL, Attachments: payload.Attachments})
	if err != nil {
		return from, name, &provider.Error{Outcome: provider.Rejected, Stage: "message", Err: err}
	}
	return from, name, sender.Send(context.Background(), provider.Envelope{From: from, To: email.ToEmail, Data: data,
		OnTransmit: func() error { return q.Store.Transmitting(job, true) }})
}
