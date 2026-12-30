package delivery

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/dhawalhost/leapmailr/config"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/provider"
	"github.com/google/uuid"
)

// memoryStore is a Store without a database.
type memoryStore struct {
	mu        sync.Mutex
	jobs      map[uuid.UUID]models.EmailJob
	leased    map[uuid.UUID]bool
	providers map[uuid.UUID][]models.EmailService // by customer
	refused   map[string]bool                     // by provider kind
	results   map[uuid.UUID]Result                // by email
	attempts  []models.EmailAttempt
}

func (s *memoryStore) with(f func()) error { s.mu.Lock(); defer s.mu.Unlock(); f(); return nil }

func (s *memoryStore) Claim(n int, except []uuid.UUID) (out []models.EmailJob, _ error) {
	return out, s.with(func() {
		for id, j := range s.jobs {
			if len(out) < n && !s.leased[id] && !slices.Contains(except, j.UserID) && !j.RunAt.After(time.Now()) {
				s.leased[id] = true
				out = append(out, j)
			}
		}
	})
}
func (s *memoryStore) Email(j models.EmailJob) (models.EmailLog, error) {
	return models.EmailLog{ID: j.EmailLogID, UserID: &j.UserID, FromEmail: "a@example.com", ToEmail: "b@example.com", MessageID: "x"}, nil
}
func (s *memoryStore) Providers(j models.EmailJob) ([]models.EmailService, error) {
	return s.providers[j.UserID], nil
}
func (s *memoryStore) Start(j *models.EmailJob) error {
	j.Attempts++
	return s.with(func() { s.jobs[j.ID] = *j })
}
func (s *memoryStore) Renew(models.EmailJob) error              { return nil }
func (s *memoryStore) Transmitting(models.EmailJob, bool) error { return nil }
func (s *memoryStore) ProviderFailed(uuid.UUID, string) error   { return nil }
func (s *memoryStore) ProviderWorks(uuid.UUID) error            { return nil }
func (s *memoryStore) Blocked(string, uuid.UUID) (bool, error)  { return false, nil }
func (s *memoryStore) Block(string, string, uuid.UUID) error    { return nil }
func (s *memoryStore) Refused(_ string, p models.EmailService, _ uuid.UUID) (string, error) {
	if s.refused[p.Provider] {
		return "not verified", nil
	}
	return "", nil
}
func (s *memoryStore) Attempted(Attempt)                {}
func (s *memoryStore) Finished(models.EmailLog, Result) {}
func (s *memoryStore) Record(a models.EmailAttempt) error {
	return s.with(func() { s.attempts = append(s.attempts, a) })
}
func (s *memoryStore) Drop(j models.EmailJob) error { return s.with(func() { delete(s.jobs, j.ID) }) }
func (s *memoryStore) Retry(j models.EmailJob, d time.Duration, _ string) error {
	return s.Postpone(j, d)
}
func (s *memoryStore) Postpone(j models.EmailJob, d time.Duration) error {
	return s.with(func() { j.RunAt = time.Now().Add(d); s.jobs[j.ID] = j; delete(s.leased, j.ID) })
}
func (s *memoryStore) Finish(j models.EmailJob, r Result) error {
	return s.with(func() { s.results[j.EmailLogID] = r; delete(s.jobs, j.ID) })
}

// outcomes lists what happened at each provider, in order, and forgets it.
func (s *memoryStore) outcomes() (out []string) {
	_ = s.with(func() {
		for _, a := range s.attempts {
			out = append(out, a.ServiceName+" "+a.Outcome)
		}
		s.attempts = nil
	})
	return out
}

type senderFunc func() error

func (f senderFunc) Send(context.Context, provider.Envelope) error { return f() }

type rig struct {
	*Queue
	*memoryStore
	t       *testing.T
	senders map[string]senderFunc // by provider kind
}

func newRig(t *testing.T, o Options) *rig {
	t.Setenv("ENCRYPTION_KEY", "a2tra2tra2tra2tra2tra2tra2tra2tra2tra2tra2s=")
	config.LoadConfig()
	s := &memoryStore{jobs: map[uuid.UUID]models.EmailJob{}, leased: map[uuid.UUID]bool{}, providers: map[uuid.UUID][]models.EmailService{}, results: map[uuid.UUID]Result{}}
	r := &rig{memoryStore: s, t: t, senders: map[string]senderFunc{}}
	o.Store, o.Blocklist, o.Senders, o.Observer = s, s, s, s
	o.Open = func(kind, _ string) (provider.Sender, error) { return r.senders[kind], nil }
	r.Queue = New(o)
	return r
}

func (r *rig) customer(kinds ...string) uuid.UUID {
	id := uuid.New()
	for _, k := range kinds {
		r.providers[id] = append(r.providers[id], models.EmailService{ID: uuid.New(), Name: k, Provider: k, Status: "active", MaxPerSecond: 1000})
	}
	return id
}

