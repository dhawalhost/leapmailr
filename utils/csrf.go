package utils

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/dhawalhost/leapmailr/config"
	"github.com/google/uuid"
)

const csrfLifetime = 24 * time.Hour

// CSRFService issues signed CSRF tokens. Nothing is stored, so tokens survive
// restarts and work across several servers.
type CSRFService struct{}

// ErrInvalidCSRFToken indicates an invalid or expired CSRF token
var ErrInvalidCSRFToken = errors.New("invalid or expired CSRF token")

// GetCSRFService returns the CSRF service
func GetCSRFService() *CSRFService { return &CSRFService{} }

func csrfSignature(userID uuid.UUID, expires string) string {
	m := hmac.New(sha256.New, []byte("csrf:"+config.GetConfig().JWTSecret))
	m.Write([]byte(userID.String() + "." + expires))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// GenerateToken creates a CSRF token for a user
func (s *CSRFService) GenerateToken(userID uuid.UUID) (string, error) {
	expires := strconv.FormatInt(time.Now().Add(csrfLifetime).Unix(), 10)
	return expires + "." + csrfSignature(userID, expires), nil
}

// ValidateToken validates a CSRF token for a user
func (s *CSRFService) ValidateToken(token string, userID uuid.UUID) error {
	expires, signature, _ := strings.Cut(token, ".")
	ts, err := strconv.ParseInt(expires, 10, 64)
	if err != nil || time.Now().Unix() > ts || !hmac.Equal([]byte(signature), []byte(csrfSignature(userID, expires))) {
		return ErrInvalidCSRFToken
	}
	return nil
}
