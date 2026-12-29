package service

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"html"
	"regexp"
	"strings"
	"time"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Email tracking constants
const (
	htmlCloseBodyTag = "</body>"
)

var hrefAttribute = regexp.MustCompile(`(?i)(\s)href=(?:"([^"]+)"|'([^']+)')`)

// EmailTrackingService handles email open and click tracking
type EmailTrackingService struct {
	db *gorm.DB
}

// NewEmailTrackingService creates a new email tracking service
func NewEmailTrackingService() *EmailTrackingService {
	return &EmailTrackingService{
		db: database.GetDB(),
	}
}

// AddTracking stores a tracking record for an email and returns its HTML with
// an open pixel and tracked links.
func (s *EmailTrackingService) AddTracking(emailLogID uuid.UUID, htmlContent, baseURL string) (string, error) {
	pixelID, err := generateTrackingID()
	if err != nil {
		return "", err
	}
	if err := s.db.Create(&models.EmailTracking{EmailLogID: emailLogID, TrackingPixelID: pixelID}).Error; err != nil {
		return "", err
	}

	links := map[string]string{}
	htmlContent = hrefAttribute.ReplaceAllStringFunc(htmlContent, func(match string) string {
		m := hrefAttribute.FindStringSubmatch(match)
		target := html.UnescapeString(m[2] + m[3])
		lower := strings.ToLower(target)
		if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") || strings.HasPrefix(target, baseURL+"/api/v1/") {
			return match
		}
		id := generateLinkID(target)
		links[id] = target
		return fmt.Sprintf(`%shref="%s/api/v1/track/click/%s/%s"`, m[1], baseURL, pixelID, id)
	})
	for id, target := range links {
		if err := s.db.Create(&models.TrackedLink{TrackingPixelID: pixelID, LinkID: id, OriginalURL: target}).Error; err != nil {
			return "", err
		}
	}

	pixel := fmt.Sprintf(`<img src="%s/api/v1/track/open/%s" alt="" width="1" height="1" style="display:block;border:0" />`, baseURL, pixelID)
	if i := strings.LastIndex(strings.ToLower(htmlContent), htmlCloseBodyTag); i >= 0 {
		return htmlContent[:i] + pixel + htmlContent[i:], nil
	}
	return htmlContent + pixel, nil
}

// RecordOpen records an email open event
func (s *EmailTrackingService) RecordOpen(trackingPixelID string, ipAddress string, userAgent string) error {
	// Find tracking record
	var tracking models.EmailTracking
	if err := s.db.Where("tracking_pixel_id = ?", trackingPixelID).First(&tracking).Error; err != nil {
		return err
	}

	now := time.Now()

	// Check if this is a unique open (by IP + user agent)
	var existingOpen models.EmailOpenEvent
	isUnique := s.db.Where("tracking_id = ? AND ip_address = ? AND user_agent = ?",
		tracking.ID, ipAddress, userAgent).First(&existingOpen).Error == gorm.ErrRecordNotFound

	// Parse user agent for device and email client info
	device := parseDevice(userAgent)
	emailClient := parseEmailClient(userAgent)

	// Create open event
	openEvent := models.EmailOpenEvent{
		TrackingID:  tracking.ID,
		IPAddress:   ipAddress,
		UserAgent:   userAgent,
		Device:      device,
		EmailClient: emailClient,
		OpenedAt:    now,
	}

	if err := s.db.Create(&openEvent).Error; err != nil {
		return err
	}

	// Update tracking record
	updates := map[string]interface{}{
		"open_count":     gorm.Expr("open_count + 1"),
		"last_opened_at": now,
	}

	if tracking.FirstOpenedAt == nil {
		updates["first_opened_at"] = now
	}

	if isUnique {
		updates["unique_opens"] = gorm.Expr("unique_opens + 1")
	}

	if err := s.db.Model(&tracking).Updates(updates).Error; err != nil {
		return err
	}

	// Update EmailLog status if not already opened
	var emailLog models.EmailLog
	if err := s.db.Where("id = ?", tracking.EmailLogID).First(&emailLog).Error; err == nil {
		if emailLog.OpenedAt == nil {
			s.db.Model(&emailLog).Updates(map[string]interface{}{
				"status":    "opened",
				"opened_at": now,
			})
		}
	}

	return nil
}

