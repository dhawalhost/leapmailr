package handlers

import (
	"net/http"
	"strconv"

	"github.com/dhawalhost/leapmailr/service"
	"github.com/dhawalhost/leapmailr/utils"
	"github.com/gin-gonic/gin"
)

// TrackOpenHandler handles email open tracking via pixel
func TrackOpenHandler(c *gin.Context) {
	trackingPixelID := c.Param("pixel_id")

	// Validate tracking ID
	if err := utils.ValidateTrackingID(trackingPixelID); err != nil {
		// Return transparent pixel anyway (don't reveal tracking failure)
		c.Data(http.StatusOK, "image/gif", service.GetTrackingPixel())
		return
	}

	// Get client info
	ipAddress := c.ClientIP()
	userAgent := c.GetHeader("User-Agent")

	// Record open event (async to not slow down pixel load)
	go func() {
		trackingService := service.NewEmailTrackingService()
		_ = trackingService.RecordOpen(trackingPixelID, ipAddress, userAgent)
	}()

	// Return 1x1 transparent GIF
	c.Header("Cache-Control", "no-cache, no-store, must-revalidate")
	c.Header("Pragma", "no-cache")
	c.Header("Expires", "0")
	c.Data(http.StatusOK, "image/gif", service.GetTrackingPixel())
}

// TrackClickHandler handles link click tracking and redirect
// SECURITY: No longer accepts URLs from user input - retrieves from database
func TrackClickHandler(c *gin.Context) {
	trackingPixelID := c.Param("pixel_id")
	linkID := c.Param("link_id")

	// Validate tracking IDs
	if err := utils.ValidateTrackingID(trackingPixelID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid tracking pixel ID"})
		return
	}
	if err := utils.ValidateTrackingID(linkID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid link ID"})
		return
	}

	// SECURITY: Retrieve pre-approved URL from database (stored at send time)
	// This prevents open redirect attacks - URL is NOT from user input
	trackingService := service.NewEmailTrackingService()
	originalURL, err := trackingService.GetTrackedLinkURL(trackingPixelID, linkID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{
			"error": "Tracked link not found",
		})
		return
	}

	// Additional validation as defense-in-depth
	// (URLs should already be validated at send time, but validate again)
	if err := utils.ValidateRedirectURL(originalURL); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error":   "Invalid redirect URL",
			"details": "The stored URL failed validation",
		})
		return
	}

	// Get client info
	ipAddress := c.ClientIP()
	userAgent := c.GetHeader("User-Agent")

	// Record click event (async)
	go func() {
		trackingService := service.NewEmailTrackingService()
		_ = trackingService.RecordClick(trackingPixelID, linkID, originalURL, ipAddress, userAgent)
	}()

	// Redirect to pre-approved URL from database (NOT from user input)
	c.Redirect(http.StatusFound, originalURL)
}

// GetEmailAnalyticsHandler returns analytics for one of the user's emails
func GetEmailAnalyticsHandler(c *gin.Context) {
	id, ok := pathID(c, "email_id")
	if !ok {
		return
	}
	analytics, err := service.NewEmailTrackingService().GetAnalytics(id, currentUser(c).ID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Analytics not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success", "data": analytics})
}

// GetCampaignAnalyticsHandler returns totals for one bulk send
func GetCampaignAnalyticsHandler(c *gin.Context) {
	id, ok := pathID(c, "campaign_id")
	if !ok {
		return
	}
	analytics, err := service.NewEmailTrackingService().GetCampaignAnalytics(id, currentUser(c).ID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success", "data": analytics})
}

// GetEmailTrackingEventsHandler returns the opens and clicks of one email
func GetEmailTrackingEventsHandler(c *gin.Context) {
	id, ok := pathID(c, "email_id")
	if !ok {
		return
	}
	opens, clicks, err := service.NewEmailTrackingService().GetEvents(id, currentUser(c).ID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success", "data": gin.H{"email_id": id, "open_events": opens, "click_events": clicks}})
}

// GetOverviewHandler returns totals and setup progress for the dashboard
func GetOverviewHandler(c *gin.Context) {
	days, err := strconv.Atoi(c.DefaultQuery("days", "30"))
	if err != nil || days < 1 || days > 365 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "days must be between 1 and 365"})
		return
	}
	overview, err := service.GetOverview(currentUser(c).ID, days)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success", "data": overview})
}
