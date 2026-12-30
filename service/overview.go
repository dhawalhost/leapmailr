package service

import (
	"time"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// EmailCounts are totals for a period. Each email counts once per column.
type EmailCounts struct {
	Total     int `json:"total"`
	Sent      int `json:"sent"` // accepted by a provider
	Delivered int `json:"delivered"`
	Opened    int `json:"opened"`
	Clicked   int `json:"clicked"`
	Failed    int `json:"failed"` // failed or bounced
	Waiting   int `json:"waiting"`
}

// DayCounts are the totals for one day.
type DayCounts struct {
	Day string `json:"day"`
	EmailCounts
}

// ProviderDay is what one provider did with emails on one day.
type ProviderDay struct {
	Day      string `json:"day"`
	Sent     int    `json:"sent"`
	Problems int    `json:"problems"` // attempts that moved on to a retry or a backup
}

// ProviderCounts shows which provider carried the account's email.
type ProviderCounts struct {
	ServiceID uuid.UUID     `json:"service_id"`
	Name      string        `json:"name"`
	Priority  int           `json:"failover_priority"`
	IsDefault bool          `json:"is_default"`
	Status    string        `json:"status"`
	Sent      int           `json:"sent"`
	Problems  int           `json:"problems"`
	Daily     []ProviderDay `json:"daily" gorm:"-"`
}

// TemplateCounts are the totals for one template.
type TemplateCounts struct {
	TemplateID uuid.UUID `json:"template_id"`
	Name       string    `json:"name"`
	Sent       int       `json:"sent"`
	Opened     int       `json:"opened"`
	Clicked    int       `json:"clicked"`
}

// Overview summarises an account's email and setup progress.
type Overview struct {
	Days   int         `json:"days"`
	Totals EmailCounts `json:"totals"`
	Daily  []DayCounts `json:"daily"`
	// Rerouted counts emails a backup delivered after another provider failed.
	Rerouted  int              `json:"rerouted"`
	Providers []ProviderCounts `json:"providers"`
	Templates []TemplateCounts `json:"templates"`
	Setup     struct {
		Service  bool `json:"service"`
		Sender   bool `json:"sender"` // a provider may send from its own address
		Template bool `json:"template"`
		Sent     bool `json:"sent"`
		APIKey   bool `json:"api_key"`
	} `json:"setup"`
}

const countColumns = `COUNT(*) AS total, COUNT(sent_at) AS sent, COUNT(delivered_at) AS delivered, COUNT(opened_at) AS opened,
	COUNT(clicked_at) AS clicked, COUNT(*) FILTER (WHERE status IN ('failed', 'bounced')) AS failed,
	COUNT(*) FILTER (WHERE status IN ('queued', 'scheduled', 'sending', 'retrying')) AS waiting`

// GetOverview counts the user's emails over the last days.
func GetOverview(userID uuid.UUID, days int) (*Overview, error) {
	db := database.GetDB()
	o := &Overview{Days: days, Daily: []DayCounts{}, Templates: []TemplateCounts{}}
	since := time.Now().AddDate(0, 0, -days)
	emails := db.Model(&models.EmailLog{}).Where("user_id = ? AND created_at >= ?", userID, since)
	if err := emails.Session(&gorm.Session{}).Select(countColumns).Scan(&o.Totals).Error; err != nil {
		return nil, err
	}
	if err := emails.Session(&gorm.Session{}).Select("to_char(created_at, 'YYYY-MM-DD') AS day, " + countColumns).
		Group("day").Order("day").Scan(&o.Daily).Error; err != nil {
		return nil, err
	}
	if err := o.countProviders(db, userID, since); err != nil {
		return nil, err
	}
	if err := db.Raw(`SELECT t.id AS template_id, t.name, COUNT(e.sent_at) AS sent, COUNT(e.opened_at) AS opened, COUNT(e.clicked_at) AS clicked
		FROM email_logs e JOIN templates t ON t.id = e.template_id
		WHERE e.user_id = ? AND e.created_at >= ? AND e.sent_at IS NOT NULL
		GROUP BY t.id, t.name ORDER BY sent DESC, t.name LIMIT 10`, userID, since).Scan(&o.Templates).Error; err != nil {
		return nil, err
	}
	for _, step := range []struct {
		done  *bool
		model interface{}
		where string
	}{
		{&o.Setup.Service, &models.EmailService{}, "user_id = ?"},
		{&o.Setup.Template, &models.Template{}, "user_id = ?"},
		{&o.Setup.Sent, &models.EmailLog{}, "user_id = ? AND sent_at IS NOT NULL"},
		{&o.Setup.APIKey, &models.APIKeyPair{}, "user_id = ?"},
	} {
		if err := db.Raw("SELECT EXISTS (?)", db.Model(step.model).Select("1").Where(step.where, userID)).Scan(step.done).Error; err != nil {
			return nil, err
		}
	}
	var services []models.EmailService
	if err := db.Where(queryUserID, userID).Order("is_default DESC, created_at").Find(&services).Error; err != nil {
		return nil, err
	}
	for _, p := range services {
		why, err := NewSenderService().Refused(p.FromEmail, p, userID)
		if err != nil {
			return nil, err
		}
		if why == "" {
			o.Setup.Sender = true
			break
		}
	}
	return o, nil
}

// countProviders fills in what each provider carried, in the order they are tried.
func (o *Overview) countProviders(db *gorm.DB, userID uuid.UUID, since time.Time) error {
	o.Providers = []ProviderCounts{}
	if err := db.Model(&models.EmailService{}).Select("id AS service_id, name, failover_priority AS priority, is_default, status").
		Where("user_id = ?", userID).Order("is_default DESC, failover_priority = 0, failover_priority, created_at").
		Scan(&o.Providers).Error; err != nil {
		return err
	}
	var rows []struct {
		ServiceID uuid.UUID
		ProviderDay
	}
	if err := db.Raw(`SELECT a.service_id, to_char(a.created_at, 'YYYY-MM-DD') AS day,
			COUNT(*) FILTER (WHERE a.outcome = 'sent') AS sent, COUNT(*) FILTER (WHERE a.outcome IN ('provider_error', 'skipped')) AS problems
		FROM email_attempts a JOIN email_logs e ON e.id = a.email_log_id
		WHERE e.user_id = ? AND a.created_at >= ? AND a.service_id IS NOT NULL
		GROUP BY a.service_id, day ORDER BY day`, userID, since).Scan(&rows).Error; err != nil {
		return err
	}
	at := map[uuid.UUID]int{}
	for i := range o.Providers {
		o.Providers[i].Daily = []ProviderDay{}
		at[o.Providers[i].ServiceID] = i
	}
	for _, r := range rows {
		if i, ok := at[r.ServiceID]; ok {
			p := &o.Providers[i]
			p.Sent, p.Problems, p.Daily = p.Sent+r.Sent, p.Problems+r.Problems, append(p.Daily, r.ProviderDay)
		}
	}
	return db.Raw(`SELECT COUNT(DISTINCT s.email_log_id) FROM email_attempts s
		JOIN email_attempts f ON f.email_log_id = s.email_log_id AND f.outcome IN ('provider_error', 'skipped') AND f.service_id <> s.service_id AND f.created_at <= s.created_at
		JOIN email_logs e ON e.id = s.email_log_id
		WHERE e.user_id = ? AND s.outcome = 'sent' AND s.created_at >= ?`, userID, since).Scan(&o.Rerouted).Error
}

// inProject limits a query to a project. Items created without a project, as
// API clients usually do, belong to the default one.
func inProject(q *gorm.DB, projectID uuid.UUID) *gorm.DB {
	return q.Where("(project_id = ? OR (project_id IS NULL AND EXISTS (SELECT 1 FROM projects p WHERE p.id = ? AND p.is_default)))", projectID, projectID)
}
