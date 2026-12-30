package handlers

import (
	"net/http"
	"unicode"
	"unicode/utf8"

	apperrors "github.com/dhawalhost/gokit/errors"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// currentUser returns the user set by AuthMiddleware. Only call it on routes
// behind that middleware.
func currentUser(c *gin.Context) *models.User {
	return c.MustGet("user").(*models.User)
}

func pathID(c *gin.Context, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(c.Param(name))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID"})
		return id, false
	}
	return id, true
}

// respondError answers with the status and message of an application error.
// Anything else is logged, and the caller only learns that it went wrong.
func respondError(c *gin.Context, err error) {
	if e, ok := apperrors.IsAppError(err); ok && e.HTTPStatus < http.StatusInternalServerError {
		c.JSON(e.HTTPStatus, gin.H{"error": sentence(e.Message), "code": e.Code})
		return
	}
	zap.L().Error("request failed", zap.String("method", c.Request.Method), zap.String("route", c.FullPath()),
		zap.String("correlation_id", c.GetString("correlation_id")), zap.Error(err))
	c.JSON(http.StatusInternalServerError, gin.H{"error": "Something went wrong. Please try again."})
}

func sentence(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}
