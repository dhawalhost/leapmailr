package service

import (
	"context"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/delivery"
	"github.com/dhawalhost/leapmailr/erasure"
	"github.com/dhawalhost/leapmailr/forward"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/provider"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// wakeQueue is replaced when the queue starts. Until then emails wait in the
// database, which is safe.
var wakeQueue, wakeForwards, wakeScanner = func() {}, func() {}, func() {}

// NewQueues prepares the queues for emails and form messages. The function it
// returns works until ctx ends, then finishes what is in progress.
func NewQueues() (run func(ctx context.Context)) {
	provider.UseGmail(provider.GmailAPI{Token: googleAccess, Address: func() string { return googleURL("gmail.googleapis.com", "/upload/gmail/v1/users/me/messages/send") }})
	emails, forwards := newQueue(), newForwardQueue()
	return func(ctx context.Context) {
		var wg sync.WaitGroup
		wg.Go(func() { emails.Run(ctx) })
		wg.Go(func() { forwards.Run(ctx) })
		if scan := newScanner(); scan != nil {
			wg.Go(func() { scan(ctx) })
		}
		wg.Wait()
	}
}

func retryBase() time.Duration {
	seconds, _ := strconv.ParseFloat(os.Getenv("RETRY_BASE_SECONDS"), 64)
	return time.Duration(seconds * float64(time.Second))
}

func newForwardQueue() *forward.Queue {
	q := forward.NewQueue(forward.Options{
		Store:     forward.NewStore(database.GetDB(), inboxLink()),
		Attempted: NewAlertService().Forwarded,
		Log:       zap.L().Named("forward"),
		RetryBase: retryBase(),
	})
	wakeForwards = q.Wake
	return q
}

// newQueue connects the delivery queue to the rest of the app.
// WORKER_CONCURRENCY and RETRY_BASE_SECONDS tune it.
func newQueue() *delivery.Queue {
	workers, _ := strconv.Atoi(os.Getenv("WORKER_CONCURRENCY"))
	q := delivery.New(delivery.Options{
		Store:     delivery.NewStore(database.GetDB()),
		Blocklist: NewSuppressionService(),
		Observer:  NewAlertService(),
		Senders:   NewSenderService(),
		Open:      provider.Open,
		Log:       zap.L().Named("delivery"),
		Workers:   workers,
		RetryBase: retryBase(),
	})
	wakeQueue = q.Wake
	return q
}

// Blocked reports whether a customer must not email an address.
func (s *SuppressionService) Blocked(address string, userID uuid.UUID) (bool, error) {
	blocked, _, err := s.IsEmailSuppressed(address, userID)
	return blocked, err
}

// Block stops further emails to an address that doesn't exist.
func (s *SuppressionService) Block(address, reason string, userID uuid.UUID) error {
	return s.AddSuppressionFromWebhook(address, models.SuppressionBounce, map[string]interface{}{"reason": reason}, &userID)
}

// RunHousekeeping deletes what has expired and looks at sender domains again,
// once an hour until ctx ends.
func RunHousekeeping(ctx context.Context) {
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	for {
		housekeeping()
		NewSenderService().recheck(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func housekeeping() {
	db := database.GetDB()
	for what, sql := range map[string]string{
		"sessions":       "DELETE FROM auth_tokens WHERE expires_at < now()",
		"account tokens": "DELETE FROM account_tokens WHERE expires_at < now()",
		"closed alerts":  "DELETE FROM alerts WHERE resolved_at < now() - interval '90 days'",
		"form messages": `DELETE FROM form_submissions s USING forms f WHERE f.id = s.form_id AND
			((f.keep_days > 0 AND s.created_at < now() - f.keep_days * interval '1 day') OR s.spam_at < now() - interval '30 days')`,
	} {
		if err := db.Exec(sql).Error; err != nil {
			zap.L().Error("housekeeping failed", zap.String("what", what), zap.Error(err))
		}
	}
	// After the messages themselves, so nothing about a deleted one stays.
	if err := db.Exec("DELETE FROM forwards f WHERE NOT EXISTS (SELECT 1 FROM form_submissions s WHERE s.id = f.submission_id)").Error; err != nil {
		zap.L().Error("housekeeping failed", zap.String("what", "forwards"), zap.Error(err))
	}
	if err := erasure.Leftovers(db); err != nil {
		zap.L().Error("housekeeping failed", zap.Error(err))
	}
}
