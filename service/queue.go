package service

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math/rand/v2"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/utils"
	"github.com/google/uuid"
	"golang.org/x/time/rate"
	"gorm.io/gorm"
)

const (
	jobLease          = 5 * time.Minute // longer than any single delivery can take per provider
	maxFailover       = 3
	priorityNormal    = 0
	priorityBulk      = 10
	defaultPerSecond  = 10
	defaultWorkers    = 10
	defaultRetryDelay = 30 * time.Second
)

// retrySteps multiply the base delay: 30s, 2m, 10m, 1h, 4h with defaults.
var retrySteps = []int{1, 4, 20, 120, 480}

// jobPayload is the part of an email that is only needed until it is sent.
type jobPayload struct {
	HTML           string                   `json:"html,omitempty"`
	Text           string                   `json:"text,omitempty"`
	ReplyTo        string                   `json:"reply_to,omitempty"`
	UnsubscribeURL string                   `json:"unsubscribe_url,omitempty"`
	Attachments    []models.EmailAttachment `json:"attachments,omitempty"`
	FixedFrom      bool                     `json:"fixed_from,omitempty"` // the request or template set the sender
}

func encodePayload(p jobPayload) ([]byte, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return nil, err
	}
	s, err := enc.Encrypt(string(raw))
	return []byte(s), err
}

func decodePayload(b []byte) (jobPayload, error) {
	var p jobPayload
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return p, err
	}
	s, err := enc.Decrypt(string(b))
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal([]byte(s), &p)
}

// Queue delivers emails stored in Postgres. Several processes can run one
// each: SKIP LOCKED makes sure a job is handed to a single worker.
type Queue struct {
	db        *gorm.DB
	workers   int
	baseDelay time.Duration
	wake      chan struct{}
	limiters  sync.Map // service ID -> *rate.Limiter
}

var activeQueue *Queue

// NewQueue creates the queue. WORKER_CONCURRENCY and RETRY_BASE_SECONDS tune it.
func NewQueue() *Queue {
	q := &Queue{db: database.GetDB(), workers: defaultWorkers, baseDelay: defaultRetryDelay, wake: make(chan struct{}, 1)}
	if n, err := strconv.Atoi(os.Getenv("WORKER_CONCURRENCY")); err == nil && n > 0 {
		q.workers = n
	}
	if n, err := strconv.ParseFloat(os.Getenv("RETRY_BASE_SECONDS"), 64); err == nil && n > 0 {
		q.baseDelay = time.Duration(n * float64(time.Second))
	}
	return q
}

func wakeQueue() {
	if q := activeQueue; q != nil {
		select {
		case q.wake <- struct{}{}:
		default:
		}
	}
}

