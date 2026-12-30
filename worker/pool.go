// Package worker runs queued jobs on a fixed number of workers and shares them
// fairly between customers. It doesn't know what the jobs are.
package worker

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/dhawalhost/gokit/bulkhead"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// Pool looks for jobs every second, or sooner after Wake. Several servers can
// run one each, as long as Claim gives a job to only one of them.
type Pool[J any] struct {
	size     int
	log      *zap.Logger
	wake     chan struct{}
	claim    func(n int, except []uuid.UUID) ([]J, error)
	customer func(J) uuid.UUID
	do       func(J)
	giveBack func(J)

	// One customer can't use every worker, so a slow server of theirs never
	// holds up everyone else.
	perCustomer *bulkhead.PartitionedBulkhead
	mu          sync.Mutex
	full        map[uuid.UUID]time.Time // customers at their limit, until when
}

// Jobs is where a pool gets its work and what it does with it.
type Jobs[J any] struct {
	Claim    func(n int, except []uuid.UUID) ([]J, error) // up to n jobs that are due, leaving out some customers
	Customer func(J) uuid.UUID
	Do       func(J)
	GiveBack func(J) // the customer is at their limit, so the job has to wait
}

// New creates a pool. Call Run to start it.
func New[J any](size int, log *zap.Logger, jobs Jobs[J]) *Pool[J] {
	return &Pool[J]{size: size, log: log, wake: make(chan struct{}, 1), full: map[uuid.UUID]time.Time{},
		claim: jobs.Claim, customer: jobs.Customer, do: jobs.Do, giveBack: jobs.GiveBack,
		perCustomer: bulkhead.NewPartitionedBulkhead(bulkhead.Config{MaxConcurrent: max(1, size-max(1, size/5))})}
}

// Wake makes the pool look for new jobs now instead of within a second.
func (p *Pool[J]) Wake() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// Run works until ctx ends, then waits for the jobs in progress.
func (p *Pool[J]) Run(ctx context.Context) {
	slots := make(chan struct{}, p.size)
	var wg sync.WaitGroup
	tick := time.NewTicker(time.Second)
	defer tick.Stop()

	for ctx.Err() == nil {
		free := p.size - len(slots)
		var jobs []J
		if free > 0 {
			var err error
			if jobs, err = p.claim(free, p.atLimit()); err != nil {
				p.log.Error("could not claim jobs", zap.Error(err))
			}
		}
		for _, job := range jobs {
			slots <- struct{}{}
			wg.Add(1)
			go func() {
				defer func() {
					if r := recover(); r != nil {
						p.log.Error("a job panicked", zap.Any("panic", r), zap.Stack("stack"))
					}
					<-slots
					wg.Done()
					p.Wake()
				}()
				p.take(job)
			}()
		}
		if len(jobs) > 0 && len(jobs) == free {
			continue
		}
		select {
		case <-ctx.Done():
		case <-p.wake:
		case <-tick.C:
		}
	}
	wg.Wait()
}

// take does a job unless its customer has too many running already.
func (p *Pool[J]) take(job J) {
	customer := p.customer(job)
	err := p.perCustomer.Get(customer.String()).Execute(context.Background(), func() error {
		defer p.setFull(customer, false)
		p.do(job)
		return nil
	})
	if errors.Is(err, bulkhead.ErrBulkheadFull) {
		p.setFull(customer, true)
		p.giveBack(job)
	}
}

// atLimit lists customers who had too many jobs running a moment ago.
func (p *Pool[J]) atLimit() []uuid.UUID {
	p.mu.Lock()
	defer p.mu.Unlock()
	var ids []uuid.UUID
	for id, until := range p.full {
		if time.Now().After(until) {
			delete(p.full, id)
		} else {
			ids = append(ids, id)
		}
	}
	return ids
}

func (p *Pool[J]) setFull(id uuid.UUID, full bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if full {
		// This may be set just after their last job finished, so it expires.
		p.full[id] = time.Now().Add(time.Second)
	} else {
		delete(p.full, id)
	}
}
