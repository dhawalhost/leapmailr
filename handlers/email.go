package handlers

import (
	"html/template"
	"net/http"

	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/service"
	"github.com/dhawalhost/leapmailr/utils"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// SendEmailHandler queues one email. Send an Idempotency-Key header to make
// retries safe.
func SendEmailHandler(c *gin.Context) {
	var req models.EmailRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request data", "details": err.Error()})
		return
	}
	if key := c.GetHeader("Idempotency-Key"); key != "" {
		if len(key) > 255 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Idempotency-Key is too long"})
			return
		}
		req.IdempotencyKey = key
	}
	email, err := service.NewEmailService().SendEmail(req, currentUser(c).ID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, gin.H{
		"status":  "success",
		"message": "Email accepted for delivery",
		"data":    gin.H{"email_id": email.ID, "status": email.Status},
	})
}

// SendBulkEmailHandler queues one email per recipient
func SendBulkEmailHandler(c *gin.Context) {
	var req models.BulkEmailRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request data", "details": err.Error()})
		return
	}
	result, err := service.NewEmailService().SendBulkEmail(req, currentUser(c).ID)
	if err != nil {
		respondError(c, err)
		return
	}
	ids := make([]uuid.UUID, len(result.Emails))
	for i, e := range result.Emails {
		ids[i] = e.ID
	}
	c.JSON(http.StatusAccepted, gin.H{
		"status":  "success",
		"message": "Bulk emails accepted for delivery",
		"data":    gin.H{"batch_id": result.BatchID, "total_emails": len(ids), "email_ids": ids, "skipped": result.Skipped},
	})
}

// CancelEmailHandler cancels a scheduled or waiting email
func CancelEmailHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	if err := service.NewEmailService().CancelEmail(id, currentUser(c).ID); err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success", "message": "Email canceled"})
}

// GetEmailHistoryHandler returns a page of email history
func GetEmailHistoryHandler(c *gin.Context) {
	limit, offset, err := utils.ValidatePaginationParams(c.DefaultQuery("limit", "100"), c.Query("offset"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	search, err := utils.SanitizeSearchQuery(c.Query("search"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	filters := models.EmailHistoryFilters{Status: c.Query("status"), Search: search, Limit: limit, Offset: offset}
	if batch := c.Query("batch_id"); batch != "" {
		id, err := uuid.Parse(batch)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid batch_id"})
			return
		}
		filters.BatchID = &id
	}
	emails, total, err := service.NewEmailService().GetEmailHistory(currentUser(c).ID, filters)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success", "data": emails, "total": total})
}

// GetEmailStatusHandler returns one email with its delivery attempts
func GetEmailStatusHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	email, err := service.NewEmailService().GetEmailStatus(id, currentUser(c).ID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success", "data": email})
}

var unsubscribePage = template.Must(template.New("unsubscribe").Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width,initial-scale=1"><title>Unsubscribe</title><style>
body{font:16px/1.5 system-ui,sans-serif;max-width:28rem;margin:15vh auto;padding:0 1.5rem;color:#1a1a1a}
button{font:inherit;padding:.6rem 1.2rem;border:0;border-radius:.4rem;background:#1a1a1a;color:#fff;cursor:pointer}</style></head><body>
{{if .Done}}<h1>You're unsubscribed</h1><p>{{.Email}} won't receive more emails from this sender.</p>
{{else}}<h1>Unsubscribe?</h1><p>Stop sending emails from this sender to {{.Email}}.</p><form method="post"><button>Unsubscribe</button></form>{{end}}
</body></html>`))

// UnsubscribeHandler serves unsubscribe links. GET only asks for confirmation,
// because mail scanners open links on their own. POST unsubscribes, which is
// also what one-click unsubscribe (RFC 8058) sends.
func UnsubscribeHandler(c *gin.Context) {
	done := c.Request.Method == http.MethodPost
	email, err := service.NewEmailService().Unsubscribe(c.Param("token"), done)
	if err != nil {
		respondError(c, err)
		return
	}
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Status(http.StatusOK)
	_ = unsubscribePage.Execute(c.Writer, gin.H{"Email": email, "Done": done})
}
