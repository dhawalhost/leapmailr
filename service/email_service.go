package service

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/message"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/provider"
	"github.com/dhawalhost/leapmailr/utils"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// EmailServiceManager handles email service operations
type EmailServiceManager struct {
	db *gorm.DB
}

// NewEmailServiceManager creates a new email service manager
func NewEmailServiceManager() *EmailServiceManager {
	return &EmailServiceManager{
		db: database.GetDB(),
	}
}

// CreateEmailService creates a new email service configuration
func (s *EmailServiceManager) CreateEmailService(req models.CreateEmailServiceRequest, userID uuid.UUID) (*models.EmailServiceResponse, error) {
	// Validate configuration based on provider
	if err := s.validateConfiguration(req.Provider, req.Configuration); err != nil {
		return nil, fmt.Errorf("invalid configuration: %w", err)
	}

	// Marshal configuration to JSON
	configJSON, err := json.Marshal(req.Configuration)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal configuration: %w", err)
	}

	// Encrypt configuration (GAP-SEC-005)
	encryption, err := utils.NewEncryptionService()
	if err != nil {
		return nil, fmt.Errorf("encryption service error: %w", err)
	}
	encryptedConfig, err := encryption.Encrypt(string(configJSON))
	if err != nil {
		return nil, fmt.Errorf("failed to encrypt configuration: %w", err)
	}

	// The first service in a project becomes its default, so sending works right away.
	if !req.IsDefault {
		var n int64
		if err := s.db.Model(&models.EmailService{}).Where("user_id = ? AND project_id IS NOT DISTINCT FROM ?", userID, req.ProjectID).Count(&n).Error; err != nil {
			return nil, err
		}
		req.IsDefault = n == 0
	}
	webhookToken, err := generateRandomKey(24)
	if err != nil {
		return nil, err
	}

	// If this is set as default, unset other defaults (within the same project if projectID is provided)
	if req.IsDefault {
		query := s.db.Model(&models.EmailService{}).
			Where("user_id = ? AND is_default = ?", userID, true)

		// If project_id is provided, only unset defaults within that project
		if req.ProjectID != nil {
			query = query.Where("project_id = ?", *req.ProjectID)
		} else {
			// If no project_id, unset defaults where project_id is NULL
			query = query.Where("project_id IS NULL")
		}

		if err := query.Update("is_default", false).Error; err != nil {
			return nil, fmt.Errorf("failed to unset previous default: %w", err)
		}
	}

	emailService := models.EmailService{
		UserID:           &userID,
		ProjectID:        req.ProjectID,
		Name:             req.Name,
		Provider:         req.Provider,
		Configuration:    encryptedConfig,
		FromEmail:        req.FromEmail,
		FromName:         req.FromName,
		ReplyToEmail:     req.ReplyToEmail,
		IsDefault:        req.IsDefault,
		Status:           "active",
		FailoverPriority: req.FailoverPriority,
		MaxPerSecond:     req.MaxPerSecond,
		WebhookToken:     webhookToken,
	}

	if err := s.db.Create(&emailService).Error; err != nil {
		return nil, fmt.Errorf("failed to create email service: %w", err)
	}

	return s.toResponse(&emailService), nil
}

// GetEmailService retrieves an email service by ID
func (s *EmailServiceManager) GetEmailService(serviceID, userID uuid.UUID) (*models.EmailServiceResponse, error) {
	var service models.EmailService
	err := s.db.Where("id = ? AND user_id = ?", serviceID, userID).First(&service).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, missing("email service")
		}
		return nil, fmt.Errorf("failed to get email service: %w", err)
	}

	return s.toResponse(&service), nil
}

// ListEmailServices retrieves all email services for a user
func (s *EmailServiceManager) ListEmailServices(userID uuid.UUID, filters models.EmailServiceFilters) ([]models.EmailServiceResponse, error) {
	var services []models.EmailService
	query := s.db.Where("user_id = ?", userID)

	if filters.ProjectID != nil {
		query = inProject(query, *filters.ProjectID)
	}

	if filters.Provider != "" {
		query = query.Where("provider = ?", filters.Provider)
	}

	if filters.Status != "" {
		query = query.Where("status = ?", filters.Status)
	}

	query = query.Order("is_default DESC, created_at DESC")

	if filters.Limit > 0 {
		query = query.Limit(filters.Limit)
	}

	if filters.Offset > 0 {
		query = query.Offset(filters.Offset)
	}

	if err := query.Find(&services).Error; err != nil {
		return nil, fmt.Errorf("failed to list email services: %w", err)
	}

	responses := make([]models.EmailServiceResponse, len(services))
	for i, service := range services {
		responses[i] = *s.toResponse(&service)
	}

	return responses, nil
}

