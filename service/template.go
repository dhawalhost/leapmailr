package service

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/message"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// templateOrder lists every accepted sort. Order() inserts its argument into
// the SQL as is, so caller input must never reach it directly.
var templateOrder = map[string]string{
	"name": "name ASC", "name asc": "name ASC", "name desc": "name DESC",
	"created_at": "created_at DESC", "created_at asc": "created_at ASC", "created_at desc": "created_at DESC",
	"updated_at": "updated_at DESC", "updated_at asc": "updated_at ASC", "updated_at desc": "updated_at DESC",
}

// TemplateService handles template operations
type TemplateService struct {
	db *gorm.DB
}

// NewTemplateService creates a new template service
func NewTemplateService() *TemplateService {
	return &TemplateService{
		db: database.GetDB(),
	}
}

// CreateTemplate creates a new email template
func (s *TemplateService) CreateTemplate(req models.CreateTemplateRequest, userID uuid.UUID) (*models.Template, error) {
	// Handle empty variables - set to empty JSON array instead of empty string
	variables := req.Variables
	if variables == "" {
		variables = "[]"
	}

	for name, v := range map[string]*json.RawMessage{"design": &req.Design, "sample_data": &req.SampleData} {
		if err := checkObject(name, v); err != nil {
			return nil, err
		}
	}

	template := models.Template{
		Design:              req.Design,
		SampleData:          req.SampleData,
		UserID:              &userID,
		ProjectID:           req.ProjectID,
		Name:                req.Name,
		Description:         req.Description,
		Subject:             req.Subject,
		HTMLContent:         req.HTMLContent,
		TextContent:         req.TextContent,
		Variables:           variables,
		FromEmail:           req.FromEmail,
		FromName:            req.FromName,
		ReplyToEmail:        req.ReplyToEmail,
		AutoReplyEnabled:    req.AutoReplyEnabled,
		AutoReplyTemplateID: req.AutoReplyTemplateID,
		Version:             1,
		IsActive:            true,
	}

	if err := s.db.Create(&template).Error; err != nil {
		return nil, fmt.Errorf("failed to create template: %w", err)
	}

	return &template, nil
}

// GetTemplate retrieves a template by ID
func (s *TemplateService) GetTemplate(templateID, userID uuid.UUID) (*models.Template, error) {
	var template models.Template
	err := s.db.Where("id = ? AND ("+ownedByUser+" OR (is_default AND is_public))", templateID, userID, userID).First(&template).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	return &template, err
}

// UpdateTemplate updates an existing template
func (s *TemplateService) UpdateTemplate(templateID uuid.UUID, req models.UpdateTemplateRequest, userID uuid.UUID) (*models.Template, error) {
	// Find template
	template, err := s.findTemplateForUpdate(templateID, userID)
	if err != nil {
		return nil, err
	}

	for name, v := range map[string]*json.RawMessage{"design": &req.Design, "sample_data": &req.SampleData} {
		if string(*v) == "null" {
			continue // clears it
		}
		if err := checkObject(name, v); err != nil {
			return nil, err
		}
	}

	previous := models.TemplateRevision{TemplateID: template.ID, Version: template.Version, Name: template.Name,
		Subject: template.Subject, HTMLContent: template.HTMLContent, TextContent: template.TextContent, Design: template.Design, CreatedAt: template.UpdatedAt}

	// Apply updates
	contentChanged := s.applyTemplateUpdates(template, req)

	// Increment version on content changes
	if contentChanged {
		template.Version++
	}

	template.UpdatedAt = time.Now()

	err = s.db.Transaction(func(tx *gorm.DB) error {
		if contentChanged {
			if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&previous).Error; err != nil {
				return err
			}
		}
		return tx.Save(template).Error
	})
	if err != nil {
		return nil, fmt.Errorf("failed to update template: %w", err)
	}

	return template, nil
}

// findTemplateForUpdate finds a template for updating
func (s *TemplateService) findTemplateForUpdate(templateID, userID uuid.UUID) (*models.Template, error) {
	var template models.Template
	if err := s.db.Where("id = ? AND (user_id = ? OR organization_id IN (SELECT organization_id FROM user_organizations WHERE user_id = ?))",
		templateID, userID, userID).First(&template).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &template, nil
}

