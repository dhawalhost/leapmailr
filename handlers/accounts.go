package handlers

import (
	"net/http"
	"strconv"

	"github.com/dhawalhost/leapmailr/service"
	"github.com/gin-gonic/gin"
)

// RequireAdmin hides a route from everyone who doesn't run this server.
func RequireAdmin() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !service.IsAdmin(currentUser(c)) {
			c.AbortWithStatusJSON(http.StatusNotFound, gin.H{"error": "Not found"})
			return
		}
		c.Next()
	}
}

// ListAccountsHandler lists the server's accounts
func ListAccountsHandler(c *gin.Context) {
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "25"))
	offset, _ := strconv.Atoi(c.Query("offset"))
	rows, total, err := service.NewLimitService().Accounts(c.Query("search"), c.Query("view") == "paused", min(max(limit, 1), 100), max(offset, 0))
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"accounts": rows, "total": total})
}

// PauseAccountHandler stops an account from sending
func PauseAccountHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	var req struct {
		Reason string `json:"reason" binding:"required,max=300"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Say why. The customer sees the reason."})
		return
	}
	if err := service.NewLimitService().Pause(id, req.Reason, currentUser(c)); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// ResumeAccountHandler lets an account send again
func ResumeAccountHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	if err := service.NewLimitService().Resume(id, currentUser(c)); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

// SetAccountLimitHandler gives an account its own daily limit
func SetAccountLimitHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	var req struct {
		Limit *int `json:"limit" binding:"omitempty,min=0,max=10000000"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "limit must be a number, or null for the usual limit"})
		return
	}
	if err := service.NewLimitService().SetLimit(id, req.Limit, currentUser(c)); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