func (r *rig) add(customer uuid.UUID) models.EmailJob {
	sealed, err := Payload{Text: "hi"}.Seal()
	if err != nil {
		r.t.Fatal(err)
	}
	j := models.EmailJob{ID: uuid.New(), EmailLogID: uuid.New(), UserID: customer, ServiceID: r.providers[customer][0].ID, Payload: sealed}
	_ = r.with(func() { r.jobs[j.ID] = j })
	return j
}

func (r *rig) expect(what string, want ...string) {
	r.t.Helper()
	if got := r.outcomes(); !slices.Equal(got, want) {
		r.t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

func accept() error { return nil }
func down() error {
	return &provider.Error{Outcome: provider.Unavailable, Stage: "connect", Err: errors.New("timed out")}
}

func TestFailingProviderGoesToTheBackOfTheLine(t *testing.T) {
	r := newRig(t, Options{RetryBase: 50 * time.Millisecond}) // tested again after 100 to 120 ms
	r.senders["main"], r.senders["spare"] = down, accept
	c := r.customer("main", "spare")
	for range failuresToTrip {
		r.process(r.add(c))
		r.expect("while main is trusted", "main provider_error", "spare sent")
	}
	r.process(r.add(c))
	r.expect("once main has failed enough", "main skipped", "spare sent")

	time.Sleep(130 * time.Millisecond)
	r.process(r.add(c))
	r.expect("one email tests main", "main provider_error", "spare sent")
	r.process(r.add(c))
	r.expect("and it goes back", "main skipped", "spare sent")

	r.senders["main"] = accept
	time.Sleep(130 * time.Millisecond)
	r.process(r.add(c))
	r.process(r.add(c))
	r.expect("main is back", "main sent", "main sent")
}

func TestNewSettingsGetAFreshStart(t *testing.T) {
	r := newRig(t, Options{RetryBase: time.Hour})
	r.senders["main"], r.senders["spare"] = down, accept
	c := r.customer("main", "spare")
	for range failuresToTrip {
		r.process(r.add(c))
	}
	r.senders["main"] = accept
	r.providers[c][0].Configuration = "new password"
	r.outcomes()
	r.process(r.add(c))
	r.expect("after an edit", "main sent")
}

func TestOnlyProviderIsAlwaysTried(t *testing.T) {
	r := newRig(t, Options{RetryBase: time.Hour})
	r.senders["main"] = down
	c := r.customer("main")
	for range failuresToTrip + 2 {
		r.process(r.add(c))
	}
	r.outcomes()
	r.senders["main"] = accept
	r.process(r.add(c))
	r.process(r.add(c))
	r.expect("with no backup", "main sent", "main sent")
}

func TestRefusedRecipientsDoNotCountAgainstTheProvider(t *testing.T) {
	r := newRig(t, Options{RetryBase: time.Hour})
	r.senders["main"] = func() error {
		return &provider.Error{Outcome: provider.Rejected, Stage: "recipient", Err: errors.New("550 no such user")}
	}
	r.senders["spare"] = accept
	c := r.customer("main", "spare")
	for range failuresToTrip + 2 {
		r.process(r.add(c))
	}
	r.expect("refusals", slices.Repeat([]string{"main rejected"}, failuresToTrip+2)...)
}

func TestInterruptedEmailIsNotSentAgain(t *testing.T) {
	r := newRig(t, Options{})
	r.senders["main"] = func() error { t.Error("sent again"); return nil }
	j := r.add(r.customer("main"))
	j.Transmitting = true
	r.process(j)
	if got := r.results[j.EmailLogID].Status; got != models.StatusUnconfirmed {
		t.Fatal(got)
	}
}

func TestOneCustomerCannotHoldUpTheOthers(t *testing.T) {
	r := newRig(t, Options{Workers: 5})
	release := make(chan struct{})
	r.senders["slow"] = func() error { <-release; return nil }
	r.senders["fast"] = accept
	slow, fast := r.customer("slow"), r.customer("fast")
	var all []models.EmailJob
	for range 20 {
		all = append(all, r.add(slow))
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	time.Sleep(200 * time.Millisecond) // the slow customer has taken what it can

	finished := func(j models.EmailJob) (ok bool) {
		_ = r.with(func() { _, ok = r.results[j.EmailLogID] })
		return ok
	}
	wait := func(what string, j models.EmailJob) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); !finished(j); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatal(what)
			}
		}
	}
	wait("a slow provider of one customer blocked another", r.add(fast))
	close(release)
	for _, j := range all {
		wait("an email was forgotten", j)
	}
	stop()
	<-done
}

func TestUnverifiedSendersAreNeverUsed(t *testing.T) {
	r := newRig(t, Options{})
	r.senders["main"], r.senders["spare"] = accept, accept
	c := r.customer("main", "spare")
	r.refused = map[string]bool{"main": true}
	j := r.add(c)
	r.process(j)
	r.expect("with an unverified main", "main skipped", "spare sent")

	r.refused["spare"] = true
	j = r.add(c)
	r.process(j)
	r.expect("with nothing verified")
	if got := r.results[j.EmailLogID]; got.Status != models.StatusFailed || got.Reason != "not verified" {
		t.Fatalf("%+v", got)
	}
}