// applyTemplateUpdates applies update request to template and returns whether content changed
func (s *TemplateService) applyTemplateUpdates(template *models.Template, req models.UpdateTemplateRequest) bool {
	contentChanged := false

	if req.Name != "" {
		template.Name = req.Name
	}
	if req.Description != "" {
		template.Description = req.Description
	}
	if req.Subject != "" {
		contentChanged = contentChanged || template.Subject != req.Subject
		template.Subject = req.Subject
	}
	if req.HTMLContent != nil {
		contentChanged = contentChanged || template.HTMLContent != *req.HTMLContent
		template.HTMLContent = *req.HTMLContent
		if req.Design == nil {
			template.Design = nil // it no longer describes the HTML
		}
	}
	if req.TextContent != nil {
		contentChanged = contentChanged || template.TextContent != *req.TextContent
		template.TextContent = *req.TextContent
	}
	if req.Design != nil {
		template.Design = orNothing(req.Design)
	}
	if req.SampleData != nil {
		template.SampleData = orNothing(req.SampleData)
	}
	if req.Variables != "" {
		template.Variables = req.Variables
	}
	if req.FromEmail != "" {
		template.FromEmail = req.FromEmail
	}
	if req.FromName != "" {
		template.FromName = req.FromName
	}
	if req.ReplyToEmail != "" {
		template.ReplyToEmail = req.ReplyToEmail
	}
	if req.AutoReplyEnabled != nil {
		template.AutoReplyEnabled = *req.AutoReplyEnabled
	}
	if req.AutoReplyTemplateID != nil {
		template.AutoReplyTemplateID = req.AutoReplyTemplateID
	}
	if req.IsActive != nil {
		template.IsActive = *req.IsActive
	}

	return contentChanged
}

// DeleteTemplate deletes a template. Emails that were sent with it stay in the
// history.
func (s *TemplateService) DeleteTemplate(templateID, userID uuid.UUID) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		var t models.Template
		err := tx.Select("id").Where("id = ? AND "+ownedByUser, templateID, userID, userID).Take(&t).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return missing("template")
		}
		if err != nil {
			return err
		}
		if err := tx.Model(&models.EmailLog{}).Where("template_id = ?", templateID).UpdateColumn("template_id", nil).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.Template{}).Where("auto_reply_template_id = ?", templateID).
			Updates(map[string]any{"auto_reply_template_id": nil, "auto_reply_enabled": false}).Error; err != nil {
			return err
		}
		return tx.Delete(&t).Error
	})
}

// ListTemplates retrieves all templates for a user
func (s *TemplateService) ListTemplates(userID uuid.UUID, filters models.TemplateFilters) ([]models.Template, error) {
	var templates []models.Template

	query := s.db.Where("user_id = ? OR organization_id IN (SELECT organization_id FROM user_organizations WHERE user_id = ?)",
		userID, userID)

	// Filter by project ID if provided
	if filters.ProjectID != nil {
		query = inProject(query, *filters.ProjectID)
	}

	// Apply filters
	if filters.IsActive != nil {
		query = query.Where("is_active = ?", *filters.IsActive)
	}
	if filters.Name != "" {
		query = query.Where("name ILIKE ?", "%"+filters.Name+"%")
	}

	// Apply ordering
	orderBy := "created_at DESC"
	if filters.OrderBy != "" {
		var ok bool
		if orderBy, ok = templateOrder[strings.ToLower(strings.TrimSpace(filters.OrderBy))]; !ok {
			return nil, invalid("order_by must be name, created_at or updated_at, optionally followed by asc or desc")
		}
	}
	query = query.Order(orderBy)

	// Apply pagination
	if filters.Limit > 0 {
		query = query.Limit(filters.Limit)
	}
	if filters.Offset > 0 {
		query = query.Offset(filters.Offset)
	}

	if err := query.Find(&templates).Error; err != nil {
		return nil, fmt.Errorf("failed to retrieve templates: %w", err)
	}

	return templates, nil
}