// UpdateEmailService updates an existing email service
func (s *EmailServiceManager) UpdateEmailService(serviceID uuid.UUID, req models.UpdateEmailServiceRequest, userID uuid.UUID) (*models.EmailServiceResponse, error) {
	var service models.EmailService
	err := s.db.Where("id = ? AND user_id = ?", serviceID, userID).First(&service).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil, missing("email service")
		}
		return nil, fmt.Errorf("failed to get email service: %w", err)
	}

	// Update fields
	if req.Name != "" {
		service.Name = req.Name
	}

	if req.FromEmail != "" {
		service.FromEmail = req.FromEmail
	}

	if req.FromName != "" {
		service.FromName = req.FromName
	}

	if req.ReplyToEmail != "" {
		service.ReplyToEmail = req.ReplyToEmail
	}

	if req.Configuration != nil && service.Provider == provider.Gmail {
		return nil, invalid("connect Gmail again to change its login")
	}
	if req.Configuration != nil {
		// Validate configuration
		if err := s.validateConfiguration(service.Provider, req.Configuration); err != nil {
			return nil, fmt.Errorf("invalid configuration: %w", err)
		}

		configJSON, err := json.Marshal(req.Configuration)
		if err != nil {
			return nil, fmt.Errorf("failed to marshal configuration: %w", err)
		}

		// Encrypt configuration (GAP-SEC-005)
		encryption, err := utils.NewEncryptionService()
		if err != nil {
			return nil, fmt.Errorf("encryption service error: %w", err)
		}
		encryptedConfig, err := encryption.Encrypt(string(configJSON))
		if err != nil {
			return nil, fmt.Errorf("failed to encrypt configuration: %w", err)
		}
		service.Configuration = encryptedConfig
	}

	if req.IsDefault != nil && *req.IsDefault {
		// Unset other defaults
		if err := s.db.Model(&models.EmailService{}).
			Where("user_id = ? AND id != ? AND is_default = ? AND project_id IS NOT DISTINCT FROM ?", userID, serviceID, true, service.ProjectID).
			Update("is_default", false).Error; err != nil {
			return nil, fmt.Errorf("failed to unset previous default: %w", err)
		}
		service.IsDefault = true
	} else if req.IsDefault != nil {
		service.IsDefault = false
	}

	if req.Status != "" {
		service.Status = req.Status
	}
	if req.FailoverPriority != nil {
		service.FailoverPriority = *req.FailoverPriority
	}
	if req.MaxPerSecond != nil {
		service.MaxPerSecond = *req.MaxPerSecond
	}

	service.UpdatedAt = time.Now()

	if err := s.db.Save(&service).Error; err != nil {
		return nil, fmt.Errorf("failed to update email service: %w", err)
	}

	return s.toResponse(&service), nil
}

