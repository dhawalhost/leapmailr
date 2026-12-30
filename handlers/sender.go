package handlers

import (
	"net/http"

	"github.com/dhawalhost/leapmailr/middleware"
	"github.com/dhawalhost/leapmailr/service"
	"github.com/gin-gonic/gin"
)

// ListSenderDomainsHandler returns the domains the account can send from
func ListSenderDomainsHandler(c *gin.Context) {
	domains, err := service.NewSenderService().List(currentUser(c).ID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"domains": domains})
}

// AddSenderDomainHandler returns the DNS record that proves a domain
func AddSenderDomainHandler(c *gin.Context) {
	var req struct {
		Domain string `json:"domain" binding:"required,max=320"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "domain is required"})
		return
	}
	domain, err := service.NewSenderService().Add(req.Domain, currentUser(c).ID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusCreated, gin.H{"domain": domain})
}

// CheckSenderDomainHandler looks for the DNS record now
func CheckSenderDomainHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	user := currentUser(c)
	if !middleware.Allow("check-domain:"+user.ID.String(), 20) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "Too many checks. Please try again in a minute."})
		return
	}
	domain, err := service.NewSenderService().Check(c.Request.Context(), id, user.ID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"domain": domain})
}

// RemoveSenderDomainHandler stops sending from a domain
func RemoveSenderDomainHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	if err := service.NewSenderService().Remove(id, currentUser(c).ID); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}
