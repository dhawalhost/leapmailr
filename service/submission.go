package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/utils"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Submissions one account can keep. Past this they are still emailed.
const maxSavedSubmissions = 20000

// save stores a submission and what still has to go to other apps. It returns false when the account's inbox is full.
func (s *FormService) save(sub *models.FormSubmission, uploads []Upload) (bool, error) {
	var kept int64
	if err := s.db.Model(&models.FormSubmission{}).Where(queryUserID, sub.UserID).Count(&kept).Error; err != nil {
		return false, err
	}
	if kept >= maxSavedSubmissions {
		return false, nil
	}
	return true, s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(sub).Error; err != nil {
			return err
		}
		if err := saveFiles(tx, sub, uploads); err != nil {
			return err
		}
		return queueForwards(tx, sub)
	})
}

// sendCopy emails a submission to the form's owner. If it can't be queued, a
// saved submission says why and the owner gets an alert.
func (s *FormService) sendCopy(f models.Form, sub *models.FormSubmission, params map[string]interface{}, saved bool) (*models.EmailService, error) {
	emailID := uuid.New()
	if saved { // before queuing, so the status can be followed from the start
		if err := s.db.Model(sub).Updates(map[string]interface{}{"email_log_id": emailID, "problem": ""}).Error; err != nil {
			return nil, err
		}
	}
	svc, err := s.queueCopy(f, sub, params, emailID)
	if err == nil {
		return svc, nil
	}
	if !saved {
		return nil, err
	}
	problem := "Something went wrong on our side. Please send it again."
	if IsInvalid(err) {
		problem = err.Error()
	}
	s.db.Model(sub).Updates(map[string]interface{}{"email_log_id": nil, "problem": problem})
	NewAlertService().Raise(formAlert(f.UserID, f.ID, f.Name, problem))
	return nil, err
}

func (s *FormService) queueCopy(f models.Form, sub *models.FormSubmission, params map[string]interface{}, emailID uuid.UUID) (*models.EmailService, error) {
	emails := NewEmailService()
	if err := s.nameFiles(sub.ID, params); err != nil {
		return nil, err
	}
	t := formTemplate(params)
	if f.TemplateID != nil {
		var err error
		if t, err = emails.template(*f.TemplateID, f.UserID); err != nil {
			return nil, err
		}
	}
	params["form_name"] = f.Name
	svc, err := emails.sendingService(f.ServiceID, f.ProjectID, f.UserID)
	if err != nil {
		return nil, err
	}
	_, err = emails.enqueue(draft{id: emailID, userID: f.UserID, template: t, templateID: f.TemplateID, service: svc, params: params,
		toEmail: f.ToEmail, replyTo: sub.Email, metadata: fmt.Sprintf(`{"form_id": %q}`, f.ID)})
	return &svc, err
}

// SubmissionFilter narrows the inbox.
type SubmissionFilter struct {
	FormID *uuid.UUID
	View   string // "", "unread" or "spam"
	Search string
	Limit  int
	Offset int
}

// SubmissionRow is a submission with its form and the state of its email.
type SubmissionRow struct {
	models.FormSubmission
	FormName    string `json:"form_name"`
	SentTo      string `json:"sent_to"`
	EmailStatus string `json:"email_status"`
	EmailError  string `json:"email_error"`

	Forwards []ForwardRow            `json:"forwards" gorm:"-"`
	Files    []models.SubmissionFile `json:"files" gorm:"-"`
}

func (s *FormService) submissions(userID uuid.UUID, f SubmissionFilter) *gorm.DB {
	q := s.db.Table("form_submissions s").Joins("JOIN forms f ON f.id = s.form_id").
		Joins("LEFT JOIN email_logs e ON e.id = s.email_log_id").Where("s.user_id = ?", userID)
	if f.FormID != nil {
		q = q.Where("s.form_id = ?", *f.FormID)
	}
	switch f.View {
	case "spam":
		q = q.Where("s.spam_at IS NOT NULL")
	case "unread":
		q = q.Where("s.spam_at IS NULL AND s.read_at IS NULL")
	default:
		q = q.Where("s.spam_at IS NULL")
	}
	if f.Search != "" {
		// Search the answers, not the names of the fields or JSON escapes.
		like := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(f.Search) + "%"
		q = q.Where(`EXISTS (SELECT 1 FROM jsonb_each_text(s.fields) v WHERE v.value ILIKE ?)
			OR EXISTS (SELECT 1 FROM submission_replies r WHERE r.submission_id = s.id AND r.body ILIKE ?)`, like, like)
	}
	return q
}