// DeleteEmailService deletes an email service
func (s *EmailServiceManager) DeleteEmailService(serviceID, userID uuid.UUID) error {
	var svc models.EmailService
	s.db.Take(&svc, "id = ? AND user_id = ?", serviceID, userID) // nothing is deleted below if it isn't there
	result := s.db.Where("id = ? AND user_id = ?", serviceID, userID).Delete(&models.EmailService{})
	if result.Error != nil {
		return fmt.Errorf("failed to delete email service: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return missing("email service")
	}
	if svc.Provider == provider.Gmail {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		disconnectGmail(ctx, s.db, svc)
	}
	return nil
}

// TestEmailService tests an email service by sending a test email
func (s *EmailServiceManager) TestEmailService(serviceID, userID uuid.UUID, req models.TestEmailServiceRequest) (*models.TestEmailServiceResponse, error) {
	var service models.EmailService
	err := s.db.Where("id = ? AND user_id = ?", serviceID, userID).First(&service).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return &models.TestEmailServiceResponse{
				Success: false,
				Error:   "Email service not found",
			}, nil
		}
		return nil, fmt.Errorf("failed to get email service: %w", err)
	}

	// Decrypt configuration first
	encryption, err := utils.NewEncryptionService()
	if err != nil {
		return &models.TestEmailServiceResponse{
			Success: false,
			Error:   "Failed to initialize encryption service",
		}, nil
	}

	decryptedConfig, err := encryption.Decrypt(service.Configuration)
	if err != nil {
		return &models.TestEmailServiceResponse{
			Success: false,
			Error:   "Failed to decrypt service configuration",
		}, nil
	}

	// Parse decrypted configuration
	var config map[string]interface{}
	if err := json.Unmarshal([]byte(decryptedConfig), &config); err != nil {
		return &models.TestEmailServiceResponse{
			Success: false,
			Error:   "Failed to parse service configuration",
		}, nil
	}

	// Validate configuration
	if err := s.validateConfiguration(service.Provider, config); err != nil {
		// Update service with error
		s.db.Model(&service).Updates(map[string]interface{}{
			"status":     "error",
			"last_error": err.Error(),
		})

		return &models.TestEmailServiceResponse{
			Success: false,
			Error:   err.Error(),
		}, nil
	}

	sender, err := provider.New(service.Provider, config)
	if err != nil {
		return &models.TestEmailServiceResponse{Success: false, Error: err.Error()}, nil
	}

	if why, err := NewSenderService().Refused(service.FromEmail, service, userID); err != nil {
		return nil, err
	} else if why != "" {
		return &models.TestEmailServiceResponse{Success: false, Error: why}, nil
	}

	emailLog := models.EmailLog{UserID: &userID, ServiceID: &service.ID, FromEmail: service.FromEmail, FromName: service.FromName,
		ToEmail: req.ToEmail, Subject: "LeapMailr test email", Status: models.StatusSending, MessageID: message.NewID(service.FromEmail), Metadata: "{}"}
	if err := s.db.Create(&emailLog).Error; err != nil {
		return nil, err
	}
	r, err := message.Render(message.Content{Subject: emailLog.Subject,
		HTML: `<p>It works. LeapMailr can send email through <strong>{{.name}}</strong>.</p>`,
		Text: "It works. LeapMailr can send email through {{.name}}."}, map[string]interface{}{"name": service.Name})
	if err != nil {
		return nil, err
	}
	msg, err := message.Build(message.Message{FromEmail: service.FromEmail, FromName: service.FromName, ToEmail: req.ToEmail,
		ReplyTo: service.ReplyToEmail, Subject: r.Subject, HTML: r.HTML, Text: r.Text, MessageID: emailLog.MessageID})
	if err != nil {
		return nil, err
	}

	// Sent directly, not queued: the person is waiting to see whether it works.
	if err := sender.Send(context.Background(), provider.Envelope{From: service.FromEmail, To: req.ToEmail, Data: msg}); err != nil {
		s.db.Model(&emailLog).Updates(map[string]interface{}{"status": models.StatusFailed, "error_message": err.Error()})
		s.db.Model(&service).Updates(map[string]interface{}{"status": "error", "last_error": err.Error()})
		return &models.TestEmailServiceResponse{Success: false, Error: "Failed to send test email: " + err.Error()}, nil
	}
	s.db.Model(&emailLog).Updates(map[string]interface{}{"status": models.StatusSent, "sent_at": time.Now()})
	s.db.Model(&service).Updates(map[string]interface{}{"status": "active", "last_error": ""})
	NewAlertService().Resolve(service.ID)
	return &models.TestEmailServiceResponse{Success: true, Message: "Test email accepted by " + service.Name + " for " + req.ToEmail}, nil
}

// SetDefault sets an email service as the default
func (s *EmailServiceManager) SetDefault(serviceID, userID uuid.UUID) error {
	// First, verify the service exists and belongs to the user
	var service models.EmailService
	err := s.db.Where("id = ? AND user_id = ?", serviceID, userID).First(&service).Error
	if err != nil {
		if err == gorm.ErrRecordNotFound {
			return missing("email service")
		}
		return fmt.Errorf("failed to get email service: %w", err)
	}

	// Unset all other defaults for this user
	if err := s.db.Model(&models.EmailService{}).
		Where("user_id = ? AND id != ? AND project_id IS NOT DISTINCT FROM ?", userID, serviceID, service.ProjectID).
		Update("is_default", false).Error; err != nil {
		return fmt.Errorf("failed to unset previous defaults: %w", err)
	}

	// Set this one as default
	if err := s.db.Model(&service).Update("is_default", true).Error; err != nil {
		return fmt.Errorf("failed to set default: %w", err)
	}

	return nil
}

