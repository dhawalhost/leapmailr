package middleware

import (
	"net/http"
	"strings"

	"github.com/dhawalhost/leapmailr/service"
	"github.com/dhawalhost/leapmailr/utils"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// CSRFProtection validates CSRF tokens for state-changing operations (GAP-SEC-014)
func CSRFProtection() gin.HandlerFunc {
	csrfService := utils.GetCSRFService()

	return func(c *gin.Context) {
		// Early exit for requests that don't need CSRF protection
		if shouldSkipCSRF(c) {
			c.Next()
			return
		}

		// Extract and validate CSRF token
		csrfToken := c.GetHeader("X-CSRF-Token")
		if csrfToken == "" {
			abortWithCSRFError(c, "CSRF token missing")
			return
		}

		// Extract and parse user ID from cookie-based authentication.
		parsedUserID, err := extractAuthenticatedUserID(c)
		if err != nil {
			abortWithCSRFError(c, err.Error())
			return
		}

		// No user ID means there is no authenticated browser session to protect.
		if parsedUserID == uuid.Nil {
			c.Next()
			return
		}

		// Validate CSRF token
		if err := csrfService.ValidateToken(csrfToken, parsedUserID); err != nil {
			abortWithCSRFError(c, "Invalid or expired CSRF token")
			return
		}

		c.Next()
	}
}

// shouldSkipCSRF determines if CSRF protection should be skipped for the request
func shouldSkipCSRF(c *gin.Context) bool {
	// Skip for safe HTTP methods
	if isSafeMethod(c.Request.Method) {
		return true
	}

	// Skip for public endpoints
	if isPublicEndpoint(c.Request.URL.Path) {
		return true
	}

	// Skip for API clients that authenticate without browser cookies.
	if isNonBrowserAuth(c) {
		return true
	}

	// Enforce CSRF only for cookie-backed browser sessions.
	_, err := c.Cookie("access_token")
	return err != nil
}

// isSafeMethod checks if the HTTP method is safe (doesn't modify state)
func isSafeMethod(method string) bool {
	return method == "GET" || method == "HEAD" || method == "OPTIONS"
}

// isPublicEndpoint checks if the path is a public endpoint that doesn't need CSRF protection
func isPublicEndpoint(path string) bool {
	publicPaths := []string{
		"/api/v1/auth/login",
		"/api/v1/auth/register",
		"/api/v1/auth/refresh",
		"/api/v1/auth/forgot-password",
		"/api/v1/auth/reset-password",
		"/api/v1/auth/verify-email",
		"/api/v1/auth/google/mfa",
		"/api/v1/f/",
		"/api/v1/email/send-form",
		"/api/v1/unsubscribe/",
		"/api/v1/webhooks/",
		"/health",
		"/metrics",
	}

	for _, publicPath := range publicPaths {
		if strings.HasPrefix(path, publicPath) {
			return true
		}
	}
	return false
}

// isNonBrowserAuth checks if the request uses non-browser authentication (API keys, SDK)
func isNonBrowserAuth(c *gin.Context) bool {
	// API keys and SDK authentication don't need CSRF protection.
	if c.GetHeader("X-API-Key") != "" || c.GetHeader("X-Public-Key") != "" || c.GetHeader("X-Private-Key") != "" {
		return true
	}

	// JWT via Authorization header (not cookies) doesn't need CSRF protection.
	if c.GetHeader("Authorization") != "" {
		return true
	}

	return false
}

// extractAuthenticatedUserID validates the cookie-backed JWT and returns the user ID.
func extractAuthenticatedUserID(c *gin.Context) (uuid.UUID, error) {
	accessToken, err := c.Cookie("access_token")
	if err != nil || accessToken == "" {
		return uuid.Nil, nil
	}

	user, err := service.NewAuthService().ValidateJWT(accessToken)
	if err != nil {
		return uuid.Nil, &csrfError{message: "Invalid or expired session"}
	}

	return user.ID, nil
}

// csrfError represents a CSRF validation error
type csrfError struct {
	message string
}

func (e *csrfError) Error() string {
	return e.message
}

// abortWithCSRFError aborts the request with a CSRF error
func abortWithCSRFError(c *gin.Context, message string) {
	statusCode := http.StatusForbidden
	if strings.Contains(message, "format") || strings.Contains(message, "Invalid user ID") {
		statusCode = http.StatusInternalServerError
	}

	c.JSON(statusCode, gin.H{
		"error": message,
	})
	c.Abort()
}
