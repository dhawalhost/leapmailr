package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// EmailService represents an email service provider configuration
type EmailService struct {
	ID             uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID         *uuid.UUID `json:"user_id,omitempty" gorm:"type:uuid"`
	OrganizationID *uuid.UUID `json:"organization_id,omitempty" gorm:"type:uuid"`
	ProjectID      *uuid.UUID `json:"project_id,omitempty" gorm:"type:uuid;index"`
	Name           string     `json:"name" gorm:"not null"`
	Provider       string     `json:"provider" gorm:"not null"`   // smtp, sendgrid, mailgun, ses, etc.
	Configuration  string     `json:"-" gorm:"type:text"`         // Encrypted JSON config (SMTP credentials) - stored as encrypted text
	FromEmail      string     `json:"from_email" gorm:"not null"` // Sender email address (shown to recipients)
	FromName       string     `json:"from_name"`                  // Sender name (shown to recipients)
	ReplyToEmail   string     `json:"reply_to_email,omitempty"`   // Reply-to email address
	IsDefault      bool       `json:"is_default" gorm:"default:false"`
	Status         string     `json:"status" gorm:"default:'active'"` // active, inactive, error
	LastError      string     `json:"last_error,omitempty"`
	// FailoverPriority makes this a backup: 1 is tried first, 0 means never.
	FailoverPriority int       `json:"failover_priority" gorm:"not null;default:0"`
	MaxPerSecond     int       `json:"max_per_second" gorm:"not null;default:0"` // 0 uses the default
	WebhookToken     string    `json:"-" gorm:"index"`                           // secret part of the webhook URL
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`

	// Relationships
	User         *User         `json:"user,omitempty" gorm:"foreignKey:UserID"`
	Organization *Organization `json:"organization,omitempty" gorm:"foreignKey:OrganizationID"`
	Project      *Project      `json:"project,omitempty" gorm:"foreignKey:ProjectID"`
	EmailLogs    []EmailLog    `json:"email_logs,omitempty" gorm:"foreignKey:ServiceID;constraint:OnDelete:SET NULL"`
}

// Template represents an email template
type Template struct {
	ID             uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID         *uuid.UUID `json:"user_id,omitempty" gorm:"type:uuid"`
	OrganizationID *uuid.UUID `json:"organization_id,omitempty" gorm:"type:uuid"`
	ProjectID      *uuid.UUID `json:"project_id,omitempty" gorm:"type:uuid;index"`
	Name           string     `json:"name" gorm:"not null"`
	Description    string     `json:"description"`
	Subject        string     `json:"subject"`
	HTMLContent    string     `json:"html_content" gorm:"type:text"`
	TextContent    string     `json:"text_content" gorm:"type:text"`
	Variables      string     `json:"variables" gorm:"type:jsonb"` // JSON array of variable names
	// Design holds the blocks of the visual editor, which writes the HTML and the
	// text from them. It is empty for templates written as HTML.
	Design              json.RawMessage `json:"design,omitempty" gorm:"type:jsonb"`
	SampleData          json.RawMessage `json:"sample_data,omitempty" gorm:"type:jsonb"` // values for the preview
	Category            string          `json:"category" gorm:"default:'custom'"`        // contact_form, newsletter, transactional, notification, custom, auto_reply
	IsDefault           bool            `json:"is_default" gorm:"default:false"`         // System default template
	IsPublic            bool            `json:"is_public" gorm:"default:false"`          // Available to all users
	ClonedFrom          *uuid.UUID      `json:"cloned_from,omitempty" gorm:"type:uuid"`  // ID of original template if cloned
	Version             int             `json:"version" gorm:"default:1"`
	IsActive            bool            `json:"is_active" gorm:"default:true"`
	UsageCount          int64           `json:"usage_count" gorm:"default:0"`                      // Track how many times template is used
	PreviewImage        string          `json:"preview_image,omitempty"`                           // URL to template preview image
	FromEmail           string          `json:"from_email,omitempty"`                              // Override service from_email if set
	FromName            string          `json:"from_name,omitempty"`                               // Override service from_name if set
	ReplyToEmail        string          `json:"reply_to_email,omitempty"`                          // Override service reply_to_email if set
	AutoReplyEnabled    bool            `json:"auto_reply_enabled" gorm:"default:false"`           // Enable auto-reply for this template
	AutoReplyTemplateID *uuid.UUID      `json:"auto_reply_template_id,omitempty" gorm:"type:uuid"` // Template to use for auto-reply
	CreatedAt           time.Time       `json:"created_at"`
	UpdatedAt           time.Time       `json:"updated_at"`

	// Relationships
	User              *User         `json:"user,omitempty" gorm:"foreignKey:UserID"`
	Organization      *Organization `json:"organization,omitempty" gorm:"foreignKey:OrganizationID"`
	Project           *Project      `json:"project,omitempty" gorm:"foreignKey:ProjectID"`
	EmailLogs         []EmailLog    `json:"email_logs,omitempty" gorm:"foreignKey:TemplateID"`
	AutoReplyTemplate *Template     `json:"auto_reply_template,omitempty" gorm:"foreignKey:AutoReplyTemplateID"`
}

// EmailLog represents an email sending log
type EmailLog struct {
	ID             uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	UserID         *uuid.UUID `json:"user_id,omitempty" gorm:"type:uuid;index;uniqueIndex:idx_email_idempotency,priority:1;index:idx_email_user_created,priority:1"`
	OrganizationID *uuid.UUID `json:"organization_id,omitempty" gorm:"type:uuid"`
	TemplateID     *uuid.UUID `json:"template_id,omitempty" gorm:"type:uuid"`
	ServiceID      *uuid.UUID `json:"service_id,omitempty" gorm:"type:uuid"`
	MessageID      string     `json:"message_id" gorm:"index"` // Provider message ID
	FromEmail      string     `json:"from_email" gorm:"not null"`
	FromName       string     `json:"from_name"`
	ToEmail        string     `json:"to_email" gorm:"not null"`
	ToName         string     `json:"to_name"`
	Subject        string     `json:"subject"`
	Status         string     `json:"status" gorm:"default:'queued'"` // queued, sent, delivered, bounced, failed, opened, clicked
	ErrorMessage   string     `json:"error_message,omitempty"`
	BatchID        *uuid.UUID `json:"batch_id,omitempty" gorm:"type:uuid;index"`
	IdempotencyKey string     `json:"-" gorm:"uniqueIndex:idx_email_idempotency,priority:2,where:idempotency_key <> ''"`
	ScheduledAt    *time.Time `json:"scheduled_at,omitempty"`
	Metadata       string     `json:"metadata,omitempty" gorm:"type:jsonb"` // Additional data
	SentAt         *time.Time `json:"sent_at"`
	DeliveredAt    *time.Time `json:"delivered_at"`
	OpenedAt       *time.Time `json:"opened_at"`
	ClickedAt      *time.Time `json:"clicked_at"`
	ComplainedAt   *time.Time `json:"complained_at,omitempty"`
	CreatedAt      time.Time  `json:"created_at" gorm:"index:idx_email_user_created,priority:2"`
	UpdatedAt      time.Time  `json:"updated_at"`

	// Relationships
	User         *User          `json:"user,omitempty" gorm:"foreignKey:UserID"`
	Organization *Organization  `json:"organization,omitempty" gorm:"foreignKey:OrganizationID"`
	Template     *Template      `json:"template,omitempty" gorm:"foreignKey:TemplateID;constraint:OnDelete:SET NULL"`
	Service      *EmailService  `json:"service,omitempty" gorm:"foreignKey:ServiceID;constraint:OnDelete:SET NULL"`
	Attempts     []EmailAttempt `json:"attempts,omitempty" gorm:"foreignKey:EmailLogID"`
}

// EmailRequest represents a request to send an email. Its content is a template,
// or a subject with html, text or both.
type EmailRequest struct {
	ServiceID          *uuid.UUID             `json:"service_id,omitempty"`
	TemplateID         uuid.UUID              `json:"template_id"`
	HTML               string                 `json:"html,omitempty" binding:"omitempty,max=1048576"`
	Text               string                 `json:"text,omitempty" binding:"omitempty,max=524288"`
	ToEmail            string                 `json:"to_email" binding:"required,email,max=255"`
	ToName             string                 `json:"to_name,omitempty" binding:"omitempty,max=255"`
	FromEmail          string                 `json:"from_email,omitempty" binding:"omitempty,email,max=255"`
	FromName           string                 `json:"from_name,omitempty" binding:"omitempty,max=255"`
	Subject            string                 `json:"subject,omitempty" binding:"omitempty,max=500"`
	TemplateParams     map[string]interface{} `json:"template_params,omitempty"`
	Attachments        []EmailAttachment      `json:"attachments,omitempty" binding:"omitempty,max=10,dive"`
	ScheduleAt         *time.Time             `json:"schedule_at,omitempty"`
	Tags               []string               `json:"tags,omitempty" binding:"omitempty,max=20,dive,max=50"`
	EnableTracking     bool                   `json:"enable_tracking"` // Enable open and click tracking
	ReplyTo            string                 `json:"reply_to,omitempty" binding:"omitempty,email,max=255"`
	IncludeUnsubscribe bool                   `json:"include_unsubscribe,omitempty"` // adds one-click unsubscribe headers
	IdempotencyKey     string                 `json:"idempotency_key,omitempty" binding:"omitempty,max=255"`
	// Auto-reply configuration (template-based)
	AutoReplyEnabled    bool       `json:"auto_reply_enabled,omitempty"`
	AutoReplyTemplateID *uuid.UUID `json:"auto_reply_template_id,omitempty"`
}

// BulkEmailRequest represents a request to send bulk emails
type BulkEmailRequest struct {
	ServiceID          *uuid.UUID             `json:"service_id,omitempty"`
	TemplateID         uuid.UUID              `json:"template_id" binding:"required"`
	Recipients         []EmailRecipient       `json:"recipients" binding:"required,min=1,max=1000"`
	FromEmail          string                 `json:"from_email,omitempty" binding:"omitempty,email,max=255"`
	FromName           string                 `json:"from_name,omitempty" binding:"omitempty,max=255"`
	Subject            string                 `json:"subject,omitempty" binding:"omitempty,max=500"`
	DefaultParams      map[string]interface{} `json:"default_params,omitempty"`
	ScheduleAt         *time.Time             `json:"schedule_at,omitempty"`
	Tags               []string               `json:"tags,omitempty" binding:"omitempty,max=20,dive,max=50"`
	EnableTracking     bool                   `json:"enable_tracking"`               // Enable open and click tracking
	IncludeUnsubscribe *bool                  `json:"include_unsubscribe,omitempty"` // on unless set to false
}

// EmailHistoryFilters narrows the email history
type EmailHistoryFilters struct {
	Status  string
	Search  string
	BatchID *uuid.UUID
	Limit   int
	Offset  int
}

// EmailRecipient represents a recipient in bulk email
type EmailRecipient struct {
	Email          string                 `json:"email" binding:"required,email,max=255"`
	Name           string                 `json:"name,omitempty" binding:"omitempty,max=255"`
	TemplateParams map[string]interface{} `json:"template_params,omitempty"`
}

// EmailAttachment represents an email attachment
type EmailAttachment struct {
	Filename    string `json:"filename" binding:"required,max=255"`
	ContentType string `json:"content_type" binding:"omitempty,max=100"`
	Content     []byte `json:"content" binding:"required,max=10485760"` // 10MB max
	Size        int64  `json:"size" binding:"max=10485760"`             // 10MB max
}

// WebhookEvent represents a webhook event
type WebhookEvent struct {
	ID         uuid.UUID              `json:"id" gorm:"type:uuid;primary_key;default:gen_random_uuid()"`
	EmailLogID uuid.UUID              `json:"email_log_id" gorm:"type:uuid;not null"`
	Event      string                 `json:"event" gorm:"not null"` // sent, delivered, bounced, opened, clicked, etc.
	Data       map[string]interface{} `json:"data" gorm:"type:jsonb"`
	CreatedAt  time.Time              `json:"created_at"`

	EmailLog EmailLog `json:"email_log" gorm:"foreignKey:EmailLogID"`
}

// Template management models

// CreateTemplateRequest represents a request to create a template
type CreateTemplateRequest struct {
	ProjectID           *uuid.UUID      `json:"project_id,omitempty"`
	Name                string          `json:"name" binding:"required,max=255"`
	Description         string          `json:"description,omitempty" binding:"omitempty,max=1000"`
	Subject             string          `json:"subject" binding:"required,max=500"`
	HTMLContent         string          `json:"html_content,omitempty" binding:"omitempty,max=1048576"` // 1MB max
	TextContent         string          `json:"text_content,omitempty" binding:"omitempty,max=524288"`  // 512KB max
	Variables           string          `json:"variables,omitempty" binding:"omitempty,max=10000"`      // JSON array of variable names
	Design              json.RawMessage `json:"design,omitempty" binding:"max=524288"`
	SampleData          json.RawMessage `json:"sample_data,omitempty" binding:"max=65536"`
	FromEmail           string          `json:"from_email,omitempty" binding:"omitempty,email,max=255"`
	FromName            string          `json:"from_name,omitempty" binding:"omitempty,max=255"`
	ReplyToEmail        string          `json:"reply_to_email,omitempty" binding:"omitempty,email,max=255"`
	AutoReplyEnabled    bool            `json:"auto_reply_enabled,omitempty"`
	AutoReplyTemplateID *uuid.UUID      `json:"auto_reply_template_id,omitempty"`
}

// UpdateTemplateRequest represents a request to update a template
type UpdateTemplateRequest struct {
	Name                string          `json:"name,omitempty" binding:"omitempty,max=255"`
	Description         string          `json:"description,omitempty" binding:"omitempty,max=1000"`
	Subject             string          `json:"subject,omitempty" binding:"omitempty,max=500"`
	HTMLContent         *string         `json:"html_content,omitempty" binding:"omitempty,max=1048576"` // 1MB max
	TextContent         *string         `json:"text_content,omitempty" binding:"omitempty,max=524288"`  // 512KB max
	Variables           string          `json:"variables,omitempty" binding:"omitempty,max=10000"`
	Design              json.RawMessage `json:"design,omitempty" binding:"max=524288"` // dropped when html_content changes without it
	SampleData          json.RawMessage `json:"sample_data,omitempty" binding:"max=65536"`
	IsActive            *bool           `json:"is_active,omitempty"`
	FromEmail           string          `json:"from_email,omitempty" binding:"omitempty,email,max=255"`
	FromName            string          `json:"from_name,omitempty" binding:"omitempty,max=255"`
	ReplyToEmail        string          `json:"reply_to_email,omitempty" binding:"omitempty,email,max=255"`
	AutoReplyEnabled    *bool           `json:"auto_reply_enabled,omitempty"`
	AutoReplyTemplateID *uuid.UUID      `json:"auto_reply_template_id,omitempty"`
}

// TemplateFilters represents filters for listing templates
type TemplateFilters struct {
	ProjectID *uuid.UUID `json:"project_id,omitempty"`
	IsActive  *bool      `json:"is_active,omitempty"`
	Name      string     `json:"name,omitempty"`
	OrderBy   string     `json:"order_by,omitempty"`
	Limit     int        `json:"limit,omitempty"`
	Offset    int        `json:"offset,omitempty"`
}

// TemplatePreviewRequest is a template that may not be saved yet, with values.
type TemplatePreviewRequest struct {
	Subject     string                 `json:"subject" binding:"max=500"`
	HTMLContent string                 `json:"html_content" binding:"max=1048576"`
	TextContent string                 `json:"text_content" binding:"max=524288"`
	Data        map[string]interface{} `json:"data"`

	// For a test email only.
	ToEmail   string     `json:"to_email" binding:"omitempty,email,max=255"`
	ProjectID *uuid.UUID `json:"project_id"`
}

// TemplateProblem says what is wrong with a template, and where.
type TemplateProblem struct {
	Part    string `json:"part"`           // subject, html or text
	Line    int    `json:"line,omitempty"` // counted from 1
	Message string `json:"message"`
}

// TemplateTestResult represents the result of testing a template
type TemplateTestResult struct {
	Success     bool   `json:"success"`
	Error       string `json:"error,omitempty"`
	Subject     string `json:"subject,omitempty"`
	HTMLContent string `json:"html_content,omitempty"`
	TextContent string `json:"text_content,omitempty"`
}

// TemplateVersion represents a template version (for version history)
type TemplateVersion struct {
	ID          uuid.UUID `json:"id"`
	Version     int       `json:"version"`
	Name        string    `json:"name"`
	Subject     string    `json:"subject"`
	HTMLContent string    `json:"html_content"`
	TextContent string    `json:"text_content"`
	CreatedAt   time.Time `json:"created_at"`
	IsActive    bool      `json:"is_active"`
	Visual      bool      `json:"visual"`
}

// Email Service management models

// CreateEmailServiceRequest represents a request to create an email service
type CreateEmailServiceRequest struct {
	ProjectID        *uuid.UUID             `json:"project_id,omitempty"`
	Name             string                 `json:"name" binding:"required,max=255"`
	Provider         string                 `json:"provider" binding:"required,oneof=smtp sendgrid mailgun ses postmark resend"`
	Configuration    map[string]interface{} `json:"configuration" binding:"required"`
	FromEmail        string                 `json:"from_email" binding:"required,email,max=255"`
	FromName         string                 `json:"from_name,omitempty" binding:"omitempty,max=255"`
	ReplyToEmail     string                 `json:"reply_to_email,omitempty" binding:"omitempty,email,max=255"`
	IsDefault        bool                   `json:"is_default,omitempty"`
	FailoverPriority int                    `json:"failover_priority,omitempty" binding:"min=0,max=100"`
	MaxPerSecond     int                    `json:"max_per_second,omitempty" binding:"min=0,max=1000"`
}

// UpdateEmailServiceRequest represents a request to update an email service
type UpdateEmailServiceRequest struct {
	Name             string                 `json:"name,omitempty" binding:"omitempty,max=255"`
	Configuration    map[string]interface{} `json:"configuration,omitempty"`
	FromEmail        string                 `json:"from_email,omitempty" binding:"omitempty,email,max=255"`
	FromName         string                 `json:"from_name,omitempty" binding:"omitempty,max=255"`
	ReplyToEmail     string                 `json:"reply_to_email,omitempty" binding:"omitempty,email,max=255"`
	IsDefault        *bool                  `json:"is_default,omitempty"`
	FailoverPriority *int                   `json:"failover_priority,omitempty" binding:"omitempty,min=0,max=100"`
	MaxPerSecond     *int                   `json:"max_per_second,omitempty" binding:"omitempty,min=0,max=1000"`
	Status           string                 `json:"status,omitempty" binding:"omitempty,oneof=active inactive"`
}

// EmailServiceResponse represents an email service response (without sensitive data)
type EmailServiceResponse struct {
	ID               uuid.UUID         `json:"id"`
	Name             string            `json:"name"`
	Provider         string            `json:"provider"`
	ProviderLogo     string            `json:"provider_logo,omitempty"`  // Provider logo icon identifier
	ProviderColor    string            `json:"provider_color,omitempty"` // Provider brand color
	FromEmail        string            `json:"from_email"`
	FromName         string            `json:"from_name"`
	ReplyToEmail     string            `json:"reply_to_email,omitempty"`
	IsDefault        bool              `json:"is_default"`
	Status           string            `json:"status"`
	LastError        string            `json:"last_error,omitempty"`
	SenderProblem    string            `json:"sender_problem,omitempty"` // Why its own sender address can't be used
	CreatedAt        time.Time         `json:"created_at"`
	UpdatedAt        time.Time         `json:"updated_at"`
	FailoverPriority int               `json:"failover_priority"`
	MaxPerSecond     int               `json:"max_per_second"`
	WebhookURL       string            `json:"webhook_url,omitempty"`
	ConfigPreview    map[string]string `json:"config_preview,omitempty"` // Safe preview of config (e.g., masked SMTP server)
}

// EmailServiceFilters represents filters for listing email services
type EmailServiceFilters struct {
	ProjectID *uuid.UUID `json:"project_id,omitempty"`
	Provider  string     `json:"provider,omitempty"`
	Status    string     `json:"status,omitempty"`
	Limit     int        `json:"limit,omitempty"`
	Offset    int        `json:"offset,omitempty"`
}

// TestEmailServiceRequest represents a request to test an email service
type TestEmailServiceRequest struct {
	ToEmail string `json:"to_email" binding:"required,email"`
}

// TestEmailServiceResponse represents a response from testing an email service
type TestEmailServiceResponse struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Error   string `json:"error,omitempty"`
}
