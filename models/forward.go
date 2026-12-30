package models

import (
	"time"

	"github.com/google/uuid"
)

// Kinds of form destination.
const (
	DestinationSlack   = "slack"
	DestinationDiscord = "discord"
	DestinationWebhook = "webhook"
)

// FormDestination is another app that gets a copy of every message sent
// through a form. Anyone who knows a Slack or Discord address can post there,
// so addresses are encrypted and never shown again.
type FormDestination struct {
	ID        uuid.UUID `json:"id" gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	UserID    uuid.UUID `json:"-" gorm:"type:uuid;not null;index"`
	FormID    uuid.UUID `json:"form_id" gorm:"type:uuid;not null;index"`
	Kind      string    `json:"kind" gorm:"not null"`
	Name      string    `json:"name" gorm:"not null"`
	Address   string    `json:"-" gorm:"not null"` // encrypted
	Secret    string    `json:"-"`                 // encrypted; signs requests to a web address
	CreatedAt time.Time `json:"created_at"`
}

// DestinationRequest adds a destination to a form.
type DestinationRequest struct {
	Kind    string `json:"kind" binding:"required,oneof=slack discord webhook"`
	Name    string `json:"name" binding:"max=60"`
	Address string `json:"address" binding:"required,max=2000"`
}

// Forward is one form message on its way to one destination. It stays after
// delivery, so the inbox can show what happened. The message itself is only
// kept in the inbox.
type Forward struct {
	ID            uuid.UUID  `json:"id" gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	UserID        uuid.UUID  `json:"-" gorm:"type:uuid;not null;index"`
	SubmissionID  uuid.UUID  `json:"-" gorm:"type:uuid;not null;uniqueIndex:idx_forward_once,priority:1"`
	DestinationID uuid.UUID  `json:"destination_id" gorm:"type:uuid;not null;index;uniqueIndex:idx_forward_once,priority:2"`
	Status        string     `json:"status" gorm:"not null"` // queued, retrying, sent or failed
	Error         string     `json:"error"`
	Attempts      int        `json:"attempts" gorm:"not null;default:0"`
	RunAt         *time.Time `json:"-" gorm:"index"` // empty once it was sent or failed
	LockedUntil   *time.Time `json:"-"`
	QueuedAt      time.Time  `json:"-" gorm:"not null;default:now()"` // changes when the owner sends it again
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}