const submissionColumns = "s.*, f.name AS form_name, COALESCE(NULLIF(e.to_email, ''), f.to_email) AS sent_to, e.status AS email_status, e.error_message AS email_error"

// Submissions lists saved submissions, newest first.
func (s *FormService) Submissions(userID uuid.UUID, f SubmissionFilter) ([]SubmissionRow, int64, error) {
	var total int64
	if err := s.submissions(userID, f).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	rows := []SubmissionRow{}
	err := s.submissions(userID, f).Select(submissionColumns).Order("GREATEST(s.created_at, s.answered_at) DESC, s.id").Limit(f.Limit).Offset(f.Offset).Scan(&rows).Error
	if err != nil {
		return nil, 0, err
	}
	if err := s.addFiles(rows); err != nil {
		return nil, 0, err
	}
	return rows, total, s.addForwards(rows)
}

// ChangeSubmissions applies one action to submissions the user owns.
func (s *FormService) ChangeSubmissions(userID uuid.UUID, ids []uuid.UUID, action string) error {
	q := s.db.Model(&models.FormSubmission{}).Where("user_id = ? AND id IN ?", userID, ids)
	switch action {
	case "read":
		return q.Where("read_at IS NULL").Update("read_at", time.Now()).Error
	case "unread":
		return q.Update("read_at", nil).Error
	case "spam":
		return q.Where("spam_at IS NULL").Update("spam_at", time.Now()).Error
	case "not_spam":
		return q.Update("spam_at", nil).Error
	case "delete":
		return q.Delete(&models.FormSubmission{}).Error
	}
	return invalid("unknown action %q", action)
}

// ResendSubmission emails a saved submission to the form's current address.
func (s *FormService) ResendSubmission(id, userID uuid.UUID) error {
	var sub models.FormSubmission
	err := s.db.Where("id = ? AND user_id = ?", id, userID).Take(&sub).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if sub.EmailLogID != nil {
		var waiting int64
		if err := s.db.Model(&models.EmailJob{}).Where("email_log_id = ?", *sub.EmailLogID).Count(&waiting).Error; err != nil {
			return err
		}
		if waiting > 0 {
			return invalid("this message is still being sent")
		}
	}
	f, err := s.Get(sub.FormID, userID)
	if err != nil {
		return err
	}
	params := map[string]interface{}{}
	if err := json.Unmarshal(sub.Fields, &params); err != nil {
		return err
	}
	if _, err := s.sendCopy(*f, &sub, params, true); err != nil {
		return err
	}
	wakeQueue()
	return nil
}

// ExportSubmissions returns a table with one column per form field.
func (s *FormService) ExportSubmissions(userID uuid.UUID, f SubmissionFilter) ([][]string, error) {
	f.Limit, f.Offset = maxSavedSubmissions, 0
	rows, _, err := s.Submissions(userID, f)
	if err != nil {
		return nil, err
	}
	answers := make([]map[string]interface{}, len(rows))
	seen := map[string]bool{}
	var names []string
	for i, r := range rows {
		if err := json.Unmarshal(r.Fields, &answers[i]); err != nil {
			return nil, err
		}
		for k := range answers[i] {
			if !seen[k] {
				seen[k] = true
				names = append(names, k)
			}
		}
	}
	sort.Strings(names)
	out := [][]string{append([]string{"Received (UTC)", "Form"}, names...)}
	for i, r := range rows {
		line := []string{r.CreatedAt.UTC().Format("2006-01-02 15:04:05"), r.FormName}
		for _, k := range names {
			cell := ""
			if v := answers[i][k]; v != nil {
				cell = fmt.Sprint(v)
			}
			line = append(line, cell)
		}
		out = append(out, line)
	}
	for _, line := range out {
		for i := range line {
			line[i] = utils.SafeCell(line[i])
		}
	}
	return out, nil
}
