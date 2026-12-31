package service

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/delivery"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/provider"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

const (
	failuresBeforeAlert = 3
	alertEmailGap       = 6 * time.Hour // for a provider that keeps failing and recovering
)

// AlertService tells customers when a provider or form stops delivering. It
// observes the delivery queue.
type AlertService struct{ db *gorm.DB }

// NewAlertService creates an alert service
func NewAlertService() *AlertService { return &AlertService{db: database.GetDB()} }

func formAlert(userID, formID uuid.UUID, name, reason string) models.Alert {
	return models.Alert{UserID: userID, Kind: models.AlertForm, TargetID: formID,
		Title:   fmt.Sprintf("A message from %s could not be emailed to you", name),
		Message: "It is saved in your inbox. Reason: " + reason}
}

// Raise opens an alert, or refreshes the one that is already open.
func (s *AlertService) Raise(a models.Alert) {
	now := time.Now()
	var saved struct {
		models.Alert
		IsNew bool
	}
	err := s.db.Raw(`INSERT INTO alerts (user_id, kind, target_id, title, message, created_at, last_seen_at) VALUES (?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (target_id) WHERE resolved_at IS NULL DO UPDATE SET title = excluded.title, message = excluded.message, last_seen_at = excluded.last_seen_at
		RETURNING *, xmax = 0 AS is_new`, a.UserID, a.Kind, a.TargetID, a.Title, truncate(a.Message, 1000), now, now).Scan(&saved).Error
	if err != nil {
		zap.L().Error("alert was not saved", zap.Stringer("target", a.TargetID), zap.Error(err))
		return
	}
	if saved.IsNew {
		go s.announce(saved.Alert)
	}
}

// Resolve closes the open alert for a provider or form, if there is one.
func (s *AlertService) Resolve(target uuid.UUID) {
	var a models.Alert
	err := s.db.Raw("UPDATE alerts SET resolved_at = ? WHERE target_id = ? AND resolved_at IS NULL RETURNING *", time.Now(), target).Scan(&a).Error
	if err != nil {
		zap.L().Error("alert was not closed", zap.Stringer("target", target), zap.Error(err))
		return
	}
	if a.EmailedAt != nil && a.Kind == models.AlertProvider {
		go func() {
			var svc models.EmailService
			if s.db.First(&svc, "id = ?", target).Error == nil {
				s.email(a, notice{subject: svc.Name + " is delivering again", body: "Emails are going through " + svc.Name + " again. You don't need to do anything.",
					link: appURL() + "/dashboard/services", button: "See your providers"})
			}
		}()
	}
}

func (s *AlertService) announce(a models.Alert) {
	var recent int64
	if err := s.db.Model(&models.Alert{}).Where("target_id = ? AND emailed_at > ?", a.TargetID, time.Now().Add(-alertEmailGap)).Count(&recent).Error; err != nil || recent > 0 {
		return
	}
	n := notice{subject: a.Title, body: a.Message, link: appURL() + "/dashboard/services", button: "Check your providers"}
	switch a.Kind {
	case models.AlertForm:
		n.link, n.button = appURL()+"/dashboard/inbox", "Open your inbox"
	case models.AlertForward:
		n.link, n.button = appURL()+"/dashboard/forms", "See your forms"
	case models.AlertSender:
		n.link, n.button = appURL()+"/dashboard/settings/domains", "See your domains"
	case models.AlertAccount:
		n.link, n.button = appURL()+"/dashboard", "Open LeapMailr"
	}
	if s.email(a, n) {
		s.db.Model(&models.Alert{}).Where("id = ?", a.ID).Update("emailed_at", time.Now())
	}
}

