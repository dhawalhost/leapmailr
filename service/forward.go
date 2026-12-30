package service

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/dhawalhost/leapmailr/forward"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/utils"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	maxDestinations      = 5 // per form
	attemptsBeforeNotice = 3 // about three minutes
)

func inboxLink() string { return appURL() + "/dashboard/inbox" }

// AddDestination sends a form's messages to another app from now on. The second
// result is the signing secret of a web address, which is only shown this once.
func (s *FormService) AddDestination(formID, userID uuid.UUID, req models.DestinationRequest) (*models.FormDestination, string, error) {
	address := strings.TrimSpace(req.Address)
	if err := forward.Check(req.Kind, address); err != nil {
		return nil, "", invalid("%s", err.Error())
	}
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return nil, "", err
	}
	d := &models.FormDestination{UserID: userID, FormID: formID, Kind: req.Kind, Name: strings.TrimSpace(req.Name)}
	if d.Name == "" {
		d.Name = defaultName(req.Kind, address)
	}
	if d.Address, err = enc.Encrypt(address); err != nil {
		return nil, "", err
	}
	secret := ""
	if req.Kind == models.DestinationWebhook {
		if secret, err = generateRandomKey(32); err != nil {
			return nil, "", err
		}
		if d.Secret, err = enc.Encrypt(secret); err != nil {
			return nil, "", err
		}
	}
	return d, secret, s.db.Transaction(func(tx *gorm.DB) error {
		return addDestination(tx, d)
	})
}

// addDestination locks the form, so two requests can't both take the last place.
func addDestination(tx *gorm.DB, d *models.FormDestination) error {
	var form models.Form
	err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).Take(&form, "id = ? AND user_id = ?", d.FormID, d.UserID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	var n int64
	if err := tx.Model(&models.FormDestination{}).Where("form_id = ?", d.FormID).Count(&n).Error; err != nil {
		return err
	}
	if n >= maxDestinations {
		return invalid("a form can send its messages to %d apps at most", maxDestinations)
	}
	return tx.Create(d).Error
}

func defaultName(kind, address string) string {
	switch kind {
	case models.DestinationSlack:
		return "Slack"
	case models.DestinationDiscord:
		return "Discord"
	}
	if u, err := url.Parse(address); err == nil {
		return truncate(u.Hostname(), 60)
	}
	return "Web address"
}

func (s *FormService) destination(id, formID, userID uuid.UUID) (*models.FormDestination, error) {
	var d models.FormDestination
	err := s.db.Take(&d, "id = ? AND form_id = ? AND user_id = ?", id, formID, userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	return &d, err
}

// RemoveDestination stops sending to an app and forgets its address.
func (s *FormService) RemoveDestination(id, formID, userID uuid.UUID) error {
	d, err := s.destination(id, formID, userID)
	if err != nil {
		return err
	}
	return s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Delete(&models.Forward{}, "destination_id = ?", d.ID).Error; err != nil {
			return err
		}
		return tx.Delete(d).Error
	})
}

// TestDestination sends a sample message now.
func (s *FormService) TestDestination(ctx context.Context, id, formID, userID uuid.UUID) error {
	d, err := s.destination(id, formID, userID)
	if err != nil {
		return err
	}
	form, err := s.Get(formID, userID)
	if err != nil {
		return err
	}
	target, err := forward.OpenTarget(*d)
	if err != nil {
		return invalid("its address can't be read any more. Remove it and add it again")
	}
	sample := forward.Message{ID: uuid.New(), FormID: form.ID, FormName: form.Name, Name: "LeapMailr", Email: "test@example.com", ReceivedAt: time.Now(), Link: inboxLink(),
		Fields: map[string]any{"name": "LeapMailr", "email": "test@example.com", "message": "This is a test. Messages from this form will look like this."}}
	if err := target.Send(ctx, uuid.New(), sample); err != nil {
		return invalid("%s", err.Error())
	}
	NewAlertService().Resolve(d.ID)
	return nil
}

// queueForwards runs in the transaction that saves the message, so a saved
// message always reaches the queue too.
func queueForwards(tx *gorm.DB, sub *models.FormSubmission) error {
	return tx.Exec(`INSERT INTO forwards (user_id, submission_id, destination_id, status, run_at, queued_at, created_at, updated_at)
		SELECT user_id, ?, id, 'queued', now(), now(), now(), now() FROM form_destinations WHERE form_id = ?`, sub.ID, sub.FormID).Error
}

// notForwarded says so when a full inbox has no place for a message, because
// other apps get their copy from the inbox.
func (s *FormService) notForwarded(f models.Form) {
	var all []models.FormDestination
	if s.db.Where("form_id = ?", f.ID).Find(&all).Error != nil {
		return
	}
	for _, d := range all {
		NewAlertService().Raise(forwardAlert(d, f.Name, "Your inbox is full. Delete old messages to make room. New ones are still emailed to you."))
	}
}

// ForwardRow is the state of one message at one destination.
type ForwardRow struct {
	models.Forward
	Name string `json:"name"`
}

func (s *FormService) addForwards(rows []SubmissionRow) error {
	if len(rows) == 0 || len(rows) > 200 { // the export doesn't show them
		return nil
	}
	index := make(map[uuid.UUID]*SubmissionRow, len(rows))
	ids := make([]uuid.UUID, len(rows))
	for i := range rows {
		rows[i].Forwards = []ForwardRow{}
		ids[i], index[rows[i].ID] = rows[i].ID, &rows[i]
	}
	var all []ForwardRow
	err := s.db.Table("forwards w").Select("w.*, d.name").Joins("JOIN form_destinations d ON d.id = w.destination_id").
		Where("w.submission_id IN ?", ids).Order("d.created_at").Scan(&all).Error
	for _, f := range all {
		row := index[f.SubmissionID]
		row.Forwards = append(row.Forwards, f)
	}
	return err
}

// ResendForwards tries a message again at every app that didn't get it.
func (s *FormService) ResendForwards(submissionID, userID uuid.UUID) error {
	res := s.db.Model(&models.Forward{}).Where("submission_id = ? AND user_id = ? AND status = ?", submissionID, userID, models.StatusFailed).
		Updates(map[string]any{"status": models.StatusQueued, "error": "", "attempts": 0, "run_at": time.Now(), "queued_at": time.Now()})
	if res.Error == nil && res.RowsAffected == 0 {
		return ErrNotFound
	}
	wakeForwards()
	return res.Error
}

func forwardAlert(d models.FormDestination, form, reason string) models.Alert {
	return models.Alert{UserID: d.UserID, Kind: models.AlertForward, TargetID: d.ID,
		Title: "Messages from " + form + " are not reaching " + d.Name, Message: reason}
}

// Forwarded opens or closes the alert of a destination after each attempt.
func (s *AlertService) Forwarded(a forward.Attempt) {
	if a.Err == nil {
		s.Resolve(a.Destination.ID)
		return
	}
	if !a.Last && a.Number < attemptsBeforeNotice {
		return
	}
	effect := "They are safe in your inbox, and you can send them again from there. Reason: "
	if !a.Last {
		effect = "They are safe in your inbox, and LeapMailr keeps trying for a few hours. Reason: "
	}
	var form models.Form
	if s.db.Take(&form, "id = ?", a.Destination.FormID).Error == nil {
		s.Raise(forwardAlert(a.Destination, form.Name, effect+a.Err.Error()+"."))
	}
}
