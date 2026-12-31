package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/mail"
	"net/url"
	"sort"
	"strings"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/google/uuid"
	"github.com/lib/pq"
	"gorm.io/gorm"
)

const (
	maxFormFields     = 50
	maxFormFieldBytes = 20000
	maxFormBytes      = 64 << 10
)

// FormService manages public form endpoints and their submissions.
type FormService struct{ db *gorm.DB }

// NewFormService creates a form service
func NewFormService() *FormService { return &FormService{db: database.GetDB()} }

// List returns the user's forms
func (s *FormService) List(userID uuid.UUID) ([]models.Form, error) {
	forms := []models.Form{}
	if err := s.db.Where(queryUserID, userID).Order("created_at DESC").Find(&forms).Error; err != nil {
		return nil, err
	}
	var all []models.FormDestination
	if err := s.db.Where(queryUserID, userID).Order("created_at").Find(&all).Error; err != nil {
		return nil, err
	}
	for i := range forms {
		for _, d := range all {
			if d.FormID == forms[i].ID {
				forms[i].Destinations = append(forms[i].Destinations, d)
			}
		}
	}
	return forms, nil
}

// Get returns one of the user's forms
func (s *FormService) Get(id, userID uuid.UUID) (*models.Form, error) {
	var f models.Form
	err := s.db.Where("id = ? AND user_id = ?", id, userID).Take(&f).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	return &f, err
}

func (s *FormService) apply(f *models.Form, req models.FormRequest) error {
	emails := NewEmailService()
	if req.TemplateID != nil {
		if _, err := emails.template(*req.TemplateID, f.UserID); err != nil {
			return err
		}
	}
	if req.ServiceID != nil {
		if _, err := emails.sendingService(req.ServiceID, nil, f.UserID); err != nil {
			return err
		}
	}
	if req.CaptchaConfigID != nil {
		if _, err := NewCaptchaService().GetCaptchaConfig(*req.CaptchaConfigID, f.UserID); err != nil {
			return invalid("CAPTCHA configuration not found")
		}
	}
	domains := pq.StringArray{}
	for _, d := range req.AllowedDomains {
		if d = strings.TrimSpace(d); d == "" {
			continue
		}
		host := hostOf(d)
		if host == "" {
			return invalid("%q is not a valid domain", d)
		}
		domains = append(domains, host)
	}
	f.ProjectID, f.Name, f.ToEmail = req.ProjectID, req.Name, req.ToEmail
	f.TemplateID, f.ServiceID, f.CaptchaConfigID = req.TemplateID, req.ServiceID, req.CaptchaConfigID
	f.AllowedDomains, f.CollectContacts, f.AcceptFiles = domains, req.CollectContacts, req.AcceptFiles
	f.IsActive = req.IsActive == nil || *req.IsActive
	if req.KeepDays != nil {
		f.KeepDays = req.KeepDays
	}
	return nil
}

// Create adds a form
func (s *FormService) Create(req models.FormRequest, userID uuid.UUID) (*models.Form, error) {
	key, err := generateRandomKey(12)
	if err != nil {
		return nil, err
	}
	f := &models.Form{UserID: userID, FormKey: "form_" + key}
	if err := s.apply(f, req); err != nil {
		return nil, err
	}
	return f, s.db.Create(f).Error
}

// Update replaces a form's settings
func (s *FormService) Update(id uuid.UUID, req models.FormRequest, userID uuid.UUID) (*models.Form, error) {
	f, err := s.Get(id, userID)
	if err != nil {
		return nil, err
	}
	if err := s.apply(f, req); err != nil {
		return nil, err
	}
	return f, s.db.Omit("submission_count").Save(f).Error
}

// Delete removes a form and the submissions saved for it
func (s *FormService) Delete(id, userID uuid.UUID) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		res := tx.Where("id = ? AND user_id = ?", id, userID).Delete(&models.Form{})
		if res.Error == nil && res.RowsAffected == 0 {
			return ErrNotFound
		}
		if res.Error != nil {
			return res.Error
		}
		if err := tx.Exec("DELETE FROM forwards WHERE destination_id IN (SELECT id FROM form_destinations WHERE form_id = ?)", id).Error; err != nil {
			return err
		}
		if err := tx.Where("form_id = ?", id).Delete(&models.FormDestination{}).Error; err != nil {
			return err
		}
		return tx.Where("form_id = ?", id).Delete(&models.FormSubmission{}).Error
	})
}

