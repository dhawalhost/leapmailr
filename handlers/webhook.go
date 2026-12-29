package handlers

import (
	"net/http"
	"strings"
	"time"

	"github.com/dhawalhost/leapmailr/service"
	"github.com/gin-gonic/gin"
)

type sendGridEvent struct {
	Email     string `json:"email"`
	Event     string `json:"event"`
	Type      string `json:"type"` // "blocked" bounces are temporary
	Reason    string `json:"reason"`
	SMTPID    string `json:"smtp-id"`
	Timestamp int64  `json:"timestamp"`
}

type mailgunPayload struct {
	EventData struct {
		Event          string  `json:"event"`
		Recipient      string  `json:"recipient"`
		Reason         string  `json:"reason"`
		Severity       string  `json:"severity"`
		Timestamp      float64 `json:"timestamp"`
		DeliveryStatus struct {
			Description string `json:"description"`
			Message     string `json:"message"`
		} `json:"delivery-status"`
		Message struct {
			Headers struct {
				MessageID string `json:"message-id"`
			} `json:"headers"`
		} `json:"message"`
	} `json:"event-data"`
}

type genericEvent struct {
	MessageID string `json:"message_id"`
	Email     string `json:"email" binding:"required"`
	Event     string `json:"event" binding:"required"`
	Reason    string `json:"reason"`
	Timestamp int64  `json:"timestamp"`
}

// WebhookHandler receives delivery events. The URL holds a secret token that
// belongs to one email service, and events only affect that service's emails.
func WebhookHandler(c *gin.Context) {
	svc, err := service.FindServiceByWebhookToken(c.Param("token"))
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Unknown webhook URL"})
		return
	}

	var events []service.EmailEvent
	switch c.Param("provider") {
	case "sendgrid":
		var payload []sendGridEvent
		if err := c.ShouldBindJSON(&payload); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid payload"})
			return
		}
		for _, e := range payload {
			events = append(events, service.EmailEvent{MessageID: e.SMTPID, Email: e.Email, Event: e.Event, Reason: e.Reason,
				Permanent: e.Event == "bounce" && e.Type != "blocked", Timestamp: unixTime(e.Timestamp), Provider: "sendgrid"})
		}
	case "mailgun":
		var payload mailgunPayload
		if err := c.ShouldBindJSON(&payload); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid payload"})
			return
		}
		d := payload.EventData
		event := d.Event
		if event == "failed" && d.Severity == "temporary" {
			event = "deferred"
		}
		events = append(events, service.EmailEvent{MessageID: d.Message.Headers.MessageID, Email: d.Recipient, Event: event,
			Reason:    strings.TrimSpace(strings.Join([]string{d.Reason, d.DeliveryStatus.Description, d.DeliveryStatus.Message}, " ")),
			Permanent: event == "failed", Timestamp: unixTime(int64(d.Timestamp)), Provider: "mailgun"})
	case "generic":
		var e genericEvent
		if err := c.ShouldBindJSON(&e); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "email and event are required"})
			return
		}
		events = append(events, service.EmailEvent{MessageID: e.MessageID, Email: e.Email, Event: e.Event, Reason: e.Reason,
			Permanent: true, Timestamp: unixTime(e.Timestamp), Provider: "generic"})
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "Unsupported provider"})
		return
	}

	tracker := service.NewWebhookTrackingService()
	for _, e := range events {
		// An error makes the provider send the batch again; events are safe to repeat.
		if err := tracker.ProcessWebhookEvent(svc, e); err != nil {
			respondError(c, err)
			return
		}
	}
	c.JSON(http.StatusOK, gin.H{"status": "processed", "total": len(events)})
}

func unixTime(ts int64) time.Time {
	if ts == 0 {
		return time.Now()
	}
	return time.Unix(ts, 0)
}
