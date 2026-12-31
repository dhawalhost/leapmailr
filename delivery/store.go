package delivery

import (
	"errors"
	"time"

	"github.com/dhawalhost/leapmailr/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	jobLease   = 5 * time.Minute // longer than any single delivery can take per provider
	maxBackups = 3
)

// ErrGone means the email behind a job was deleted.
var ErrGone = errors.New("the email no longer exists")

// Result is how a delivery ended.
type Result struct {
	Status string
	Reason string
	// SentBy and the sender are set once a provider has given an answer.
	SentBy              *uuid.UUID
	FromEmail, FromName string
}

// Store keeps the queue. Several servers can share one: Claim gives each job
// to a single worker.
type Store interface {
	// Claim leases up to n jobs that are due, leaving out the given customers
	// and those whose sending is paused.
	Claim(n int, except []uuid.UUID) ([]models.EmailJob, error)
	// Email returns the email behind a job, or ErrGone.
	Email(job models.EmailJob) (models.EmailLog, error)
	// Providers lists the chosen provider and then the customer's backups.
	Providers(job models.EmailJob) ([]models.EmailService, error)
	// Start counts an attempt and shows the email as sending.
	Start(job *models.EmailJob) error
	// Renew extends the lease before the next provider is tried.
	Renew(job models.EmailJob) error
	// Transmitting records whether the message is being handed over right now.
	Transmitting(job models.EmailJob, on bool) error
	Record(a models.EmailAttempt) error
	ProviderFailed(id uuid.UUID, reason string) error
	ProviderWorks(id uuid.UUID) error
	// Postpone returns a job to the queue without counting an attempt.
	Postpone(job models.EmailJob, delay time.Duration) error
	Retry(job models.EmailJob, delay time.Duration, reason string) error
	// Finish records the result and removes the job.
	Finish(job models.EmailJob, r Result) error
	Drop(job models.EmailJob) error
}

type postgresStore struct{ db *gorm.DB }

// NewStore keeps the queue in Postgres.
func NewStore(db *gorm.DB) Store { return postgresStore{db} }

func (s postgresStore) Claim(n int, except []uuid.UUID) ([]models.EmailJob, error) {
	var jobs []models.EmailJob
	now := time.Now()
	skip := ""
	args := []any{now.Add(jobLease), now, now}
	if len(except) > 0 {
		skip = "AND user_id NOT IN ?"
		args = append(args, except)
	}
	err := s.db.Raw(`UPDATE email_jobs SET locked_until = ? WHERE id IN (
		SELECT id FROM email_jobs WHERE run_at <= ? AND (locked_until IS NULL OR locked_until < ?)
		AND NOT EXISTS (SELECT 1 FROM users u WHERE u.id = user_id AND u.paused_at IS NOT NULL) `+skip+`
		ORDER BY priority, run_at LIMIT ? FOR UPDATE SKIP LOCKED) RETURNING *`, append(args, n)...).Scan(&jobs).Error
	return jobs, err
}

func (s postgresStore) Email(job models.EmailJob) (models.EmailLog, error) {
	var email models.EmailLog
	err := s.db.First(&email, "id = ?", job.EmailLogID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = ErrGone
	}
	return email, err
}

func (s postgresStore) Providers(job models.EmailJob) ([]models.EmailService, error) {
	var primary models.EmailService
	err := s.db.Where("id = ?", job.ServiceID).First(&primary).Error
	found := err == nil
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	var out []models.EmailService
	if found && primary.Status != "inactive" {
		out = append(out, primary)
	}
	query := s.db.Where("user_id = ? AND id <> ? AND failover_priority > 0 AND status <> 'inactive'", job.UserID, job.ServiceID)
	if found {
		query = query.Where("project_id IS NOT DISTINCT FROM ?", primary.ProjectID)
	}
	var backups []models.EmailService
	if err := query.Order("failover_priority, created_at").Limit(maxBackups).Find(&backups).Error; err != nil {
		return nil, err
	}
	return append(out, backups...), nil
}

func (s postgresStore) Start(job *models.EmailJob) error {
	job.Attempts++
	return s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(job).Update("attempts", job.Attempts).Error; err != nil {
			return err
		}
		return tx.Model(&models.EmailLog{}).Where("id = ?", job.EmailLogID).Update("status", models.StatusSending).Error
	})
}

func (s postgresStore) Renew(job models.EmailJob) error {
	return s.db.Model(&job).Update("locked_until", time.Now().Add(jobLease)).Error
}

func (s postgresStore) Transmitting(job models.EmailJob, on bool) error {
	return s.db.Model(&job).Update("transmitting", on).Error
}

func (s postgresStore) Record(a models.EmailAttempt) error { return s.db.Create(&a).Error }

func (s postgresStore) ProviderFailed(id uuid.UUID, reason string) error {
	return s.db.Model(&models.EmailService{}).Where("id = ?", id).Update("last_error", reason).Error
}

func (s postgresStore) ProviderWorks(id uuid.UUID) error {
	return s.db.Model(&models.EmailService{}).Where("id = ? AND status <> 'inactive'", id).
		Updates(map[string]any{"status": "active", "last_error": ""}).Error
}

func (s postgresStore) Postpone(job models.EmailJob, delay time.Duration) error {
	return s.db.Model(&job).Updates(map[string]any{"locked_until": nil, "run_at": time.Now().Add(delay)}).Error
}

func (s postgresStore) Retry(job models.EmailJob, delay time.Duration, reason string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.EmailLog{}).Where("id = ?", job.EmailLogID).
			Updates(map[string]any{"status": models.StatusRetrying, "error_message": reason}).Error; err != nil {
			return err
		}
		return postgresStore{tx}.Postpone(job, delay)
	})
}

func (s postgresStore) Finish(job models.EmailJob, r Result) error {
	updates := map[string]any{"status": r.Status, "error_message": r.Reason}
	if r.SentBy != nil {
		updates["service_id"] = *r.SentBy
	}
	if r.Status == models.StatusSent {
		updates["sent_at"], updates["from_email"], updates["from_name"] = time.Now(), r.FromEmail, r.FromName
	}
	return s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.EmailLog{}).Where("id = ?", job.EmailLogID).Updates(updates).Error; err != nil {
			return err
		}
		return postgresStore{tx}.Drop(job)
	})
}

func (s postgresStore) Drop(job models.EmailJob) error {
	return s.db.Delete(&models.EmailJob{}, "id = ?", job.ID).Error
}
