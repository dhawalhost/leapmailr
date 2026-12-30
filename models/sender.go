package models

import (
	"time"

	"github.com/google/uuid"
)

// SenderDomain is a domain a customer sends from. Its TXT record proves that
// it is theirs. Two accounts can verify the same domain, each with its own record.
type SenderDomain struct {
	ID         uuid.UUID  `json:"id" gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	UserID     uuid.UUID  `json:"-" gorm:"type:uuid;not null;uniqueIndex:idx_sender_domain,priority:1"`
	Domain     string     `json:"domain" gorm:"not null;uniqueIndex:idx_sender_domain,priority:2"`
	Token      string     `json:"-" gorm:"not null"`
	VerifiedAt *time.Time `json:"verified_at"`
	// MissingSince is set when the record of a verified domain disappears.
	MissingSince *time.Time `json:"missing_since"`
	CheckedAt    *time.Time `json:"checked_at" gorm:"index"`
	SPF          bool       `json:"spf" gorm:"not null;default:false"`
	DMARC        bool       `json:"dmarc" gorm:"not null;default:false"`
	CreatedAt    time.Time  `json:"created_at"`

	RecordName  string `json:"record_name" gorm:"-"`
	RecordValue string `json:"record_value" gorm:"-"`
}
