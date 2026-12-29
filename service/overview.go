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

// Overview summarises an account's email and setup progress.
type Overview struct {
	Days   int         `json:"days"`
	Totals EmailCounts `json:"totals"`
	Daily  []DayCounts `json:"daily"`
	Setup  struct {
		Service  bool `json:"service"`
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
	o := &Overview{Days: days, Daily: []DayCounts{}}
	since := time.Now().AddDate(0, 0, -days)
	emails := db.Model(&models.EmailLog{}).Where("user_id = ? AND created_at >= ?", userID, since)
	if err := emails.Session(&gorm.Session{}).Select(countColumns).Scan(&o.Totals).Error; err != nil {
		return nil, err
	}
	if err := emails.Session(&gorm.Session{}).Select("to_char(created_at, 'YYYY-MM-DD') AS day, " + countColumns).
		Group("day").Order("day").Scan(&o.Daily).Error; err != nil {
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
	return o, nil
}