// Helper functions

func (s *EmailServiceManager) toResponse(service *models.EmailService) *models.EmailServiceResponse {
	response := &models.EmailServiceResponse{
		ID:               service.ID,
		Name:             service.Name,
		Provider:         service.Provider,
		FromEmail:        service.FromEmail,
		FromName:         service.FromName,
		ReplyToEmail:     service.ReplyToEmail,
		IsDefault:        service.IsDefault,
		Status:           service.Status,
		LastError:        service.LastError,
		CreatedAt:        service.CreatedAt,
		UpdatedAt:        service.UpdatedAt,
		FailoverPriority: service.FailoverPriority,
		MaxPerSecond:     service.MaxPerSecond,
	}
	if service.UserID != nil {
		// A failed lookup only hides the hint. Sending checks again.
		response.SenderProblem, _ = NewSenderService().Refused(service.FromEmail, *service, *service.UserID)
	}
	if service.WebhookToken != "" && service.Provider != provider.Gmail {
		kind := "generic"
		host := provider.Host(service.Provider, service.Configuration)
		for _, p := range []string{"sendgrid", "mailgun"} {
			if service.Provider == p || strings.Contains(host, p) {
				kind = p
			}
		}
		response.WebhookURL = utils.GetBaseURL() + "/api/v1/webhooks/" + kind + "/" + service.WebhookToken
	}

	// Add provider metadata (logo and color)
	metadata := getProviderMetadata(service.Provider)
	response.ProviderLogo = metadata.Logo
	response.ProviderColor = metadata.Color

	// Decrypt and add safe config preview (GAP-SEC-005)
	encryption, err := utils.NewEncryptionService()
	if err == nil {
		decryptedConfig, err := encryption.Decrypt(service.Configuration)
		if err == nil {
			var config map[string]interface{}
			if err := json.Unmarshal([]byte(decryptedConfig), &config); err == nil {
				response.ConfigPreview = s.createConfigPreview(service.Provider, config)
			}
		} else {
			// If decryption fails, try to parse as unencrypted (for backward compatibility)
			var config map[string]interface{}
			if err := json.Unmarshal([]byte(service.Configuration), &config); err == nil {
				response.ConfigPreview = s.createConfigPreview(service.Provider, config)
			}
		}
	}

	return response
}

// ProviderMetadata holds display metadata for each provider
type ProviderMetadata struct {
	Logo  string
	Color string
}

// getProviderMetadata returns the logo SVG and brand color for each provider
func getProviderMetadata(provider string) ProviderMetadata {
	metadata := map[string]ProviderMetadata{
		"smtp": {
			Logo:  `<svg viewBox="0 0 24 24" fill="none"><rect x="3" y="5" width="18" height="14" rx="2" stroke="currentColor" stroke-width="2"/><path d="M3 8l9 6 9-6" stroke="currentColor" stroke-width="2" stroke-linecap="round"/></svg>`,
			Color: "#4A90E2",
		},
		"sendgrid": {
			Logo:  `<svg viewBox="0 0 200 200" fill="currentColor"><path d="M50 50h33.33v33.33H50V50zm0 66.67h33.33V150H50v-33.33zm66.67-66.67H150v33.33h-33.33V50zm0 66.67H150V150h-33.33v-33.33zM50 116.67h33.33v-33.34H50v33.34zm66.67 0H150v-33.34h-33.33v33.34z"/></svg>`,
			Color: "#1A82E2",
		},
		"mailgun": {
			Logo:  `<svg viewBox="0 0 200 200" fill="currentColor"><circle cx="100" cy="100" r="80" fill="none" stroke="currentColor" stroke-width="8"/><circle cx="100" cy="100" r="35"/><path d="M100 20v20m0 120v20m80-80h-20M20 100h20" stroke="currentColor" stroke-width="8" stroke-linecap="round"/></svg>`,
			Color: "#F06B66",
		},
		"ses": {
			Logo:  `<svg viewBox="0 0 200 200" fill="currentColor"><path d="M100 20L40 60v50l60 40 60-40V60L100 20z"/><path d="M100 80L60 100v40l40 25 40-25v-40L100 80z" opacity="0.6"/><path d="M55 115l-10 7 4 12 10-7-4-12m90-25l10-7-4-12-10 7 4 12M25 90l12 3 2-12-12-3-2 12m150 20l-12-3-2 12 12 3 2-12"/></svg>`,
			Color: "#FF9900",
		},
		"postmark": {
			Logo:  `<svg viewBox="0 0 200 200" fill="currentColor"><path d="M160 40H40c-8 0-16 8-16 16v88c0 8 8 16 16 16h120c8 0 16-8 16-16V56c0-8-8-16-16-16zm0 32l-60 40-60-40V56l60 40 60-40v16z"/><circle cx="100" cy="100" r="15" fill="white"/></svg>`,
			Color: "#FFCC00",
		},
		"resend": {
			Logo:  `<svg viewBox="0 0 200 200" fill="currentColor"><path d="M20 160l160-80-160-80v60l120 20-120 20v60z"/><path d="M140 100l-20 20v-40l20 20z" opacity="0.7"/></svg>`,
			Color: "#000000",
		},
	}

	if meta, ok := metadata[provider]; ok {
		return meta
	}

	// Default fallback
	return ProviderMetadata{
		Logo:  `<svg viewBox="0 0 24 24" fill="none"><rect x="3" y="5" width="18" height="14" rx="2" stroke="currentColor" stroke-width="2"/><path d="M3 8l9 6 9-6" stroke="currentColor" stroke-width="2" stroke-linecap="round"/></svg>`,
		Color: "#4A90E2",
	}
}

