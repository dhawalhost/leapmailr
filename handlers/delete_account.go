package handlers

import (
	"net/http"

	"github.com/dhawalhost/leapmailr/service"
	"github.com/dhawalhost/leapmailr/utils"
	"github.com/gin-gonic/gin"
)

// GoogleConfirmHandler starts confirming a deletion with the linked Google account.
func GoogleConfirmHandler(c *gin.Context) {
	startGoogle(c, service.GoogleTrip{Purpose: service.GoogleConfirm})
}

// DeleteAccountHandler deletes the signed-in account and signs out.
func DeleteAccountHandler(c *gin.Context) {
	var proof service.DeleteProof
	if err := c.ShouldBindJSON(&proof); err != nil || (proof.Password == "" && proof.Ticket == "") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Enter your password, or confirm with Google"})
		return
	}
	proof.IP, proof.Agent = c.ClientIP(), c.Request.UserAgent()
	if err := service.NewAuthService().DeleteAccount(c.Request.Context(), currentUser(c).ID, proof); err != nil {
		respondError(c, err)
		return
	}
	utils.DeleteAuthCookies(c)
	c.Status(http.StatusNoContent)
}