// Preview fills in a template that may not be saved yet. A mistake in the
// template is a problem to show, not an error.
func (s *TemplateService) Preview(req models.TemplatePreviewRequest) (message.Content, *models.TemplateProblem) {
	c := message.Content{Subject: req.Subject, HTML: req.HTMLContent, Text: req.TextContent}
	if c.HTML == "" && c.Text == "" {
		c.Text = " " // an empty draft isn't a mistake
	}
	r, err := message.Render(c, req.Data)
	if err != nil {
		p := templateProblem(err)
		// Go reports a missing {{end}} on the last line, which helps nobody.
		if strings.Contains(err.Error(), "unexpected EOF") {
			p.Line = unclosedLine(map[string]string{"subject": c.Subject, "html": c.HTML, "text": c.Text}[p.Part])
		}
		return r, p
	}
	return r, nil
}

// Go names the template and the line, such as "template: html:3:14: ...".
var problemPlace = regexp.MustCompile(`(?s)^(subject|HTML content|text content): (?:html/)?template:\s?(?:\w+):(\d+)(?::\d+)?: (?:executing "\w+" at |(?:in|expected) )?(.*)$`)

func templateProblem(err error) *models.TemplateProblem {
	p := &models.TemplateProblem{Part: "html", Message: err.Error()}
	for prefix, part := range map[string]string{"subject: ": "subject", "text content: ": "text", "HTML content: ": "html"} {
		if rest, ok := strings.CutPrefix(p.Message, prefix); ok {
			p.Part = part
			if m := problemPlace.FindStringSubmatch(err.Error()); m != nil {
				p.Line, _ = strconv.Atoi(m[2])
				rest = m[3]
			}
			p.Message = plainProblem(rest)
			if strings.Contains(rest, "leapmailr_") {
				p.Line = 0 // our own check, not a line they wrote
			}
			break
		}
	}
	return p
}

var blockAction = regexp.MustCompile(`\{\{-?\s*(if|range|with|block|define|end)\b`)

// unclosedLine finds the line of the last {{if}} or {{range}} without an {{end}}.
func unclosedLine(src string) int {
	var open []int
	for _, m := range blockAction.FindAllStringSubmatchIndex(src, -1) {
		if src[m[2]:m[3]] != "end" {
			open = append(open, m[0])
		} else if len(open) > 0 {
			open = open[:len(open)-1]
		}
	}
	if len(open) == 0 {
		return 0
	}
	return strings.Count(src[:open[len(open)-1]], "\n") + 1
}

var callError = regexp.MustCompile(`(?s)^<.*?>: (?:error calling \w+: )?`)