func (s *EmailServiceManager) createConfigPreview(provider string, config map[string]interface{}) map[string]string {
	preview := make(map[string]string)

	switch provider {
	case "smtp":
		if host, ok := config["host"].(string); ok {
			preview["host"] = host
		}
		if port, ok := config["port"].(float64); ok {
			preview["port"] = fmt.Sprintf("%.0f", port)
		}
		if username, ok := config["username"].(string); ok {
			preview["username"] = maskString(username)
		}
		if fromEmail, ok := config["from_email"].(string); ok {
			preview["from_email"] = fromEmail
		}

	case "sendgrid":
		if fromEmail, ok := config["from_email"].(string); ok {
			preview["from_email"] = fromEmail
		}
		preview["api_key"] = "***"

	case "mailgun":
		if domain, ok := config["domain"].(string); ok {
			preview["domain"] = domain
		}
		if fromEmail, ok := config["from_email"].(string); ok {
			preview["from_email"] = fromEmail
		}
		preview["api_key"] = "***"

	case "ses":
		if region, ok := config["region"].(string); ok {
			preview["region"] = region
		}
		if fromEmail, ok := config["from_email"].(string); ok {
			preview["from_email"] = fromEmail
		}
		preview["access_key"] = "***"

	case "gmail":
		if email, ok := config["email"].(string); ok {
			preview["account"] = email
		}

	case "postmark", "resend":
		if fromEmail, ok := config["from_email"].(string); ok {
			preview["from_email"] = fromEmail
		}
		preview["api_key"] = "***"
	}

	return preview
}

// validateRequiredFields checks if all required fields are present in the configuration
func validateRequiredFields(config map[string]interface{}, required []string) error {
	for _, field := range required {
		if _, ok := config[field]; !ok {
			return invalid("missing required field: %s", field)
		}
	}
	return nil
}

func (s *EmailServiceManager) validateConfiguration(kind string, config map[string]interface{}) error {
	var err error
	if host, _ := config["host"].(string); host != "" {
		err = validateRequiredFields(config, []string{"host", "port"})
	} else {
		switch kind {
		case provider.Gmail:
			err = validateRequiredFields(config, []string{"refresh_token", "email"})
		case "smtp":
			err = validateRequiredFields(config, []string{"host", "port"})
		case "sendgrid", "resend":
			err = validateRequiredFields(config, []string{"api_key"})
		case "ses":
			err = validateRequiredFields(config, []string{"region", "access_key", "secret_key"})
		case "postmark":
			err = validateRequiredFields(config, []string{"server_token"})
		case "mailgun":
			err = invalid("mailgun needs SMTP credentials: set host, port, username and password from your Mailgun domain settings")
		default:
			err = invalid("unsupported provider: %s", kind)
		}
	}
	if err != nil {
		return err
	}
	_, err = provider.New(kind, config)
	return err
}

func maskString(s string) string {
	if len(s) <= 4 {
		return "***"
	}
	return s[:2] + "***" + s[len(s)-2:]
}
