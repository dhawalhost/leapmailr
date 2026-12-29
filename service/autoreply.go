package service

import (
	"errors"
	"time"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// AutoReplyInput holds the fields a customer may set. Fields left out of an
// update keep their value. An empty EmailServiceID means the default service.
type AutoReplyInput struct {
	EmailServiceID   *string `json:"email_service_id"`
	Name             *string `json:"name"`
	Subject          *string `json:"subject"`
	Body             *string `json:"body"`
	FromEmail        *string `json:"from_email"`
	FromName         *string `json:"from_name"`
	ReplyTo          *string `json:"reply_to"`
	IsActive         *bool   `json:"is_active"`
	TriggerOnForm    *bool   `json:"trigger_on_form"`
	TriggerOnAPI     *bool   `json:"trigger_on_api"`
	IncludeVariables *bool   `json:"include_variables"`
	DelaySeconds     *int    `json:"delay_seconds"`
}

func setIf[T any](dst, src *T) {
	if src != nil {
		*dst = *src
	}
}

func (in AutoReplyInput) apply(c *models.AutoReplyConfig) error {
	setIf(&c.Name, in.Name)
	setIf(&c.Subject, in.Subject)
	setIf(&c.Body, in.Body)
	setIf(&c.FromEmail, in.FromEmail)
	setIf(&c.FromName, in.FromName)
	setIf(&c.ReplyTo, in.ReplyTo)
	setIf(&c.IsActive, in.IsActive)
	setIf(&c.TriggerOnForm, in.TriggerOnForm)
	setIf(&c.TriggerOnAPI, in.TriggerOnAPI)
	setIf(&c.IncludeVariables, in.IncludeVariables)
	setIf(&c.DelaySeconds, in.DelaySeconds)
	if c.Name == "" || c.Subject == "" || c.Body == "" {
		return invalid("name, subject and body are required")
	}
	if c.DelaySeconds < 0 {
		return invalid("delay_seconds can't be negative")
	}
	if in.EmailServiceID == nil {
		return nil
	}
	id := uuid.Nil
	if *in.EmailServiceID != "" {
		var err error
		if id, err = uuid.Parse(*in.EmailServiceID); err != nil {
			return invalid("email_service_id is not a valid ID")
		}
	}
	if id != uuid.Nil && id != c.EmailServiceID {
		if _, err := NewEmailService().sendingService(&id, nil, c.UserID); err != nil {
			return err
		}
	}
	c.EmailServiceID = id
	return nil
}

// CreateAutoReply creates a new auto-reply configuration
func CreateAutoReply(userID uuid.UUID, in AutoReplyInput) (*models.AutoReplyConfig, error) {
	config := &models.AutoReplyConfig{UserID: userID, IsActive: true, TriggerOnForm: true, IncludeVariables: true}
	if err := in.apply(config); err != nil {
		return nil, err
	}
	return config, database.DB.Create(config).Error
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

// UpdateAutoReply changes the given fields of an auto-reply
func UpdateAutoReply(id, userID uuid.UUID, in AutoReplyInput) error {
	config, err := GetAutoReply(id, userID)
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if err := in.apply(config); err != nil {
		return err
	}
	return database.DB.Model(config).Select("*").Omit("id", "user_id", "created_at").Updates(config).Error
}

// DeleteAutoReply deletes an auto-reply configuration
func DeleteAutoReply(id uuid.UUID, userID uuid.UUID) error {
	result := database.DB.Where("id = ? AND user_id = ?", id, userID).Delete(&models.AutoReplyConfig{})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return ErrNotFound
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
