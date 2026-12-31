package service

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dhawalhost/leapmailr/config"
	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/delivery"
	"github.com/dhawalhost/leapmailr/message"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/utils"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const ownedByUser = "(user_id = ? OR organization_id IN (SELECT organization_id FROM user_organizations WHERE user_id = ?))"

// EmailService accepts emails and places them on the queue.
type EmailService struct{ db *gorm.DB }

// NewEmailService creates a new email service
func NewEmailService() *EmailService { return &EmailService{db: database.GetDB()} }

func (s *EmailService) template(id, userID uuid.UUID) (models.Template, error) {
	var t models.Template
	err := s.db.Where("id = ? AND "+ownedByUser, id, userID, userID).First(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return t, invalid("template not found")
	}
	return t, err
}

// sendingService returns the requested service, or the best default. Services
// in the same project as the template come first.
func (s *EmailService) sendingService(id *uuid.UUID, projectID *uuid.UUID, userID uuid.UUID) (models.EmailService, error) {
	var svc models.EmailService
	q := s.db.Where(ownedByUser+" AND status <> 'inactive'", userID, userID)
	if id != nil && *id != uuid.Nil {
		q = q.Where("id = ?", *id)
	} else {
		q = q.Clauses(clause.OrderBy{Expression: clause.Expr{
			SQL: "(project_id IS NOT DISTINCT FROM ?) DESC, is_default DESC, created_at", Vars: []interface{}{projectID}}})
	}
	err := q.Take(&svc).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		if id != nil && *id != uuid.Nil {
			return svc, invalid("email service not found or turned off")
		}
		return svc, invalid("add an email service before sending")
	}
	return svc, err
}

// draft is an email that is ready to be queued.
type draft struct {
	id                  uuid.UUID // optional
	userID              uuid.UUID
	template            models.Template
	templateID          *uuid.UUID
	asIs                bool // the content has no variables to fill in
	service             models.EmailService
	subject             string
	params              map[string]interface{}
	toEmail, toName     string
	fromEmail, fromName string
	replyTo             string
	attachments         []models.EmailAttachment
	references          []string
	tracking            bool
	unsubscribe         bool
	runAt               *time.Time
	delay               time.Duration
	batchID             *uuid.UUID
	idempotencyKey      string
	priority            int
	metadata            string
}

// enqueue renders the email and stores it with its job in one transaction.
func (s *EmailService) enqueue(d draft) (*models.EmailLog, error) {
	id := d.id
	if id == uuid.Nil {
		id = uuid.New()
	}
	base := utils.GetBaseURL()

	params := make(map[string]interface{}, len(d.params)+1)
	for k, v := range d.params {
		params[k] = v
	}
	var unsubscribeURL string
	if d.unsubscribe {
		unsubscribeURL = base + "/api/v1/unsubscribe/" + unsubscribeToken(id)
	}
	params["unsubscribe_url"] = unsubscribeURL

	c := content(d.template)
	c.Subject = firstNonEmpty(d.subject, c.Subject)
	r := message.Clean(c)
	if !d.asIs {
		var err error
		if r, err = message.Render(c, params); err != nil {
			return nil, invalid("template error in %v", err)
		}
	}

	now := time.Now()
	runAt, status := now.Add(d.delay), models.StatusQueued
	if d.runAt != nil && d.runAt.After(now) {
		runAt = *d.runAt
	}
	if runAt.After(now) {
		status = models.StatusScheduled
	}
	fromEmail := firstNonEmpty(d.fromEmail, d.template.FromEmail, d.service.FromEmail)
	if why, err := NewSenderService().Refused(fromEmail, d.service, d.userID); err != nil {
		return nil, err
	} else if why != "" {
		return nil, invalid("%s", why)
	}
	if err := NewLimitService().Check(d.userID, 1); err != nil {
		return nil, err
	}
	email := &models.EmailLog{
		ID: id, UserID: &d.userID, TemplateID: d.templateID, ServiceID: &d.service.ID,
		FromEmail: fromEmail,
		FromName:  firstNonEmpty(d.fromName, d.template.FromName, d.service.FromName),
		ToEmail:   d.toEmail, ToName: d.toName, Subject: r.Subject,
		Status: status, MessageID: message.NewID(fromEmail),
		Metadata: firstNonEmpty(d.metadata, "{}"), BatchID: d.batchID, IdempotencyKey: d.idempotencyKey,
	}
	if status == models.StatusScheduled {
		email.ScheduledAt = &runAt
	}

	err := s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(email).Error; err != nil {
			return err
		}
		html := r.HTML
		if d.tracking && html != "" {
			tracked, err := (&EmailTrackingService{db: tx}).AddTracking(id, html, base)
			if err != nil {
				return err
			}
			html = tracked
		}
		payload, err := delivery.Payload{HTML: html, Text: r.Text,
			ReplyTo:        firstNonEmpty(d.replyTo, d.template.ReplyToEmail),
			UnsubscribeURL: unsubscribeURL, Attachments: d.attachments, References: d.references,
			FixedFrom: d.fromEmail != "" || d.template.FromEmail != ""}.Seal()
		if err != nil {
			return err
		}
		return tx.Create(&models.EmailJob{EmailLogID: id, UserID: d.userID, ServiceID: d.service.ID,
			Payload: payload, Priority: d.priority, RunAt: runAt}).Error
	})
	if err != nil {
		return nil, fmt.Errorf("could not queue the email: %w", err)
	}
	return email, nil
}

