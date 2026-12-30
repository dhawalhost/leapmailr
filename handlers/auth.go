package handlers

import (
	"errors"
	"net/http"
	"strings"

	"github.com/dhawalhost/leapmailr/config"
	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/middleware"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/service"
	"github.com/dhawalhost/leapmailr/utils"
	"github.com/gin-gonic/gin"
	"go.uber.org/zap"
)

// Common error messages
const (
	errUserAgent          = "User-Agent"
	errCSRFTokenGenFailed = "Failed to generate CSRF token"
)

// RegisterHandler handles user registration
func RegisterHandler(c *gin.Context) {
	var req models.RegisterRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error":   "Invalid request data",
			"details": err.Error(),
		})
		return
	}

	authService := service.NewAuthService()
	response, err := authService.Register(req)
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{
			"error": err.Error(),
		})
		return
	}
	go func() {
		if err := authService.SendVerification(response.User); err != nil && !errors.Is(err, service.ErrSystemMail) {
			zap.S().Errorf("verification email failed: %v", err)
		}
	}()
	startSession(c, http.StatusCreated, response)
}

// startSession sets the session cookies and returns the tokens.
func startSession(c *gin.Context, status int, response *models.AuthResponse) {
	csrfToken, err := utils.GetCSRFService().GenerateToken(response.User.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": errCSRFTokenGenFailed})
		return
	}
	utils.SetAuthCookies(c, response.AccessToken, response.RefreshToken, csrfToken, config.GetConfig().EnvMode)
	c.JSON(status, gin.H{"status": "success", "data": gin.H{
		"user":          response.User,
		"access_token":  response.AccessToken,
		"refresh_token": response.RefreshToken,
		"expires_in":    response.ExpiresIn,
		"csrf_token":    csrfToken,
	}})
}

// LoginHandler handles user login (GAP-SEC-014: Cookie-based auth)
func LoginHandler(c *gin.Context) {
	var req models.LoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error":   "Invalid request data",
			"details": err.Error(),
		})
		return
	}

	// Extract IP address and user agent for audit logging (GAP-SEC-008)
	ipAddress := c.ClientIP()
	userAgent := c.GetHeader(errUserAgent)

	authService := service.NewAuthService()
	response, err := authService.Login(req, ipAddress, userAgent)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{
			"error": err.Error(),
		})
		return
	}

	// Check if MFA is required (empty tokens indicate MFA needed)
	if response.AccessToken == "" {
		c.JSON(http.StatusOK, gin.H{
			"status":      "mfa_required",
			"message":     "MFA verification required",
			"mfa_enabled": true,
		})
		return
	}

	startSession(c, http.StatusOK, response)
}

// LoginWithMFAHandler handles login with MFA code (GAP-SEC-001, GAP-SEC-014)
// POST /api/v1/auth/login-mfa
func LoginWithMFAHandler(c *gin.Context) {
	var req models.MFALoginRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error":   "Invalid request data",
			"details": err.Error(),
		})
		return
	}

	// Extract IP address and user agent for audit logging
	ipAddress := c.ClientIP()
	userAgent := c.GetHeader(errUserAgent)

	// Get encryption service
	encryption, err := utils.NewEncryptionService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"error": "Failed to initialize encryption service",
		})
		return
	}

	authService := service.NewAuthService()
	response, err := authService.LoginWithMFA(req.Email, req.Password, req.Code, ipAddress, userAgent, encryption)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{
			"error": err.Error(),
		})
		return
	}

	startSession(c, http.StatusOK, response)
}

// LoginWithBackupCodeHandler handles login with backup code instead of MFA (GAP-SEC-001)
// POST /api/v1/auth/login-backup-code
func LoginWithBackupCodeHandler(c *gin.Context) {
	var req models.MFABackupCodeRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error":   "Invalid request data",
			"details": err.Error(),
		})
		return
	}

	// Extract IP address and user agent for audit logging
	ipAddress := c.ClientIP()
	userAgent := c.GetHeader(errUserAgent)

	// Get encryption service
	encryption, err := utils.NewEncryptionService()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{
			"error": "Failed to initialize encryption service",
		})
		return
	}

	authService := service.NewAuthService()
	response, err := authService.LoginWithBackupCode(req.Email, req.Password, req.BackupCode, ipAddress, userAgent, encryption)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{
			"error": err.Error(),
		})
		return
	}

	startSession(c, http.StatusOK, response)
}

// RefreshTokenHandler handles token refresh (GAP-SEC-014: Cookie-based)
func RefreshTokenHandler(c *gin.Context) {
	// Try to get refresh token from cookie first
	refreshToken, err := c.Cookie("refresh_token")
	if err != nil || refreshToken == "" {
		// Fallback to JSON body for backward compatibility
		var req models.RefreshTokenRequest
		if err := c.ShouldBindJSON(&req); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{
				"error": "Refresh token required",
			})
			return
		}
		refreshToken = req.RefreshToken
	}

	authService := service.NewAuthService()
	response, err := authService.RefreshToken(models.RefreshTokenRequest{RefreshToken: refreshToken})
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{
			"error": err.Error(),
		})
		return
	}

	startSession(c, http.StatusOK, response)
}

