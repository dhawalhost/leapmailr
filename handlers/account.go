package handlers

import (
	"errors"
	"net/http"

	"github.com/dhawalhost/leapmailr/service"
	"github.com/gin-gonic/gin"
)

func accountMailError(c *gin.Context, err error) {
	if errors.Is(err, service.ErrSystemMail) {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "This server isn't set up to send account emails. Ask its administrator to set SYSTEM_SMTP_URL."})
		return
	}
	respondError(c, err)
}

// ForgotPasswordHandler emails a password reset link
func ForgotPasswordHandler(c *gin.Context) {
	var req struct {
		Email string `json:"email" binding:"required,email"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Enter a valid email address"})
		return
	}
	if err := service.NewAuthService().SendPasswordReset(req.Email); err != nil {
		accountMailError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success", "message": "If that account exists, a reset link is on its way."})
}

// ResetPasswordHandler sets a new password from a reset link
func ResetPasswordHandler(c *gin.Context) {
	var req struct {
		Token    string `json:"token" binding:"required"`
		Password string `json:"password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "token and password are required"})
		return
	}
	if err := service.NewAuthService().ResetPassword(req.Token, req.Password, c.ClientIP(), c.Request.UserAgent()); err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success", "message": "Password changed. You can sign in now."})
}

// VerifyEmailHandler confirms an email address
func VerifyEmailHandler(c *gin.Context) {
	var req struct {
		Token string `json:"token" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "token is required"})
		return
	}
	if err := service.NewAuthService().VerifyEmail(req.Token); err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success", "message": "Email verified"})
}

// ResendVerificationHandler sends a new verification link
func ResendVerificationHandler(c *gin.Context) {
	if err := service.NewAuthService().SendVerification(*currentUser(c)); err != nil {
		accountMailError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success"})
}