func (s *EmailService) byIdempotencyKey(key string, userID uuid.UUID) *models.EmailLog {
	if key == "" {
		return nil
	}
	var e models.EmailLog
	if s.db.Where("user_id = ? AND idempotency_key = ?", userID, key).Take(&e).Error != nil {
		return nil
	}
	return &e
}

// contentOf returns the template to send, or the caller's own content in the
// shape of one. The ID is nil for own content, which is sent as it is.
func (s *EmailService) contentOf(req models.EmailRequest, userID uuid.UUID) (t models.Template, id *uuid.UUID, err error) {
	own := req.HTML != "" || req.Text != ""
	switch {
	case req.TemplateID == uuid.Nil && !own:
		return t, nil, invalid("template_id is required, or subject with html or text")
	case req.TemplateID != uuid.Nil && own:
		return t, nil, invalid("send template_id or your own html and text, not both")
	case own && strings.TrimSpace(req.Subject) == "":
		return t, nil, invalid("subject is required")
	case own:
		return models.Template{HTMLContent: req.HTML, TextContent: req.Text}, nil, nil
	}
	t, err = s.template(req.TemplateID, userID)
	return t, &t.ID, err
}

// SendEmail queues one email. Repeating a call with the same idempotency key
// returns the first email instead of sending another.
func (s *EmailService) SendEmail(req models.EmailRequest, userID uuid.UUID) (*models.EmailLog, error) {
	if e := s.byIdempotencyKey(req.IdempotencyKey, userID); e != nil {
		return e, nil
	}
	suppressed, why, err := NewSuppressionService().IsEmailSuppressed(req.ToEmail, userID)
	if err != nil {
		return nil, err
	}
	if suppressed {
		return nil, invalid("%s is on the suppression list (%s)", req.ToEmail, why.Reason)
	}
	t, templateID, err := s.contentOf(req, userID)
	if err != nil {
		return nil, err
	}
	svc, err := s.sendingService(req.ServiceID, t.ProjectID, userID)
	if err != nil {
		return nil, err
	}
	email, err := s.enqueue(draft{userID: userID, template: t, templateID: templateID, asIs: templateID == nil, service: svc, subject: req.Subject,
		params: req.TemplateParams, toEmail: req.ToEmail, toName: req.ToName, fromEmail: req.FromEmail, fromName: req.FromName,
		replyTo: req.ReplyTo, attachments: req.Attachments, tracking: req.EnableTracking, unsubscribe: req.IncludeUnsubscribe,
		runAt: req.ScheduleAt, idempotencyKey: req.IdempotencyKey})
	if err != nil {
		// Two calls with the same key can race; the unique index picks one.
		if e := s.byIdempotencyKey(req.IdempotencyKey, userID); e != nil {
			return e, nil
		}
		return nil, err
	}
	s.queueTemplateAutoReply(t, svc, req, userID)
	s.QueueConfiguredAutoReply(userID, &svc.ID, false, req.ToEmail, req.TemplateParams)
	wakeQueue()
	return email, nil
}

