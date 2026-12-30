package forward

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/worker"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// retrySteps multiply the base delay: 30s, 2m, 10m, 1h, 4h with defaults.
var retrySteps = []int{1, 4, 20, 120, 480}

// giveUp ends a message that an app keeps asking to send later.
const giveUp = 24 * time.Hour

// Attempt is one try at one destination.
type Attempt struct {
	Destination models.FormDestination
	Err         error // nil if it arrived
	Number      int
	Last        bool // there won't be another try
}

// Options configure a Queue. Store and Attempted are required.
type Options struct {
	Store     Store
	Attempted func(Attempt)
	Log       *zap.Logger
	Workers   int           // 5 by default
	RetryBase time.Duration // 30 seconds by default
}

// Queue delivers form messages. Several servers can run one each.
type Queue struct {
	Options
	*worker.Pool[models.Forward]
}

// NewQueue creates a queue. Call Run to start it.
func NewQueue(o Options) *Queue {
	if o.Workers <= 0 {
		o.Workers = 5
	}
	if o.RetryBase <= 0 {
		o.RetryBase = 30 * time.Second
	}
	if o.Log == nil {
		o.Log = zap.NewNop()
	}
	q := &Queue{Options: o}
	q.Pool = worker.New(o.Workers, o.Log, worker.Jobs[models.Forward]{
		Claim:    o.Store.Claim,
		Customer: func(f models.Forward) uuid.UUID { return f.UserID },
		Do:       q.process,
		GiveBack: func(f models.Forward) { q.note(f, o.Store.Later(f, 0)) },
	})
	return q
}

// note logs a failed write. The lease runs out later and the message is sent
// again with the same Idempotency-Key.
func (q *Queue) note(f models.Forward, err error) {
	if err != nil {
		q.Log.Error("forward was not saved", zap.Stringer("forward", f.ID), zap.Error(err))
	}
}

func (q *Queue) process(f models.Forward) {
	d, target, message, err := q.Store.Open(f)
	if errors.Is(err, ErrGone) {
		q.note(f, q.Store.Drop(f))
		return
	}
	var e *Error
	if err == nil {
		err = target.Send(context.Background(), f.ID, message)
	} else if !errors.As(err, &e) {
		q.note(f, err) // the database had a problem, so the lease runs out and it is tried again
		return
	}
	if err != nil && !errors.As(err, &e) {
		e = &Error{Reason: err.Error()}
	}
	if e != nil && e.Wait > 0 && time.Since(f.QueuedAt) < giveUp {
		// Not a failure. The spread keeps waiting messages from all coming back at once.
		q.note(f, q.Store.Later(f, e.Wait+rand.N(e.Wait+2*time.Second)))
		return
	}
	f.Attempts++
	last := e == nil || e.Final || f.Attempts > len(retrySteps)
	switch {
	case e == nil:
		f.Status, f.Error = models.StatusSent, ""
	case last:
		f.Status, f.Error = models.StatusFailed, e.Reason
	default:
		f.Status, f.Error = models.StatusRetrying, e.Reason
	}
	delay := time.Duration(0)
	if !last {
		delay = q.RetryBase * time.Duration(retrySteps[f.Attempts-1])
	}
	if err := q.Store.Save(f, last, delay); err != nil {
		q.note(f, err)
		return
	}
	a := Attempt{Destination: d, Number: f.Attempts, Last: last}
	if e != nil {
		a.Err = e
	}
	q.Attempted(a)
}
