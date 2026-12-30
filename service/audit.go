package service

import (
	"encoding/json"
	"time"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// AuditService handles security audit logging (GAP-SEC-008)
type AuditService struct {
	db *gorm.DB
}

// NewAuditService creates a new audit service
func NewAuditService() *AuditService {
	return &AuditService{
		db: database.GetDB(),
	}
}

// AuditEventDetails represents structured details for audit events
type AuditEventDetails struct {
	Email      string                 `json:"email,omitempty"`
	Reason     string                 `json:"reason,omitempty"`
	Changes    map[string]interface{} `json:"changes,omitempty"`
	OldValue   interface{}            `json:"old_value,omitempty"`
	NewValue   interface{}            `json:"new_value,omitempty"`
	Additional map[string]interface{} `json:"additional,omitempty"`
}

// AuditEventParams holds parameters for audit logging
type AuditEventParams struct {
	UserID     *uuid.UUID
	Action     string
	Resource   string
	ResourceID *uuid.UUID
	Status     string
	IPAddress  string
	UserAgent  string
	Details    *AuditEventDetails
}

// LogEvent creates an audit log entry
func (s *AuditService) LogEvent(params *AuditEventParams) error {
	var detailsJSON string
	if params.Details != nil {
		bytes, err := json.Marshal(params.Details)
		if err != nil {
			detailsJSON = "{}"
		} else {
			detailsJSON = string(bytes)
		}
	}

	auditLog := models.AuditLog{
		UserID:     params.UserID,
		Action:     params.Action,
		Resource:   params.Resource,
		ResourceID: params.ResourceID,
		IPAddress:  params.IPAddress,
		UserAgent:  params.UserAgent,
		Status:     params.Status,
		Details:    detailsJSON,
		Timestamp:  time.Now(),
	}

	return s.db.Create(&auditLog).Error
}

// LogLogin logs login attempts
func (s *AuditService) LogLogin(userID *uuid.UUID, email string, success bool, ipAddress string, userAgent string, reason string) error {
	status := "success"
	if !success {
		status = "failure"
	}

	return s.LogEvent(&AuditEventParams{
		UserID:     userID,
		Action:     "login",
		Resource:   "user",
		ResourceID: userID,
		Status:     status,
		IPAddress:  ipAddress,
		UserAgent:  userAgent,
		Details: &AuditEventDetails{
			Email:  email,
			Reason: reason,
		},
	})
}

// LogPasswordChange logs password change events
func (s *AuditService) LogPasswordChange(userID uuid.UUID, ipAddress string, userAgent string) error {
	return s.LogEvent(&AuditEventParams{
		UserID:     &userID,
		Action:     "password_change",
		Resource:   "user",
		ResourceID: &userID,
		Status:     "success",
		IPAddress:  ipAddress,
		UserAgent:  userAgent,
	})
}

// LogAccountLocked logs account lockout events
func (s *AuditService) LogAccountLocked(userID uuid.UUID, email string, reason string, ipAddress string, userAgent string) error {
	return s.LogEvent(&AuditEventParams{
		UserID:     &userID,
		Action:     "account_locked",
		Resource:   "user",
		ResourceID: &userID,
		Status:     "success",
		IPAddress:  ipAddress,
		UserAgent:  userAgent,
		Details: &AuditEventDetails{
			Email:  email,
			Reason: reason,
		},
	})
}