// queueTemplateAutoReply sends the template's follow-up email, if it has one.
func (s *EmailService) queueTemplateAutoReply(t models.Template, svc models.EmailService, req models.EmailRequest, userID uuid.UUID) {
	if !t.AutoReplyEnabled && !req.AutoReplyEnabled {
		return
	}
	id := t.AutoReplyTemplateID
	if req.AutoReplyTemplateID != nil {
		id = req.AutoReplyTemplateID
	}
	if id == nil {
		return
	}
	reply, err := s.template(*id, userID) // must belong to the same account
	if err != nil {
		zap.S().Errorf("auto-reply template %s is not available: %v", *id, err)
		return
	}
	params := map[string]interface{}{"name": req.ToName, "email": req.ToEmail, "year": time.Now().Year(),
		"reference_id": uuid.NewString()[:8], "received_date": time.Now().Format("January 2, 2006 at 3:04 PM")}
	for k, v := range req.TemplateParams {
		params[k] = v
	}
	if _, err := s.enqueue(draft{userID: userID, template: reply, templateID: &reply.ID, service: svc, params: params,
		toEmail: req.ToEmail, toName: req.ToName, metadata: `{"auto_reply": true}`}); err != nil {
		zap.S().Errorf("could not queue auto-reply: %v", err)
	}
}

// QueueConfiguredAutoReply sends the account's active auto-reply, if any.
func (s *EmailService) QueueConfiguredAutoReply(userID uuid.UUID, serviceID *uuid.UUID, isForm bool, to string, vars map[string]interface{}) {
	id := uuid.Nil
	if serviceID != nil {
		id = *serviceID
	}
	cfg, err := GetActiveAutoReplyForService(userID, id, isForm)
	if err != nil || to == "" {
		return
	}
	if err := SendAutoReply(cfg, to, vars); err != nil {
		zap.S().Errorf("could not queue auto-reply %s: %v", cfg.ID, err)
	}
}

// SkippedRecipient explains why a bulk recipient was left out.
type SkippedRecipient struct {
	Email  string `json:"email"`
	Reason string `json:"reason"`
}

// BulkResult describes an accepted bulk send.
type BulkResult struct {
	BatchID uuid.UUID          `json:"batch_id"`
	Emails  []models.EmailLog  `json:"-"`
	Skipped []SkippedRecipient `json:"skipped"`
}

// SendBulkEmail queues one email per recipient under a shared batch ID.
func (s *EmailService) SendBulkEmail(req models.BulkEmailRequest, userID uuid.UUID) (*BulkResult, error) {
	t, err := s.template(req.TemplateID, userID)
	if err != nil {
		return nil, err
	}
	svc, err := s.sendingService(req.ServiceID, t.ProjectID, userID)
	if err != nil {
		return nil, err
	}
	// The same for everyone, so say it once instead of skipping each recipient.
	if why, err := NewSenderService().Refused(firstNonEmpty(req.FromEmail, t.FromEmail, svc.FromEmail), svc, userID); err != nil {
		return nil, err
	} else if why != "" {
		return nil, invalid("%s", why)
	}
	if err := NewLimitService().Check(userID, len(req.Recipients)); err != nil {
		return nil, err
	}
	res := &BulkResult{BatchID: uuid.New(), Skipped: []SkippedRecipient{}}
	seen := make(map[string]bool, len(req.Recipients))
	for _, to := range req.Recipients {
		key := strings.ToLower(strings.TrimSpace(to.Email))
		if seen[key] {
			res.Skipped = append(res.Skipped, SkippedRecipient{to.Email, "duplicate"})
			continue
		}
		seen[key] = true
		suppressed, why, err := NewSuppressionService().IsEmailSuppressed(to.Email, userID)
		if err != nil {
			return nil, err
		}
		if suppressed {
			res.Skipped = append(res.Skipped, SkippedRecipient{to.Email, "suppressed: " + string(why.Reason)})
			continue
		}
		email, err := s.enqueue(draft{userID: userID, template: t, templateID: &t.ID, service: svc, subject: req.Subject,
			params: mergeTemplateParams(req.DefaultParams, to.TemplateParams), toEmail: to.Email, toName: to.Name,
			fromEmail: req.FromEmail, fromName: req.FromName, tracking: req.EnableTracking,
			unsubscribe: req.IncludeUnsubscribe == nil || *req.IncludeUnsubscribe,
			runAt:       req.ScheduleAt, batchID: &res.BatchID, priority: delivery.PriorityBulk})
		if err != nil {
			if IsInvalid(err) {
				res.Skipped = append(res.Skipped, SkippedRecipient{to.Email, err.Error()})
				continue
			}
			res.Skipped = append(res.Skipped, SkippedRecipient{to.Email, "internal error"})
			zap.S().Warnf("bulk recipient skipped: %v", err)
			continue
		}
		res.Emails = append(res.Emails, *email)
	}
	wakeQueue()
	return res, nil
}

