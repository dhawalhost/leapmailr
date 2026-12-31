package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// FormSubmission is one message a visitor sent through a form. It is saved
// before anything is emailed, so a broken provider never loses it.
type FormSubmission struct {
	ID         uuid.UUID       `json:"id" gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	UserID     uuid.UUID       `json:"-" gorm:"type:uuid;not null;index:idx_submissions_user,priority:1"`
	FormID     uuid.UUID       `json:"form_id" gorm:"type:uuid;not null;index"`
	Name       string          `json:"name"`
	Email      string          `json:"email"`
	Fields     json.RawMessage `json:"fields" gorm:"type:jsonb;not null"`
	EmailLogID *uuid.UUID      `json:"email_id" gorm:"type:uuid"` // the copy sent to the form's owner
	Problem    string          `json:"problem"`                   // why no copy could be queued
	ReadAt     *time.Time      `json:"read_at"`
	SpamAt     *time.Time      `json:"spam_at"`
	RepliedAt  *time.Time      `json:"replied_at"`  // when the owner last answered
	AnsweredAt *time.Time      `json:"answered_at"` // when the visitor last wrote back
	CreatedAt  time.Time       `json:"created_at" gorm:"index:idx_submissions_user,priority:2,sort:desc"`
}

// What is known about a file that came with a submission.
const (
	FileWaiting   = "waiting"   // for the virus scanner
	FileClean     = "clean"     // the scanner found nothing
	FileUnchecked = "unchecked" // this server has no scanner
	FileBlocked   = "blocked"   // it had a virus and was deleted
)

// SubmissionFile is a file that a visitor sent through a form.
type SubmissionFile struct {
	ID           uuid.UUID `json:"id" gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	UserID       uuid.UUID `json:"-" gorm:"type:uuid;not null;index"`
	SubmissionID uuid.UUID `json:"-" gorm:"type:uuid;not null;index"`
	Field        string    `json:"field"`
	Name         string    `json:"name" gorm:"not null"`
	Type         string    `json:"type"`
	Size         int       `json:"size" gorm:"not null"`
	Status       string    `json:"status" gorm:"not null;index"`
	Virus        string    `json:"virus,omitempty"`
	CreatedAt    time.Time `json:"created_at"`

	Submission *FormSubmission `json:"-" gorm:"constraint:OnDelete:CASCADE"`
}

// FileContent is kept apart, so a list of files never loads what is in them.
type FileContent struct {
	FileID uuid.UUID `gorm:"type:uuid;primaryKey"`
	Data   []byte    `gorm:"not null"`

	File *SubmissionFile `gorm:"constraint:OnDelete:CASCADE"`
}

// SubmissionReply is one email in the conversation that follows a submission.
type SubmissionReply struct {
	ID           uuid.UUID  `json:"id" gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	UserID       uuid.UUID  `json:"-" gorm:"type:uuid;not null;index"`
	SubmissionID uuid.UUID  `json:"-" gorm:"type:uuid;not null;uniqueIndex:idx_reply_message,priority:1"`
	FromVisitor  bool       `json:"from_visitor" gorm:"not null"`
	Email        string     `json:"email"` // who wrote it, or who it went to
	Body         string     `json:"body" gorm:"not null"`
	Attachments  int        `json:"attachments" gorm:"not null;default:0"` // files that were not kept
	EmailLogID   *uuid.UUID `json:"email_id" gorm:"type:uuid"`
	MessageID    string     `json:"-" gorm:"not null;uniqueIndex:idx_reply_message,priority:2"`
	CreatedAt    time.Time  `json:"created_at"`

	Submission *FormSubmission `json:"-" gorm:"constraint:OnDelete:CASCADE"`
}

// Kinds of alert.
const (
	AlertProvider = "provider" // TargetID is an email service
	AlertForm     = "form"     // TargetID is a form
	AlertForward  = "forward"  // TargetID is a form destination
	AlertSender   = "sender"   // TargetID is a sender domain
	AlertAccount  = "account"  // TargetID is the user
)

// Alert tells a customer that something stopped delivering. Each provider or
// form has at most one open alert.
type Alert struct {
	ID         uuid.UUID  `json:"id" gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	UserID     uuid.UUID  `json:"-" gorm:"type:uuid;not null;index"`
	Kind       string     `json:"kind" gorm:"not null"`
	TargetID   uuid.UUID  `json:"target_id" gorm:"type:uuid;not null;index;uniqueIndex:idx_alerts_open,where:resolved_at IS NULL"`
	Title      string     `json:"title"`
	Message    string     `json:"message"`
	CreatedAt  time.Time  `json:"created_at"`
	LastSeenAt time.Time  `json:"last_seen_at"`
	EmailedAt  *time.Time `json:"emailed_at"`
	ResolvedAt *time.Time `json:"resolved_at"`
}