// plainProblem says the common mistakes in words.
func plainProblem(s string) string {
	switch {
	case strings.Contains(s, "bad character"), strings.Contains(s, "unclosed action"), strings.Contains(s, "unterminated"), strings.Contains(s, "in operand"), strings.Contains(s, "missing value for command"):
		return "Something between {{ and }} isn't finished"
	case strings.Contains(s, "unexpected EOF"):
		return "An {{if}}, {{range}} or {{with}} has no {{end}}"
	case strings.Contains(s, "unexpected {{end}}"):
		return "There is an {{end}} too many"
	case strings.Contains(s, "ends in a non-text context"), strings.Contains(s, "in quoted attr"), strings.Contains(s, "in unquoted attr"), strings.Contains(s, "in attribute name"):
		return "A tag or a quotation mark isn't closed"
	}
	s = callError.ReplaceAllString(s, "")
	if s == "" {
		return "This can't be filled in"
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// SendTest sends a draft with its sample values to one address.
func (s *TemplateService) SendTest(req models.TemplatePreviewRequest, userID uuid.UUID) error {
	if req.ToEmail == "" {
		return invalid("say where to send the test")
	}
	r, problem := s.Preview(req)
	if problem != nil {
		return invalid("the template has a mistake: %s", problem.Message)
	}
	if strings.TrimSpace(r.Subject) == "" {
		return invalid("write a subject first")
	}
	emails := NewEmailService()
	svc, err := emails.sendingService(nil, req.ProjectID, userID)
	if err != nil {
		return err
	}
	if blocked, why, err := NewSuppressionService().IsEmailSuppressed(req.ToEmail, userID); err != nil {
		return err
	} else if blocked {
		return invalid("%s is on your list of blocked addresses (%s)", req.ToEmail, why.Reason)
	}
	if _, err := emails.enqueue(draft{userID: userID, service: svc, asIs: true, subject: "[Test] " + r.Subject, toEmail: req.ToEmail,
		template: models.Template{HTMLContent: r.HTML, TextContent: r.Text}, metadata: `{"test": true}`}); err != nil {
		return err
	}
	wakeQueue()
	return nil
}

// TestTemplate tests a template with sample data
func (s *TemplateService) TestTemplate(templateID, userID uuid.UUID, testData map[string]interface{}) (*models.TemplateTestResult, error) {
	template, err := s.GetTemplate(templateID, userID)
	if err != nil {
		return nil, err
	}

	r, err := message.Render(content(*template), testData)
	if err != nil {
		return &models.TemplateTestResult{Success: false, Error: err.Error()}, nil
	}
	return &models.TemplateTestResult{Success: true, HTMLContent: r.HTML, TextContent: r.Text, Subject: r.Subject}, nil
}

// CloneTemplate creates a copy of an existing template
func (s *TemplateService) CloneTemplate(templateID, userID uuid.UUID, name string) (*models.Template, error) {
	original, err := s.GetTemplate(templateID, userID)
	if err != nil {
		return nil, err
	}

	clone := models.Template{
		UserID:      &userID,
		Name:        name,
		Description: original.Description + " (Copy)",
		Subject:     original.Subject,
		HTMLContent: original.HTMLContent,
		TextContent: original.TextContent,
		Design:      original.Design,
		SampleData:  original.SampleData,
		Variables:   original.Variables,
		Version:     1,
		IsActive:    true,
	}

	if err := s.db.Create(&clone).Error; err != nil {
		return nil, fmt.Errorf("failed to clone template: %w", err)
	}

	return &clone, nil
}

// GetTemplateVersions retrieves version history of a template
func (s *TemplateService) GetTemplateVersions(templateID, userID uuid.UUID) ([]models.TemplateVersion, error) {
	template, err := s.GetTemplate(templateID, userID)
	if err != nil {
		return nil, err
	}
	versions := []models.TemplateVersion{{ID: template.ID, Version: template.Version, Name: template.Name, Subject: template.Subject,
		HTMLContent: template.HTMLContent, TextContent: template.TextContent, CreatedAt: template.UpdatedAt, IsActive: true, Visual: template.Design != nil}}
	var revisions []models.TemplateRevision
	if err := s.db.Where("template_id = ?", template.ID).Order("version DESC").Limit(50).Find(&revisions).Error; err != nil {
		return nil, err
	}
	for _, r := range revisions {
		versions = append(versions, models.TemplateVersion{ID: r.ID, Version: r.Version, Name: r.Name, Subject: r.Subject,
			HTMLContent: r.HTMLContent, TextContent: r.TextContent, CreatedAt: r.CreatedAt, Visual: r.Design != nil})
	}
	return versions, nil
}

// RestoreTemplateVersion makes an earlier version current again, as a new version.
func (s *TemplateService) RestoreTemplateVersion(templateID, userID uuid.UUID, version int) (*models.Template, error) {
	if _, err := s.findTemplateForUpdate(templateID, userID); err != nil {
		return nil, ErrNotFound
	}
	var r models.TemplateRevision
	if err := s.db.Where("template_id = ? AND version = ?", templateID, version).Take(&r).Error; err != nil {
		return nil, ErrNotFound
	}
	return s.UpdateTemplate(templateID, models.UpdateTemplateRequest{Subject: r.Subject, HTMLContent: &r.HTMLContent, TextContent: &r.TextContent, Design: r.Design}, userID)
}

// GetDefaultTemplates retrieves all default/pre-built templates
func (s *TemplateService) GetDefaultTemplates(category string) ([]models.Template, error) {
	var templates []models.Template

	query := database.DB.Where("is_default = ? AND is_public = ? AND is_active = ?", true, true, true)

	// Filter by category if provided
	if category != "" {
		query = query.Where("category = ?", category)
	}

	if err := query.Order("category, name").Find(&templates).Error; err != nil {
		return nil, fmt.Errorf("failed to fetch default templates: %w", err)
	}

	return templates, nil
}

func content(t models.Template) message.Content {
	return message.Content{Subject: t.Subject, HTML: t.HTMLContent, Text: t.TextContent}
}
