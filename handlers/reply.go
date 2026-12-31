package handlers

import (
	"crypto/subtle"
	"io"
	"net/http"
	"os"
	"strings"

	"github.com/dhawalhost/leapmailr/middleware"
	"github.com/dhawalhost/leapmailr/service"
	"github.com/gin-gonic/gin"
)

// ListRepliesHandler returns the conversation after a form message
func ListRepliesHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	replies, err := service.NewFormService().Replies(id, currentUser(c).ID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"replies": replies, "answers_in_inbox": service.ReceivesEmail()})
}

// ReplyHandler emails an answer to the person who sent a form message
func ReplyHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	var req struct {
		Body string `json:"body"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := service.NewFormService().Reply(id, currentUser(c).ID, req.Body); err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"status": "queued"})
}

// InboundHandler takes an email from the mail server that receives them, as it
// came in. A 404 tells that server to refuse it, and a 5xx to try again.
func InboundHandler(c *gin.Context) {
	secret := os.Getenv("INBOUND_SECRET")
	given, _ := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
	if secret == "" || subtle.ConstantTimeCompare([]byte(given), []byte(secret)) != 1 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Not found"})
		return
	}
	to := c.GetHeader("X-Envelope-To")
	if !middleware.Allow("inbound:"+strings.ToLower(to), 10) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "Too many emails to one conversation"})
		return
	}
	raw, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "The email is too large"})
		return
	}
	if err := service.NewFormService().Receive(to, raw); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
