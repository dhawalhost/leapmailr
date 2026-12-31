package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Email statuses used by the delivery pipeline.
const (
	StatusQueued      = "queued"
	StatusScheduled   = "scheduled"
	StatusSending     = "sending"
	StatusRetrying    = "retrying"
	StatusSent        = "sent"
	StatusFailed      = "failed"
	StatusUnconfirmed = "unconfirmed" // the provider may or may not have accepted it
	StatusCanceled    = "canceled"
)

// EmailJob is one queued email. The row is deleted once the email reaches a
// final status, so message bodies are not kept longer than needed.
type EmailJob struct {
	ID           uuid.UUID  `gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	EmailLogID   uuid.UUID  `gorm:"type:uuid;not null;uniqueIndex"`
	UserID       uuid.UUID  `gorm:"type:uuid;not null;index"`
	ServiceID    uuid.UUID  `gorm:"type:uuid;not null"`
	Payload      []byte     `gorm:"type:bytea;not null"` // encrypted JSON
	Priority     int        `gorm:"not null;default:0;index:idx_email_jobs_ready,priority:1"`
	RunAt        time.Time  `gorm:"not null;index:idx_email_jobs_ready,priority:2"`
	Attempts     int        `gorm:"not null;default:0"`
	LockedUntil  *time.Time `gorm:"index"`
	Transmitting bool       `gorm:"not null;default:false"` // message body is being handed to a provider
	CreatedAt    time.Time
}

// OutcomeSkipped marks a provider that was passed over because it kept failing.
// The other outcomes are defined by the provider package.
const OutcomeSkipped = "skipped"

// EmailAttempt records one try at delivering an email through one provider.
type EmailAttempt struct {
	ID          uuid.UUID  `json:"id" gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	EmailLogID  uuid.UUID  `json:"email_id" gorm:"type:uuid;not null;index"`
	ServiceID   *uuid.UUID `json:"service_id,omitempty" gorm:"type:uuid"`
	ServiceName string     `json:"service_name"`
	Provider    string     `json:"provider"`
	Attempt     int        `json:"attempt"`
	Outcome     string     `json:"outcome"` // sent, provider_error, rejected, unconfirmed, skipped
	Error       string     `json:"error,omitempty"`
	DurationMs  int64      `json:"duration_ms"`
	CreatedAt   time.Time  `json:"created_at"`
}

// TemplateRevision is a saved earlier version of a template.
type TemplateRevision struct {
	ID          uuid.UUID       `json:"id" gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	TemplateID  uuid.UUID       `json:"template_id" gorm:"type:uuid;not null;uniqueIndex:idx_template_revision,priority:1"`
	Version     int             `json:"version" gorm:"not null;uniqueIndex:idx_template_revision,priority:2"`
	Name        string          `json:"name"`
	Subject     string          `json:"subject"`
	HTMLContent string          `json:"html_content" gorm:"type:text"`
	TextContent string          `json:"text_content" gorm:"type:text"`
	Design      json.RawMessage `json:"design,omitempty" gorm:"type:jsonb"`
	CreatedAt   time.Time       `json:"created_at"`
}

// Form is a public form endpoint. Its key can only submit to this form, and
// the recipient is fixed here so visitors can never choose who gets the email.
type Form struct {
	ID              uuid.UUID      `json:"id" gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	UserID          uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	ProjectID       *uuid.UUID     `json:"project_id,omitempty" gorm:"type:uuid;index"`
	Name            string         `json:"name" gorm:"not null"`
	FormKey         string         `json:"form_key" gorm:"not null;uniqueIndex"`
	ToEmail         string         `json:"to_email" gorm:"not null"`
	TemplateID      *uuid.UUID     `json:"template_id,omitempty" gorm:"type:uuid"`
	ServiceID       *uuid.UUID     `json:"service_id,omitempty" gorm:"type:uuid"`
	CaptchaConfigID *uuid.UUID     `json:"captcha_config_id,omitempty" gorm:"type:uuid"`
	AllowedDomains  pq.StringArray `json:"allowed_domains" gorm:"type:text[]"`
	CollectContacts bool           `json:"collect_contacts"`
	AcceptFiles     bool           `json:"accept_files" gorm:"not null;default:false"`
	IsActive        bool           `json:"is_active"`
	SubmissionCount int64          `json:"submission_count" gorm:"not null;default:0"`
	KeepDays        *int           `json:"keep_days" gorm:"not null;default:365"` // 0 keeps submissions until they are deleted
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`

	Destinations []FormDestination `json:"destinations,omitempty" gorm:"-"`
}

// FormRequest creates or replaces a form's settings.
type FormRequest struct {
	ProjectID       *uuid.UUID `json:"project_id"`
	Name            string     `json:"name" binding:"required,max=255"`
	ToEmail         string     `json:"to_email" binding:"required,email,max=255"`
	TemplateID      *uuid.UUID `json:"template_id"`
	ServiceID       *uuid.UUID `json:"service_id"`
	CaptchaConfigID *uuid.UUID `json:"captcha_config_id"`
	AllowedDomains  []string   `json:"allowed_domains" binding:"max=50,dive,max=253"`
	CollectContacts bool       `json:"collect_contacts"`
	AcceptFiles     bool       `json:"accept_files"`
	IsActive        *bool      `json:"is_active"`
	KeepDays        *int       `json:"keep_days" binding:"omitempty,min=0,max=3650"`
}

// AccountToken is a single-use token for password reset or email verification.
type AccountToken struct {
	ID        uuid.UUID `gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	UserID    uuid.UUID `gorm:"type:uuid;not null;index"`
	Purpose   string    `gorm:"not null"` // reset_password, verify_email
	TokenHash string    `gorm:"not null;uniqueIndex"`
	ExpiresAt time.Time `gorm:"not null"`
	UsedAt    *time.Time
	CreatedAt time.Time
}