func mergeTemplateParams(defaults, own map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(defaults)+len(own))
	for k, v := range defaults {
		out[k] = v
	}
	for k, v := range own {
		out[k] = v
	}
	return out
}

// CancelEmail stops an email that no worker has picked up yet.
func (s *EmailService) CancelEmail(emailID, userID uuid.UUID) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		res := tx.Where("email_log_id = ? AND user_id = ? AND (locked_until IS NULL OR locked_until < ?) AND NOT transmitting",
			emailID, userID, time.Now()).Delete(&models.EmailJob{})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return invalid("this email can no longer be canceled")
		}
		return tx.Model(&models.EmailLog{}).Where("id = ?", emailID).Update("status", models.StatusCanceled).Error
	})
}

// GetEmailHistory returns a page of emails, newest first, and the total count.
func (s *EmailService) GetEmailHistory(userID uuid.UUID, f models.EmailHistoryFilters) ([]models.EmailLog, int64, error) {
	q := s.db.Model(&models.EmailLog{}).Where(ownedByUser, userID, userID)
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if f.Search != "" {
		q = q.Where("to_email ILIKE ? OR subject ILIKE ?", "%"+f.Search+"%", "%"+f.Search+"%")
	}
	if f.BatchID != nil {
		q = q.Where("batch_id = ?", *f.BatchID)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	emails := []models.EmailLog{}
	err := q.Preload("Attempts", func(db *gorm.DB) *gorm.DB { return db.Order("created_at") }).Order("created_at DESC, id").Limit(f.Limit).Offset(f.Offset).Find(&emails).Error
	return emails, total, err
}

// GetEmailStatus returns one email with its delivery attempts.
func (s *EmailService) GetEmailStatus(emailID, userID uuid.UUID) (*models.EmailLog, error) {
	var e models.EmailLog
	err := s.db.Where("id = ? AND "+ownedByUser, emailID, userID, userID).
		Preload("Attempts", func(db *gorm.DB) *gorm.DB { return db.Order("created_at") }).First(&e).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	return &e, err
}

// Unsubscribe links are signed, so no lookup table is needed and they can't be
// guessed for someone else's email.
func unsubscribeSignature(id uuid.UUID) []byte {
	m := hmac.New(sha256.New, []byte("unsubscribe:"+config.GetConfig().JWTSecret))
	m.Write(id[:])
	return m.Sum(nil)[:16]
}

func unsubscribeToken(id uuid.UUID) string {
	return base64.RawURLEncoding.EncodeToString(append(append([]byte{}, id[:]...), unsubscribeSignature(id)...))
}

// Unsubscribe validates a token and, when confirm is true, suppresses the address.
func (s *EmailService) Unsubscribe(token string, confirm bool) (string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) != 32 {
		return "", ErrNotFound
	}
	id, _ := uuid.FromBytes(raw[:16])
	if !hmac.Equal(raw[16:], unsubscribeSignature(id)) {
		return "", ErrNotFound
	}
	var e models.EmailLog
	if err := s.db.First(&e, "id = ?", id).Error; err != nil || e.UserID == nil {
		return "", ErrNotFound
	}
	if confirm {
		if err := NewSuppressionService().AddSuppressionFromWebhook(e.ToEmail, models.SuppressionUnsubscribe,
			map[string]interface{}{"email_id": e.ID.String()}, e.UserID); err != nil {
			return "", err
		}
		s.db.Model(&models.Contact{}).Where("user_id = ? AND LOWER(email) = LOWER(?)", *e.UserID, e.ToEmail).Update("is_subscribed", false)
	}
	return e.ToEmail, nil
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}
