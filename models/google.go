package models

import (
	"time"

	"github.com/google/uuid"
)

// DriveConnection lets the server save a customer's backups to their Google Drive.
type DriveConnection struct {
	ID           uuid.UUID  `json:"-" gorm:"type:uuid;primaryKey;default:gen_random_uuid()"`
	UserID       uuid.UUID  `json:"-" gorm:"type:uuid;not null;uniqueIndex"`
	Email        string     `json:"email"`
	RefreshToken string     `json:"-" gorm:"not null"` // Encrypted
	FolderID     string     `json:"-"`
	NextRunAt    *time.Time `json:"next_run_at" gorm:"index"` // Empty when Google no longer accepts the sign-in
	LastBackupAt *time.Time `json:"last_backup_at"`
	LastError    string     `json:"last_error"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"-"`
}