// Run processes jobs until ctx ends, then waits for running deliveries.
func (q *Queue) Run(ctx context.Context) {
	activeQueue = q
	slots := make(chan struct{}, q.workers)
	var wg sync.WaitGroup
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	nextCleanup := time.Now()

	for ctx.Err() == nil {
		if time.Now().After(nextCleanup) {
			q.cleanup()
			nextCleanup = time.Now().Add(time.Hour)
		}
		free := q.workers - len(slots)
		var jobs []models.EmailJob
		if free > 0 {
			var err error
			if jobs, err = q.claim(free); err != nil {
				log.Printf("queue: could not claim jobs: %v", err)
			}
		}
		for _, job := range jobs {
			slots <- struct{}{}
			wg.Add(1)
			go func(job models.EmailJob) {
				defer func() {
					if r := recover(); r != nil {
						log.Printf("queue: job %s panicked: %v", job.ID, r)
					}
					<-slots
					wg.Done()
					wakeQueue()
				}()
				q.process(job)
			}(job)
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

func (q *Queue) claim(n int) ([]models.EmailJob, error) {
	var jobs []models.EmailJob
	now := time.Now()
	err := q.db.Raw(`UPDATE email_jobs SET locked_until = ? WHERE id IN (
		SELECT id FROM email_jobs WHERE run_at <= ? AND (locked_until IS NULL OR locked_until < ?)
		ORDER BY priority, run_at LIMIT ? FOR UPDATE SKIP LOCKED) RETURNING *`,
		now.Add(jobLease), now, now, n).Scan(&jobs).Error
	return jobs, err
}

func (q *Queue) limiter(id uuid.UUID, perSecond int) *rate.Limiter {
	if perSecond <= 0 {
		perSecond = defaultPerSecond
	}
	v, _ := q.limiters.LoadOrStore(id, rate.NewLimiter(rate.Limit(perSecond), perSecond))
	l := v.(*rate.Limiter)
	if l.Burst() != perSecond {
		l.SetLimit(rate.Limit(perSecond))
		l.SetBurst(perSecond)
	}
	return l
}

func (q *Queue) process(job models.EmailJob) {
	var email models.EmailLog
	if err := q.db.First(&email, "id = ?", job.EmailLogID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			q.db.Delete(&job)
		}
		return // on a database error the lease expires and the job is picked up again
	}
	if job.Transmitting {
		// A worker stopped while handing this message over. Sending again could
		// deliver it twice, so leave the decision to the customer.
		q.finish(job, email, models.StatusUnconfirmed, "The server stopped while sending. The email may have been delivered.", nil)
		return
	}
	if suppressed, _, err := NewSuppressionService().IsEmailSuppressed(email.ToEmail, job.UserID); err != nil {
		return
	} else if suppressed {
		q.finish(job, email, models.StatusFailed, "The recipient is on your list of blocked addresses.", nil)
		return
	}
	payload, err := decodePayload(job.Payload)
	if err != nil {
		q.finish(job, email, models.StatusFailed, "The queued message can't be read.", nil)
		return
	}
	services, err := q.route(job)
	if err != nil {
		return
	}
	if len(services) == 0 {
		q.finish(job, email, models.StatusFailed, "The email service was deleted or turned off.", nil)
		return
	}
	if !q.limiter(services[0].ID, services[0].MaxPerSecond).Allow() {
		q.db.Model(&job).Updates(map[string]interface{}{"locked_until": nil,
			"run_at": time.Now().Add(100*time.Millisecond + time.Duration(rand.IntN(900))*time.Millisecond)})
		return
	}

	job.Attempts++
	q.db.Model(&job).Update("attempts", job.Attempts)
	q.db.Model(&email).Update("status", models.StatusSending)

	var lastErr error
	for i := range services {
		svc := services[i]
		q.db.Model(&job).Update("locked_until", time.Now().Add(jobLease))
		started := time.Now()
		from, name, err := q.deliver(&job, email, payload, svc)
		outcome := outcomeOf(err)
		attempt := models.EmailAttempt{EmailLogID: email.ID, ServiceID: &svc.ID, ServiceName: svc.Name, Provider: svc.Provider,
			Attempt: job.Attempts, Outcome: outcome, DurationMs: time.Since(started).Milliseconds()}
		if err != nil {
			attempt.Error = err.Error()
		}
		q.db.Create(&attempt)
		q.watchProvider(job.UserID, svc, err, len(services) > 1)

		switch outcome {
		case outcomeSent:
			q.finish(job, email, models.StatusSent, "", map[string]interface{}{
				"sent_at": time.Now(), "service_id": svc.ID, "from_email": from, "from_name": name})
			if svc.Status == "error" || svc.LastError != "" {
				q.db.Model(&models.EmailService{}).Where("id = ? AND status <> 'inactive'", svc.ID).Updates(map[string]interface{}{"status": "active", "last_error": ""})
			}
			return
		case outcomeRejected:
			q.finish(job, email, models.StatusFailed, err.Error(), map[string]interface{}{"service_id": svc.ID})
			if isUnknownRecipient(err) {
				_ = NewSuppressionService().AddSuppressionFromWebhook(email.ToEmail, models.SuppressionBounce,
					map[string]interface{}{"reason": err.Error()}, &job.UserID)
			}
			return
		case outcomeUnconfirmed:
			q.finish(job, email, models.StatusUnconfirmed, "The provider didn't confirm delivery: "+err.Error(), map[string]interface{}{"service_id": svc.ID})
			return
		}
		lastErr = err
		q.db.Model(&job).Update("transmitting", false)
		q.db.Model(&models.EmailService{}).Where("id = ?", svc.ID).Update("last_error", err.Error())
	}

	if job.Attempts > len(retrySteps) {
		q.finish(job, email, models.StatusFailed, lastErr.Error(), nil)
		return
	}
	delay := q.baseDelay * time.Duration(retrySteps[job.Attempts-1])
	q.db.Model(&email).Updates(map[string]interface{}{"status": models.StatusRetrying, "error_message": lastErr.Error()})
	q.db.Model(&job).Updates(map[string]interface{}{"run_at": time.Now().Add(delay), "locked_until": nil})
}

// route returns the chosen service followed by the customer's backups in the
// same project.
func (q *Queue) route(job models.EmailJob) ([]models.EmailService, error) {
	var primary models.EmailService
	err := q.db.Where("id = ?", job.ServiceID).First(&primary).Error
	found := err == nil
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	var out []models.EmailService
	if found && primary.Status != "inactive" {
		out = append(out, primary)
	}
	query := q.db.Where("user_id = ? AND id <> ? AND failover_priority > 0 AND status <> 'inactive'", job.UserID, job.ServiceID)
	if found {
		query = query.Where("project_id IS NOT DISTINCT FROM ?", primary.ProjectID)
	}
	var backups []models.EmailService
	if err := query.Order("failover_priority, created_at").Limit(maxFailover).Find(&backups).Error; err != nil {
		return nil, err
	}
	return append(out, backups...), nil
}

func (q *Queue) deliver(job *models.EmailJob, email models.EmailLog, p jobPayload, svc models.EmailService) (string, string, error) {
	from, name, replyTo := email.FromEmail, email.FromName, p.ReplyTo
	if svc.ID != job.ServiceID && !p.FixedFrom {
		// Each provider is set up for its own sender.
		from, name = svc.FromEmail, svc.FromName
	}
	if replyTo == "" {
		replyTo = svc.ReplyToEmail
	}
	cfg, err := parseSMTPConfig(svc.Provider, svc.Configuration)
	if err != nil {
		return from, name, &deliveryError{outcome: outcomeProvider, stage: "configuration", err: err}
	}
	msg, err := buildMessage(outgoing{FromEmail: from, FromName: name, ToEmail: email.ToEmail, ToName: email.ToName,
		ReplyTo: replyTo, Subject: email.Subject, HTML: p.HTML, Text: p.Text, MessageID: email.MessageID,
		UnsubscribeURL: p.UnsubscribeURL, Attachments: p.Attachments})
	if err != nil {
		return from, name, &deliveryError{outcome: outcomeRejected, stage: "message", err: err}
	}
	return from, name, deliverSMTP(cfg, from, email.ToEmail, msg, func() error {
		return q.db.Model(job).Update("transmitting", true).Error
	})
}

// finish records the final status and removes the job in one transaction.
func (q *Queue) finish(job models.EmailJob, email models.EmailLog, status, message string, extra map[string]interface{}) {
	updates := map[string]interface{}{"status": status, "error_message": message}
	for k, v := range extra {
		updates[k] = v
	}
	err := q.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.EmailLog{}).Where("id = ?", email.ID).Updates(updates).Error; err != nil {
			return err
		}
		return tx.Delete(&models.EmailJob{}, "id = ?", job.ID).Error
	})
	if err != nil {
		log.Printf("queue: could not record %s for email %s: %v", status, email.ID, err)
		return
	}
	q.watchForm(email, status, message)
}

func (q *Queue) cleanup() {
	now := time.Now()
	q.db.Where("expires_at < ?", now).Delete(&models.AuthToken{})
	q.db.Where("expires_at < ?", now).Delete(&models.AccountToken{})
	q.db.Exec(`DELETE FROM form_submissions s USING forms f WHERE f.id = s.form_id AND
		((f.keep_days > 0 AND s.created_at < now() - f.keep_days * interval '1 day') OR s.spam_at < now() - interval '30 days')`)
	q.db.Where("resolved_at < ?", now.AddDate(0, 0, -90)).Delete(&models.Alert{})
}