// LogoutHandler handles user logout (GAP-SEC-014: Clear cookies and CSRF token)
func LogoutHandler(c *gin.Context) {
	if token := sessionToken(c); token != "" {
		if err := service.NewAuthService().Logout(token); err != nil {
			respondError(c, err)
			return
		}
	}

	// Clear authentication cookies
	utils.DeleteAuthCookies(c)

	c.JSON(http.StatusOK, gin.H{
		"status":  "success",
		"message": "Logged out successfully",
	})
}

// ProfileHandler returns the current user's profile
func ProfileHandler(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"status": "success", "data": currentUser(c)})
}

// sessionToken returns the session token from the Authorization header or cookie.
func sessionToken(c *gin.Context) string {
	if t, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer "); ok {
		return t
	}
	t, _ := c.Cookie("access_token")
	return t
}

func unauthorized(c *gin.Context, message string) {
	c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": message})
}

// AuthMiddleware accepts a session token, or a private API key sent as
// "Authorization: Bearer sk_live_...", X-API-Key or X-Private-Key.
func AuthMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		bearer, _ := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
		key := c.GetHeader("X-Private-Key")
		if key == "" {
			key = c.GetHeader("X-API-Key")
		}
		if strings.HasPrefix(bearer, "sk_") {
			key = bearer
		}

		var user *models.User
		if key != "" {
			var err error
			if user, err = userForKey(c, key); err != nil {
				unauthorized(c, "Invalid API key")
				return
			}
			if c.IsAborted() {
				return
			}
		} else {
			// Public keys are visible to anyone, so they never grant access.
			if c.GetHeader("X-Public-Key") != "" {
				unauthorized(c, "A public key can't call this API. Use your private key from a server, or a form for browser code.")
				return
			}
			token := sessionToken(c)
			if token == "" {
				unauthorized(c, "Missing authentication credentials")
				return
			}
			var err error
			if user, err = service.NewAuthService().ValidateJWT(token); err != nil {
				unauthorized(c, "Invalid or expired token")
				return
			}
			c.Set("auth_method", "session")
			if !middleware.Allow("user:"+user.ID.String(), 600) {
				c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "Too many requests. Please slow down."})
				return
			}
		}
		c.Set("user", user)
		c.Set("userID", user.ID.String())
		c.Next()
	}
}

func userForKey(c *gin.Context, key string) (*models.User, error) {
	c.Set("auth_method", "api_key")
	if !strings.HasPrefix(key, "sk_") {
		return service.NewAuthService().ValidateAPIKey(key) // account keys issued before key pairs
	}
	pair, err := service.ValidatePrivateKey(key, c.GetHeader("X-Public-Key"))
	if err != nil {
		return nil, err
	}
	var user models.User
	if err := database.GetDB().Where("id = ? AND is_active", pair.UserID).First(&user).Error; err != nil {
		return nil, err
	}
	sending := strings.HasPrefix(c.FullPath(), "/api/v1/email/send")
	if !service.KeyAllows(pair, "full") && (!sending || !service.KeyAllows(pair, "send")) {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "This API key can only send email"})
		return &user, nil
	}
	if !middleware.Allow("key:"+pair.ID.String(), pair.RateLimit) {
		c.AbortWithStatusJSON(http.StatusTooManyRequests, gin.H{"error": "API key rate limit exceeded"})
	}
	return &user, nil
}

// RequireSession blocks API keys from account settings, so a leaked key can't
// create more keys or change how the account is secured.
func RequireSession() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetString("auth_method") != "session" {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "Sign in to the dashboard to change this"})
			return
		}
		c.Next()
	}
}

// GetUserFromContext extracts user from gin context
func GetUserFromContext(c *gin.Context) (*models.User, error) {
	user, exists := c.Get("user")
	if !exists {
		return nil, gin.Error{Err: gin.Error{}, Type: gin.ErrorTypePublic}
	}

	userData, ok := user.(*models.User)
	if !ok {
		return nil, gin.Error{Err: gin.Error{}, Type: gin.ErrorTypePublic}
	}

	return userData, nil
}

// ChangePasswordHandler handles password change requests (GAP-SEC-002)
func ChangePasswordHandler(c *gin.Context) {
	// Get authenticated user
	user, err := GetUserFromContext(c)
	if err != nil {
		c.JSON(http.StatusUnauthorized, gin.H{
			"error": "Authentication required",
		})
		return
	}

	// Parse request
	var req struct {
		OldPassword string `json:"old_password" binding:"required"`
		NewPassword string `json:"new_password" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error":   "Invalid request data",
			"details": err.Error(),
		})
		return
	}

	// Get IP address and user agent
	ipAddress := c.ClientIP()
	userAgent := c.Request.UserAgent()

	// Change password
	authService := service.NewAuthService()
	if err := authService.ChangePassword(user.ID, req.OldPassword, req.NewPassword, ipAddress, userAgent); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": err.Error(),
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"status":  "success",
		"message": "Password changed successfully. Please login again with your new password.",
	})
}
