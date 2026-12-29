package service

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Webhook error messages
const (
	errFailedFindEmailLog = "failed to find email log: %w"
)

// WebhookTrackingService handles email delivery tracking via webhooks
type WebhookTrackingService struct {
	db *gorm.DB
}

// NewWebhookTrackingService creates a new webhook tracking service
func NewWebhookTrackingService() *WebhookTrackingService {
	return &WebhookTrackingService{
		db: database.GetDB(),
	}
}

// EmailEvent represents a normalized email event from any provider
type EmailEvent struct {
	MessageID string
	Email     string
	Event     string
	Reason    string
	Permanent bool // the address itself is bad, so stop sending to it
	Timestamp time.Time
	Provider  string
}

// FindServiceByWebhookToken returns the email service that owns a webhook URL.
func FindServiceByWebhookToken(token string) (*models.EmailService, error) {
	if len(token) < 32 {
		return nil, ErrNotFound
	}
	var svc models.EmailService
	if err := database.GetDB().Where("webhook_token = ?", token).Take(&svc).Error; err != nil {
		return nil, ErrNotFound
	}
	return &svc, nil
}

// ProcessWebhookEvent updates an email sent through svc. Events for unknown
// emails are ignored.
func (s *WebhookTrackingService) ProcessWebhookEvent(svc *models.EmailService, event EmailEvent) error {
	q := s.db.Where("service_id = ?", svc.ID)
	messageID := strings.Trim(strings.TrimSpace(event.MessageID), "<>")
	switch {
	case messageID != "":
		q = q.Where("message_id = ?", messageID)
	case event.Email != "":
		q = q.Where("LOWER(to_email) = LOWER(?)", event.Email).Order("created_at DESC")
	default:
		return nil
	}
	var emailLog models.EmailLog
	if err := q.Take(&emailLog).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return fmt.Errorf(errFailedFindEmailLog, err)
	}
	if err := s.handleSuppressionEvents(event, &emailLog); err != nil {
		return err
	}
	if updates := s.buildUpdatesForEvent(event, &emailLog); len(updates) > 0 {
		if err := s.db.Model(&emailLog).Updates(updates).Error; err != nil {
			return fmt.Errorf("failed to update email log: %w", err)
		}
	}
	return nil
}

// buildUpdatesForEvent creates update map based on event type
func (s *WebhookTrackingService) buildUpdatesForEvent(event EmailEvent, emailLog *models.EmailLog) map[string]interface{} {
	now := event.Timestamp
	updates := make(map[string]interface{})

	switch event.Event {
	case "delivered":
		s.handleDeliveredEvent(updates, emailLog, now)
	case "bounced", "bounce", "failed", "dropped":
		s.handleBouncedEvent(updates, event)
	case "opened", "open":
		s.handleOpenedEvent(updates, emailLog, now)
	case "clicked", "click":
		s.handleClickedEvent(updates, emailLog, now)
	case "complained", "spamreport", "spam":
		s.handleComplaintEvent(updates)
	case "unsubscribed", "unsubscribe":
		// Handled in handleSuppressionEvents
	default:
		// Unknown event type, log but don't fail
	}

	return updates
}

// handleDeliveredEvent handles delivered event updates
func (s *WebhookTrackingService) handleDeliveredEvent(updates map[string]interface{}, emailLog *models.EmailLog, now time.Time) {
	updates["delivered_at"] = now
	if emailLog.OpenedAt == nil && emailLog.ClickedAt == nil && emailLog.Status != "bounced" {
		updates["status"] = "delivered"
	}
	if emailLog.SentAt == nil {
		updates["sent_at"] = now
	}
}

// handleBouncedEvent handles bounced/failed event updates
func (s *WebhookTrackingService) handleBouncedEvent(updates map[string]interface{}, event EmailEvent) {
	updates["status"] = "bounced"
	if event.Reason != "" {
		updates["error_message"] = event.Reason
	}
}

// handleOpenedEvent handles opened event updates
func (s *WebhookTrackingService) handleOpenedEvent(updates map[string]interface{}, emailLog *models.EmailLog, now time.Time) {
	// Only update if not already in a final state
	if emailLog.Status != "bounced" && emailLog.Status != "failed" {
		if emailLog.ClickedAt == nil {
			updates["status"] = "opened"
		}
		updates["opened_at"] = now
		if emailLog.DeliveredAt == nil {
			updates["delivered_at"] = now
		}
	}
}

// handleClickedEvent handles clicked event updates
func (s *WebhookTrackingService) handleClickedEvent(updates map[string]interface{}, emailLog *models.EmailLog, now time.Time) {
	// Only update if not already in a final state
	if emailLog.Status != "bounced" && emailLog.Status != "failed" {
		updates["status"] = "clicked"
		updates["clicked_at"] = now
		if emailLog.OpenedAt == nil {
			updates["opened_at"] = now
		}
		if emailLog.DeliveredAt == nil {
			updates["delivered_at"] = now
		}
	}
}

// handleComplaintEvent handles spam complaint event updates
func (s *WebhookTrackingService) handleComplaintEvent(updates map[string]interface{}) {
	updates["status"] = "failed"
	updates["error_message"] = "Marked as spam"
}

// handleSuppressionEvents stops future sends after a permanent bounce, a
// complaint or an unsubscribe.
func (s *WebhookTrackingService) handleSuppressionEvents(event EmailEvent, emailLog *models.EmailLog) error {
	if emailLog.UserID == nil {
		return nil
	}
	var reason models.SuppressionReason
	switch event.Event {
	case "complained", "spamreport", "spam":
		reason = models.SuppressionComplaint
	case "unsubscribed", "unsubscribe":
		reason = models.SuppressionUnsubscribe
	case "bounced", "bounce", "failed":
		if !event.Permanent {
			return nil
		}
		reason = models.SuppressionBounce
	default:
		return nil
	}
	return NewSuppressionService().AddSuppressionFromWebhook(emailLog.ToEmail, reason,
		map[string]interface{}{"provider": event.Provider, "event": event.Event, "reason": event.Reason, "email_id": emailLog.ID.String()},
		emailLog.UserID)
}

// GetEmailStats returns email statistics for a user
func (s *WebhookTrackingService) GetEmailStats(userID uuid.UUID, startDate, endDate time.Time) (map[string]int64, error) {
	stats := make(map[string]int64)

	query := s.db.Model(&models.EmailLog{}).Where("user_id = ?", userID)
	if !startDate.IsZero() {
		query = query.Where("created_at >= ?", startDate)
	}
	if !endDate.IsZero() {
		query = query.Where("created_at <= ?", endDate)
	}

	// Count by status
	var results []struct {
		Status string
		Count  int64
	}

	if err := query.Select("status, COUNT(*) as count").Group("status").Find(&results).Error; err != nil {
		return nil, fmt.Errorf("failed to get email stats: %w", err)
	}

	for _, r := range results {
		stats[r.Status] = r.Count
	}

	return stats, nil
}
