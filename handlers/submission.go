package handlers

import (
	"encoding/csv"
	"net/http"
	"strconv"
	"strings"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const maxSubmissionPage = 100

func submissionFilter(c *gin.Context) (service.SubmissionFilter, bool) {
	f := service.SubmissionFilter{View: c.Query("view"), Search: strings.TrimSpace(c.Query("search"))}
	if v := c.Query("form_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid form ID"})
			return f, false
		}
		f.FormID = &id
	}
	f.Limit, _ = strconv.Atoi(c.Query("limit"))
	if f.Limit < 1 || f.Limit > maxSubmissionPage {
		f.Limit = 25
	}
	if f.Offset, _ = strconv.Atoi(c.Query("offset")); f.Offset < 0 {
		f.Offset = 0
	}
	return f, true
}

// ListSubmissionsHandler lists the messages people sent through forms
func ListSubmissionsHandler(c *gin.Context) {
	f, ok := submissionFilter(c)
	if !ok {
		return
	}
	rows, total, err := service.NewFormService().Submissions(currentUser(c).ID, f)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"submissions": rows, "total": total})
}

// ExportSubmissionsHandler downloads the same list as a CSV file
func ExportSubmissionsHandler(c *gin.Context) {
	f, ok := submissionFilter(c)
	if !ok {
		return
	}
	table, err := service.NewFormService().ExportSubmissions(currentUser(c).ID, f)
	if err != nil {
		respondError(c, err)
		return
	}
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", "attachment; filename=messages.csv")
	_ = csv.NewWriter(c.Writer).WriteAll(table)
}

// ChangeSubmissionsHandler marks or deletes several submissions at once
func ChangeSubmissionsHandler(c *gin.Context) {
	var req struct {
		IDs    []uuid.UUID `json:"ids" binding:"required,min=1,max=100"`
		Action string      `json:"action" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Choose 1 to 100 messages and an action"})
		return
	}
	if err := service.NewFormService().ChangeSubmissions(currentUser(c).ID, req.IDs, req.Action); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// ResendSubmissionHandler emails a saved message to the form's owner again
func ResendSubmissionHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	if err := service.NewFormService().ResendSubmission(id, currentUser(c).ID); err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"status": "queued"})
}

// ListAlertsHandler returns what needs attention, for every dashboard page
func ListAlertsHandler(c *gin.Context) {
	user := currentUser(c)
	alerts, err := service.NewAlertService().Open(user.ID)
	if err != nil {
		respondError(c, err)
		return
	}
	_, unread, err := service.NewFormService().Submissions(user.ID, service.SubmissionFilter{View: "unread", Limit: 1})
	if err != nil {
		respondError(c, err)
		return
	}
	allowance, err := service.NewLimitService().Allowance(user.ID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"alerts": alerts, "unread": unread, "email": !user.AlertsOff, "account": allowance, "admin": service.IsAdmin(user)})
}

// DismissAlertHandler closes an alert
func DismissAlertHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	if err := service.NewAlertService().Dismiss(id, currentUser(c).ID); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// AlertSettingsHandler turns alert emails on or off
func AlertSettingsHandler(c *gin.Context) {
	var req struct {
		Email *bool `json:"email" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "email must be true or false"})
		return
	}
	if err := database.GetDB().Model(&models.User{}).Where("id = ?", currentUser(c).ID).Update("alerts_off", !*req.Email).Error; err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"email": *req.Email})
}