// RecordClick records a link click event
func (s *EmailTrackingService) RecordClick(trackingPixelID string, linkID string, linkURL string, ipAddress string, userAgent string) error {
	// Find tracking record
	var tracking models.EmailTracking
	if err := s.db.Where("tracking_pixel_id = ?", trackingPixelID).First(&tracking).Error; err != nil {
		return err
	}

	now := time.Now()

	// Parse user agent
	device := parseDevice(userAgent)

	// Create click event
	clickEvent := models.EmailClickEvent{
		TrackingID: tracking.ID,
		LinkID:     linkID,
		LinkURL:    linkURL,
		IPAddress:  ipAddress,
		UserAgent:  userAgent,
		Device:     device,
		ClickedAt:  now,
	}

	if err := s.db.Create(&clickEvent).Error; err != nil {
		return err
	}

	// Update EmailLog status if not already clicked
	var emailLog models.EmailLog
	if err := s.db.Where("id = ?", tracking.EmailLogID).First(&emailLog).Error; err == nil {
		updates := map[string]interface{}{}

		// If never opened, mark as opened too
		if emailLog.OpenedAt == nil {
			updates["opened_at"] = now
		}

		if emailLog.ClickedAt == nil {
			updates["clicked_at"] = now
			updates["status"] = "clicked"
		}

		if len(updates) > 0 {
			s.db.Model(&emailLog).Updates(updates)
		}
	}

	return nil
}

// GetTrackedLinkURL retrieves the original URL for a tracked link from database
// SECURITY: This method ensures URLs are pre-approved (stored at send time), not user-controlled
func (s *EmailTrackingService) GetTrackedLinkURL(trackingPixelID string, linkID string) (string, error) {
	var trackedLink models.TrackedLink
	err := s.db.Where("tracking_pixel_id = ? AND link_id = ?", trackingPixelID, linkID).
		First(&trackedLink).Error

	if err != nil {
		return "", fmt.Errorf("tracked link not found: %w", err)
	}

	return trackedLink.OriginalURL, nil
}

// GetAnalytics retrieves analytics for a specific email
func (s *EmailTrackingService) GetAnalytics(emailLogID, userID uuid.UUID) (*models.EmailTrackingAnalytics, error) {
	if _, err := NewEmailService().GetEmailStatus(emailLogID, userID); err != nil {
		return nil, err
	}
	var tracking models.EmailTracking
	if err := s.db.Where("email_log_id = ?", emailLogID).
		Preload("OpenEvents").
		Preload("ClickEvents").
		First(&tracking).Error; err != nil {
		return nil, err
	}

	analytics := &models.EmailTrackingAnalytics{
		EmailLogID:      emailLogID,
		TotalOpens:      tracking.OpenCount,
		UniqueOpens:     tracking.UniqueOpens,
		FirstOpenedAt:   tracking.FirstOpenedAt,
		LastOpenedAt:    tracking.LastOpenedAt,
		DeviceBreakdown: make(map[string]int),
		ClientBreakdown: make(map[string]int),
	}

	// Calculate click stats
	s.calculateClickStats(analytics, tracking.ClickEvents)

	// Device and client breakdown
	s.calculateDeviceBreakdown(analytics, tracking.OpenEvents)

	return analytics, nil
}

func (s *EmailTrackingService) calculateClickStats(analytics *models.EmailTrackingAnalytics, clickEvents []models.EmailClickEvent) {
	totalClicks := len(clickEvents)
	uniqueClicks := make(map[string]bool)
	linkStats := make(map[string]*models.LinkStats)

	var firstClickedAt, lastClickedAt *time.Time

	for _, click := range clickEvents {
		// Track first and last click
		if firstClickedAt == nil || click.ClickedAt.Before(*firstClickedAt) {
			firstClickedAt = &click.ClickedAt
		}
		if lastClickedAt == nil || click.ClickedAt.After(*lastClickedAt) {
			lastClickedAt = &click.ClickedAt
		}

		// Track unique clicks by IP
		uniqueKey := fmt.Sprintf("%s|%s", click.IPAddress, click.UserAgent)
		uniqueClicks[uniqueKey] = true

		// Aggregate link stats
		if _, exists := linkStats[click.LinkURL]; !exists {
			linkStats[click.LinkURL] = &models.LinkStats{
				LinkURL:      click.LinkURL,
				LinkText:     click.LinkText,
				TotalClicks:  0,
				UniqueClicks: 0,
			}
		}
		linkStats[click.LinkURL].TotalClicks++
	}

	analytics.TotalClicks = totalClicks
	analytics.UniqueClicks = len(uniqueClicks)
	analytics.FirstClickedAt = firstClickedAt
	analytics.LastClickedAt = lastClickedAt

	// Calculate rates
	if analytics.UniqueOpens > 0 {
		analytics.OpenRate = 100.0 // Email sent, so 100% if opened
		analytics.ClickRate = float64(analytics.UniqueClicks) / float64(analytics.UniqueOpens) * 100.0
		analytics.ClickToOpenRate = float64(analytics.UniqueClicks) / float64(analytics.UniqueOpens) * 100.0
	}
}