// email reaches the account holder through the server's own mailbox, or else
// through one of their providers that still works.
func (s *AlertService) email(a models.Alert, n notice) bool {
	var user models.User
	if err := s.db.First(&user, "id = ? AND is_active AND NOT alerts_off", a.UserID).Error; err != nil {
		return false
	}
	n.footer = "You can turn these emails off in LeapMailr, under Settings."
	if mailbox, from, err := systemMail(); err == nil && user.EmailVerified {
		if err = sendNotice(mailbox, from, user, n); err == nil {
			return true
		}
		zap.L().Warn("alert was not sent from the server's mailbox", zap.Stringer("alert", a.ID), zap.Error(err))
	}
	var others []models.EmailService
	err := s.db.Where(`user_id = ? AND status = 'active'
		AND id NOT IN (SELECT target_id FROM alerts WHERE user_id = ? AND resolved_at IS NULL)`, a.UserID, a.UserID).
		Order("is_default DESC, created_at").Limit(3).Find(&others).Error
	if err != nil {
		return false
	}
	for _, svc := range others {
		if why, err := NewSenderService().Refused(svc.FromEmail, svc, a.UserID); err != nil || why != "" {
			continue
		}
		sender, err := provider.Open(svc.Provider, svc.Configuration)
		if err == nil {
			err = sendNotice(sender, svc.FromEmail, user, n)
		}
		if o := provider.OutcomeOf(err); o == provider.Sent || o == provider.Unconfirmed {
			return true
		}
	}
	return false
}

// Open lists alerts that still matter. A provider or form that was deleted or
// turned off needs no attention.
func (s *AlertService) Open(userID uuid.UUID) ([]models.Alert, error) {
	alerts := []models.Alert{}
	err := s.db.Where(`user_id = ? AND resolved_at IS NULL AND (
		(kind = 'provider' AND EXISTS (SELECT 1 FROM email_services p WHERE p.id = target_id AND p.status <> 'inactive')) OR
		(kind = 'form' AND EXISTS (SELECT 1 FROM forms f WHERE f.id = target_id)) OR
		(kind = 'forward' AND EXISTS (SELECT 1 FROM form_destinations d WHERE d.id = target_id)) OR
		(kind = 'sender' AND EXISTS (SELECT 1 FROM sender_domains d WHERE d.id = target_id)) OR
		(kind = 'account' AND EXISTS (SELECT 1 FROM users u WHERE u.id = target_id AND u.paused_at IS NOT NULL)))`, userID).Order("created_at DESC").Limit(20).Find(&alerts).Error
	return alerts, err
}

// Dismiss closes an alert without waiting for the next delivery.
func (s *AlertService) Dismiss(id, userID uuid.UUID) error {
	res := s.db.Model(&models.Alert{}).Where("id = ? AND user_id = ? AND resolved_at IS NULL", id, userID).Update("resolved_at", time.Now())
	if res.Error == nil && res.RowsAffected == 0 {
		return ErrNotFound
	}
	return res.Error
}

// Attempted opens or closes the provider's alert after each attempt. A refused
// login won't fix itself. Anything else has to happen a few times in a row first.
func (s *AlertService) Attempted(a delivery.Attempt) {
	svc, err := a.Provider, a.Err
	if err == nil {
		s.Resolve(svc.ID)
		return
	}
	if provider.OutcomeOf(err) != provider.Unavailable {
		return
	}
	if !provider.RefusedLogin(err) {
		var last []string
		if s.db.Model(&models.EmailAttempt{}).Where("service_id = ? AND outcome <> ?", svc.ID, models.OutcomeSkipped).Order("created_at DESC").Limit(failuresBeforeAlert).Pluck("outcome", &last).Error != nil || len(last) < failuresBeforeAlert {
			return
		}
		for _, o := range last {
			if o != string(provider.Unavailable) {
				return
			}
		}
	}
	effect := "It has no backup, so emails are waiting and will fail if this isn't fixed."
	if a.HasBackup {
		effect = "Your backup is tried instead."
	}
	if provider.RefusedLogin(err) {
		effect = "It refused its username or password. " + effect
	}
	s.Raise(models.Alert{UserID: a.UserID, Kind: models.AlertProvider, TargetID: svc.ID,
		Title: svc.Name + " is not delivering", Message: effect + " Reason: " + err.Error()})
}

// Finished does the same for the owner's copy of a form submission.
func (s *AlertService) Finished(email models.EmailLog, r delivery.Result) {
	var meta struct {
		FormID uuid.UUID `json:"form_id"`
	}
	if json.Unmarshal([]byte(email.Metadata), &meta) != nil || meta.FormID == uuid.Nil || email.UserID == nil {
		return
	}
	var f models.Form
	if s.db.Take(&f, "id = ? AND user_id = ?", meta.FormID, *email.UserID).Error != nil {
		return
	}
	switch r.Status {
	case models.StatusSent:
		s.Resolve(f.ID)
	case models.StatusFailed:
		s.Raise(formAlert(f.UserID, f.ID, f.Name, r.Reason))
	}
}
