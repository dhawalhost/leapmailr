package service

import (
	"errors"
	"time"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// CreateAutoReply creates a new auto-reply configuration
func CreateAutoReply(config *models.AutoReplyConfig) error {
	if config.UserID == uuid.Nil {
		return errors.New("user_id is required")
	}
	if config.Name == "" {
		return errors.New("name is required")
	}
	if config.Subject == "" {
		return errors.New("subject is required")
	}
	if config.Body == "" {
		return errors.New("body is required")
	}

	return database.DB.Create(config).Error
}

// GetAutoReply retrieves a single auto-reply configuration by ID
func GetAutoReply(id uuid.UUID, userID uuid.UUID) (*models.AutoReplyConfig, error) {
	var config models.AutoReplyConfig
	err := database.DB.Where("id = ? AND user_id = ?", id, userID).First(&config).Error
	if err != nil {
		return nil, err
	}
	return &config, nil
}

// ListAutoReplies lists all auto-reply configurations for a user
func ListAutoReplies(userID uuid.UUID) ([]models.AutoReplyConfig, error) {
	var configs []models.AutoReplyConfig
	err := database.DB.Where("user_id = ?", userID).Order("created_at DESC").Find(&configs).Error
	return configs, err
}

// UpdateAutoReply updates an existing auto-reply configuration
func UpdateAutoReply(id uuid.UUID, userID uuid.UUID, updates map[string]interface{}) error {
	result := database.DB.Model(&models.AutoReplyConfig{}).
		Where("id = ? AND user_id = ?", id, userID).
		Updates(updates)

	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.New("auto-reply not found")
	}
	return nil
}

// DeleteAutoReply deletes an auto-reply configuration
func DeleteAutoReply(id uuid.UUID, userID uuid.UUID) error {
	result := database.DB.Where("id = ? AND user_id = ?", id, userID).Delete(&models.AutoReplyConfig{})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return errors.New("auto-reply not found")
	}
	return nil
}

// GetActiveAutoReplyForService retrieves the active auto-reply for a specific email service
func GetActiveAutoReplyForService(userID uuid.UUID, serviceID uuid.UUID, isFormSubmission bool) (*models.AutoReplyConfig, error) {
	var config models.AutoReplyConfig
	query := database.DB.Where("user_id = ? AND is_active = ?", userID, true)

	// Check trigger type
	if isFormSubmission {
		query = query.Where("trigger_on_form = ?", true)
	} else {
		query = query.Where("trigger_on_api = ?", true)
	}

	// If serviceID is provided, prioritize service-specific auto-reply
	if serviceID != uuid.Nil {
		err := query.Session(&gorm.Session{}).Where("email_service_id = ?", serviceID).First(&config).Error
		if err == nil {
			return &config, nil
		}
	}

	// Fall back to global auto-reply (no specific service)
	err := query.Session(&gorm.Session{}).Where("email_service_id = ?", uuid.Nil).First(&config).Error
	if err != nil {
		return nil, err
	}

	return &config, nil
}

// SendAutoReply queues an automatic reply to the recipient.
func SendAutoReply(config *models.AutoReplyConfig, recipient string, vars map[string]interface{}) error {
	suppressed, _, err := NewSuppressionService().IsEmailSuppressed(recipient, config.UserID)
	if err != nil {
		return err
	}
	if suppressed {
		return nil
	}
	emails := NewEmailService()
	svc, err := emails.sendingService(&config.EmailServiceID, nil, config.UserID)
	if err != nil {
		return err
	}
	t := models.Template{Subject: config.Subject, HTMLContent: config.Body}
	if !config.IncludeVariables {
		vars = nil
	}
	_, err = emails.enqueue(draft{userID: config.UserID, template: t, service: svc, params: vars, toEmail: recipient,
		fromEmail: config.FromEmail, fromName: config.FromName, replyTo: config.ReplyTo,
		delay: time.Duration(config.DelaySeconds) * time.Second, metadata: `{"auto_reply": true}`})

	entry := &models.AutoReplyLog{AutoReplyID: config.ID, UserID: config.UserID, RecipientEmail: recipient,
		Subject: config.Subject, Status: "queued", SentAt: time.Now()}
	if err != nil {
		entry.Status, entry.ErrorMessage = "failed", err.Error()
	}
	database.DB.Create(entry)
	wakeQueue()
	return err
}

// GetAutoReplyLogs retrieves auto-reply logs for a user
func GetAutoReplyLogs(userID uuid.UUID, limit int) ([]models.AutoReplyLog, error) {
	var logs []models.AutoReplyLog
	query := database.DB.Where("user_id = ?", userID).Order("created_at DESC")

	if limit > 0 {
		query = query.Limit(limit)
	}

	err := query.Find(&logs).Error
	return logs, err
}

// GetAutoReplyLogsByConfig retrieves logs for a specific auto-reply configuration
func GetAutoReplyLogsByConfig(configID uuid.UUID, userID uuid.UUID, limit int) ([]models.AutoReplyLog, error) {
	var logs []models.AutoReplyLog
	query := database.DB.Where("auto_reply_id = ? AND user_id = ?", configID, userID).Order("created_at DESC")

	if limit > 0 {
		query = query.Limit(limit)
	}

	err := query.Find(&logs).Error
	return logs, err
}