func (s *EmailTrackingService) calculateDeviceBreakdown(analytics *models.EmailTrackingAnalytics, openEvents []models.EmailOpenEvent) {
	for _, open := range openEvents {
		if open.Device != "" {
			analytics.DeviceBreakdown[open.Device]++
		}
		if open.EmailClient != "" {
			analytics.ClientBreakdown[open.EmailClient]++
		}
	}
}

// GetEvents returns the opens and clicks of one of the user's emails.
func (s *EmailTrackingService) GetEvents(emailLogID, userID uuid.UUID) ([]models.EmailOpenEvent, []models.EmailClickEvent, error) {
	opens, clicks := []models.EmailOpenEvent{}, []models.EmailClickEvent{}
	if _, err := NewEmailService().GetEmailStatus(emailLogID, userID); err != nil {
		return opens, clicks, err
	}
	ids := s.db.Model(&models.EmailTracking{}).Select("id").Where("email_log_id = ?", emailLogID)
	if err := s.db.Where("tracking_id IN (?)", ids).Order("opened_at DESC").Limit(500).Find(&opens).Error; err != nil {
		return opens, clicks, err
	}
	err := s.db.Where("tracking_id IN (?)", ids).Order("clicked_at DESC").Limit(500).Find(&clicks).Error
	return opens, clicks, err
}

// GetCampaignAnalytics summarises one bulk send.
func (s *EmailTrackingService) GetCampaignAnalytics(batchID, userID uuid.UUID) (*models.CampaignTrackingAnalytics, error) {
	var n struct{ Total, Accepted, Delivered, Opened, Clicked, Bounced, Failed int }
	err := s.db.Model(&models.EmailLog{}).Select(`COUNT(*) AS total, COUNT(sent_at) AS accepted, COUNT(delivered_at) AS delivered,
		COUNT(opened_at) AS opened, COUNT(clicked_at) AS clicked,
		COUNT(*) FILTER (WHERE status = 'bounced') AS bounced, COUNT(*) FILTER (WHERE status = 'failed') AS failed`).
		Where("batch_id = ? AND user_id = ?", batchID, userID).Scan(&n).Error
	if err != nil {
		return nil, err
	}
	if n.Total == 0 {
		return nil, ErrNotFound
	}
	percent := func(part, whole int) float64 {
		if whole == 0 {
			return 0
		}
		return float64(part) / float64(whole) * 100
	}
	return &models.CampaignTrackingAnalytics{CampaignID: batchID.String(), TotalSent: n.Accepted, TotalDelivered: n.Delivered,
		TotalOpened: n.Opened, TotalClicked: n.Clicked, TotalBounced: n.Bounced, TotalFailed: n.Failed,
		OpenRate: percent(n.Opened, n.Accepted), ClickRate: percent(n.Clicked, n.Accepted), BounceRate: percent(n.Bounced, n.Accepted),
		DeliveryRate: percent(n.Delivered, n.Accepted), ClickToOpenRate: percent(n.Clicked, n.Opened)}, nil
}

// Helper functions

// generateTrackingID generates a unique tracking ID
func generateTrackingID() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// generateLinkID generates a deterministic ID for a link
func generateLinkID(url string) string {
	sum := sha256.Sum256([]byte(url))
	return hex.EncodeToString(sum[:12])
}

// parseDevice determines device type from user agent
func parseDevice(userAgent string) string {
	ua := strings.ToLower(userAgent)

	if strings.Contains(ua, "mobile") || strings.Contains(ua, "android") || strings.Contains(ua, "iphone") {
		return "Mobile"
	}

	if strings.Contains(ua, "tablet") || strings.Contains(ua, "ipad") {
		return "Tablet"
	}

	return "Desktop"
}

// parseEmailClient determines email client from user agent
func parseEmailClient(userAgent string) string {
	ua := strings.ToLower(userAgent)

	clients := map[string]string{
		"gmail":       "Gmail",
		"outlook":     "Outlook",
		"apple mail":  "Apple Mail",
		"thunderbird": "Thunderbird",
		"yahoo":       "Yahoo Mail",
		"aol":         "AOL Mail",
		"protonmail":  "ProtonMail",
	}

	for key, value := range clients {
		if strings.Contains(ua, key) {
			return value
		}
	}

	return "Unknown"
}

// GetTrackingPixel returns a 1x1 transparent GIF
func GetTrackingPixel() []byte {
	// 1x1 transparent GIF (43 bytes)
	gif := []byte{
		0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x01, 0x00,
		0x01, 0x00, 0x80, 0x00, 0x00, 0xFF, 0xFF, 0xFF,
		0x00, 0x00, 0x00, 0x21, 0xF9, 0x04, 0x01, 0x00,
		0x00, 0x00, 0x00, 0x2C, 0x00, 0x00, 0x00, 0x00,
		0x01, 0x00, 0x01, 0x00, 0x00, 0x02, 0x02, 0x44,
		0x01, 0x00, 0x3B,
	}
	return gif
}