func hostOf(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

// originAllowed matches a site or any of its subdomains. A browser always sets
// Origin on a cross-site POST, so a missing one is refused when a list exists.
func originAllowed(allowed []string, origin string) bool {
	if len(allowed) == 0 {
		return true
	}
	if origin == "" {
		return false
	}
	host := hostOf(origin)
	for _, d := range allowed {
		if host == d || host != "" && strings.HasSuffix(host, "."+d) {
			return true
		}
	}
	return false
}

// Submit emails a form submission to the form's owner. The visitor controls
// the field values only: never the recipient, sender, template or subject line.
func (s *FormService) Submit(key, origin string, fields map[string]interface{}, uploads []Upload) error {
	var f models.Form
	if err := s.db.Where("form_key = ? AND is_active", key).Take(&f).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return ErrNotFound
		}
		return err
	}
	if !originAllowed(f.AllowedDomains, origin) {
		return invalid("this form can't be submitted from this website")
	}
	// Hidden field that only bots fill in. Answer as if it worked.
	if v, _ := fields["_gotcha"].(string); v != "" {
		return nil
	}
	if f.CaptchaConfigID != nil {
		token := ""
		for _, k := range []string{"captcha_token", "g-recaptcha-response", "h-captcha-response"} {
			if v, _ := fields[k].(string); v != "" {
				token = v
			}
		}
		if token == "" {
			return invalid("complete the CAPTCHA")
		}
		ok, err := NewCaptchaService().VerifyCaptcha(token, *f.CaptchaConfigID, f.UserID)
		if err != nil {
			return fmt.Errorf("CAPTCHA check: %w", err)
		}
		if !ok {
			return invalid("the CAPTCHA was not accepted")
		}
	}

	if len(uploads) > 0 && !f.AcceptFiles {
		return invalid("this form doesn't accept files")
	}
	uploads, err := checkFiles(uploads)
	if err != nil {
		return err
	}
	params, err := cleanFields(fields, len(uploads) > 0)
	if err != nil {
		return err
	}
	visitor := ""
	for _, k := range []string{"email", "from_email", "reply_to"} {
		if v, _ := params[k].(string); v != "" {
			if a, err := mail.ParseAddress(v); err == nil && a.Address == v && len(v) <= 255 {
				visitor = v
				break
			}
		}
	}

	text := func(keys ...string) string {
		for _, k := range keys {
			if v, _ := params[k].(string); v != "" {
				return v
			}
		}
		return ""
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	sub := models.FormSubmission{ID: uuid.New(), UserID: f.UserID, FormID: f.ID, Fields: raw, Email: visitor,
		Name: truncate(text("name", "from_name", "full_name"), 255)}
	saved, err := s.save(&sub, uploads)
	if err != nil {
		return err
	}
	if !saved && len(uploads) > 0 {
		return invalid("this form can't take files at the moment. Please send your message without them")
	}
	wakeScanner()
	if saved {
		wakeForwards()
	} else {
		s.notForwarded(f)
	}
	svc, err := s.sendCopy(f, &sub, params, saved)
	if err != nil && !saved {
		return err // the visitor should know that nobody will see this
	}
	s.db.Model(&models.Form{}).Where("id = ?", f.ID).UpdateColumn("submission_count", gorm.Expr("submission_count + 1"))

	if visitor != "" {
		if f.CollectContacts {
			_, _ = CreateContact(models.CreateContactRequest{Email: visitor, Name: truncate(text("name", "from_name"), 255),
				Phone: truncate(text("phone"), 50), Company: truncate(text("company"), 255), Source: "form", Tags: []string{f.Name}}, f.UserID)
		}
		if svc != nil {
			NewEmailService().QueueConfiguredAutoReply(f.UserID, &svc.ID, true, visitor, params)
		}
	}
	wakeQueue()
	return nil
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		r = r[:n]
	}
	return string(r)
}

var internalFields = map[string]bool{"_gotcha": true, "captcha_token": true, "g-recaptcha-response": true, "h-captcha-response": true}

func cleanFields(fields map[string]interface{}, files bool) (map[string]interface{}, error) {
	if len(fields) > maxFormFields {
		return nil, invalid("too many fields")
	}
	out := map[string]interface{}{}
	size := 0
	for k, v := range fields {
		if internalFields[k] {
			continue
		}
		if len(k) > 100 {
			return nil, invalid("a field name is too long")
		}
		switch v := v.(type) {
		case string:
			if len(v) > maxFormFieldBytes {
				return nil, invalid("%s is too long", k)
			}
			if size += len(k) + len(v); size > maxFormBytes {
				return nil, invalid("the message is too long")
			}
			out[k] = v
		case float64, bool:
			out[k] = v
		case nil:
		default:
			return nil, invalid("%s must be text, a number or true/false", k)
		}
	}
	if len(out) == 0 && !files {
		return nil, invalid("the form is empty")
	}
	return out, nil
}

// formTemplate lists every submitted field, for forms without a template.
func formTemplate(params map[string]interface{}) models.Template {
	keys := make([]string, 0, len(params))
	for k := range params {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var html, text strings.Builder
	html.WriteString(`<h2 style="font-family:sans-serif">New submission: {{.form_name}}</h2><table style="font-family:sans-serif;border-collapse:collapse">`)
	for _, k := range keys {
		// index looks the value up, so a field name is never parsed as template code.
		fmt.Fprintf(&html, `<tr><td style="padding:6px 16px 6px 0;color:#666;vertical-align:top">{{%q}}</td><td style="padding:6px 0;white-space:pre-wrap">{{index . %q}}</td></tr>`, k, k)
		fmt.Fprintf(&text, "{{%q}}: {{index . %q}}\n", k, k)
	}
	html.WriteString(`</table>`)
	return models.Template{Subject: "New submission: {{.form_name}}", HTMLContent: html.String(), TextContent: text.String()}
}
