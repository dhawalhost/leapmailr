package delivery

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/dhawalhost/gokit/circuitbreaker"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/provider"
	"github.com/google/uuid"
)

// breakers remember which providers just failed several times in a row. Such a
// provider moves to the back of the line, so emails go straight to a backup
// instead of waiting for it to time out. One email tries it again after a
// pause. It is never left out: with nothing else to try, it is still used.
type breakers struct {
	mu    sync.Mutex
	pause time.Duration
	known map[uuid.UUID]*breaker
}

type breaker struct {
	*circuitbreaker.CircuitBreaker
	settings string // new settings deserve a fresh start
}

const failuresToTrip = 3

func newBreakers(pause time.Duration) *breakers {
	return &breakers{pause: pause, known: map[uuid.UUID]*breaker{}}
}

func (b *breakers) of(p models.EmailService) *breaker {
	b.mu.Lock()
	defer b.mu.Unlock()
	if k := b.known[p.ID]; k != nil && k.settings == p.Configuration {
		return k
	}
	k := &breaker{settings: p.Configuration, CircuitBreaker: circuitbreaker.New(circuitbreaker.Config{
		Name: p.ID.String(), MaxFailures: failuresToTrip, ResetTimeout: b.pause, ResetTimeoutJitter: 0.2})}
	b.known[p.ID] = k
	return k
}

func (b *breakers) reset(id uuid.UUID) {
	b.mu.Lock()
	delete(b.known, id)
	b.mu.Unlock()
}

// order splits providers into those worth trying now and those to try last.
func (b *breakers) order(all []models.EmailService) (ready, tripped []models.EmailService) {
	for _, p := range all {
		if b.of(p).State() == circuitbreaker.StateOpen {
			tripped = append(tripped, p)
		} else {
			ready = append(ready, p)
		}
	}
	return ready, tripped
}

// run sends through a provider and remembers the result. It returns busy when
// another email is already testing whether the provider recovered.
func (b *breakers) run(p models.EmailService, send func() error) (err error, busy bool) {
	var result error
	tripErr := b.of(p).ExecuteCtx(context.Background(), func(context.Context) error {
		result = send()
		if provider.OutcomeOf(result) == provider.Unavailable {
			return result
		}
		return nil // a refused recipient says nothing about the provider
	})
	if errors.Is(tripErr, circuitbreaker.ErrOpen) {
		return nil, true
	}
	return result, false
}
