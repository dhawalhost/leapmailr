package handlers

import (
	"net/http"

	"github.com/dhawalhost/leapmailr/middleware"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/service"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// AddDestinationHandler sends a form's messages to another app too
func AddDestinationHandler(c *gin.Context) {
	form, ok := pathID(c, "id")
	if !ok {
		return
	}
	var req models.DestinationRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "kind must be slack, discord or webhook, and address is required"})
		return
	}
	destination, secret, err := service.NewFormService().AddDestination(form, currentUser(c).ID, req)
	if err != nil {
		respondError(c, err)
		return
	}
	answer := gin.H{"destination": destination}
	if secret != "" {
		answer["secret"] = secret
	}
	c.JSON(http.StatusCreated, answer)
}

func destinationIDs(c *gin.Context) (form, destination uuid.UUID, ok bool) {
	if form, ok = pathID(c, "id"); ok {
		destination, ok = pathID(c, "destination")
	}
	return form, destination, ok
}

// RemoveDestinationHandler stops sending a form's messages to an app
func RemoveDestinationHandler(c *gin.Context) {
	form, destination, ok := destinationIDs(c)
	if !ok {
		return
	}
	if err := service.NewFormService().RemoveDestination(destination, form, currentUser(c).ID); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// TestDestinationHandler sends a sample message to an app
func TestDestinationHandler(c *gin.Context) {
	form, destination, ok := destinationIDs(c)
	if !ok {
		return
	}
	user := currentUser(c)
	if !middleware.Allow("test-destination:"+user.ID.String(), 20) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "Too many tests. Please try again in a minute."})
		return
	}
	if err := service.NewFormService().TestDestination(c.Request.Context(), destination, form, user.ID); err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "sent"})
}

// ResendForwardsHandler tries a message again at the apps that didn't get it
func ResendForwardsHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	if err := service.NewFormService().ResendForwards(id, currentUser(c).ID); err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"status": "queued"})
}
