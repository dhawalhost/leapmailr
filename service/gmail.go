package service

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/provider"
	"github.com/dhawalhost/leapmailr/utils"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// GmailEnabled reports whether someone can connect Gmail with a button. Google
// has to approve the server's app for that first. Until GMAIL_SENDING is on,
// only the people who run the server can, to try it and to show Google.
func GmailEnabled(u *models.User) bool {
	return GoogleEnabled() && (os.Getenv("GMAIL_SENDING") == "true" || IsAdmin(u))
}

type gmailLogin struct {
	Email        string `json:"email"`
	RefreshToken string `json:"refresh_token"`
}

func readGmail(svc models.EmailService) (login gmailLogin, err error) {
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return login, err
	}
	plain, err := enc.Decrypt(svc.Configuration)
	if err != nil {
		return login, err
	}
	return login, json.Unmarshal([]byte(plain), &login)
}

func gmailServices(db *gorm.DB, userID uuid.UUID) (out []models.EmailService, err error) {
	return out, db.Where("user_id = ? AND provider = ?", userID, provider.Gmail).Find(&out).Error
}

// ConnectGmail finishes the trip to Google and adds the mailbox as a provider.
// Connecting the same mailbox again repairs it.
func (s *EmailServiceManager) ConnectGmail(ctx context.Context, trip *GoogleTrip, code string) error {
	t, person, err := finishGoogle(ctx, trip, code)
	if err != nil {
		return err
	}
	if !strings.Contains(" "+t.Scope+" ", " "+gmailScope+" ") || t.RefreshToken == "" {
		return invalid("sending was not allowed")
	}
	if !person.ownsAddress() {
		return ErrGoogleUnverified
	}
	login := map[string]interface{}{"email": strings.ToLower(person.Email), "refresh_token": t.RefreshToken}
	existing, err := gmailServices(s.db, trip.UserID)
	if err != nil {
		return err
	}
	for _, svc := range existing {
		if old, err := readGmail(svc); err != nil || !strings.EqualFold(old.Email, person.Email) {
			continue
		}
		raw, err := json.Marshal(login)
		if err != nil {
			return err
		}
		enc, err := utils.NewEncryptionService()
		if err != nil {
			return err
		}
		stored, err := enc.Encrypt(string(raw))
		if err != nil {
			return err
		}
		if err := s.db.Model(&svc).Updates(map[string]any{"configuration": stored, "status": "active", "last_error": ""}).Error; err != nil {
			return err
		}
		NewAlertService().Resolve(svc.ID)
		wakeQueue()
		return nil
	}
	_, err = s.CreateEmailService(models.CreateEmailServiceRequest{ProjectID: trip.Project, Name: "Gmail", Provider: provider.Gmail, Configuration: login,
		FromEmail: strings.ToLower(person.Email), FromName: truncate(strings.TrimSpace(person.FirstName+" "+person.LastName), 255)}, trip.UserID)
	return err
}

func disconnectGmail(ctx context.Context, db *gorm.DB, svc models.EmailService) {
	if login, err := readGmail(svc); err == nil && svc.UserID != nil {
		endGoogle(ctx, db, *svc.UserID, login.Email, login.RefreshToken)
	}
}

func disconnectAllGmail(ctx context.Context, db *gorm.DB, userID uuid.UUID) {
	all, err := gmailServices(db, userID)
	if err != nil {
		zap.L().Warn("gmail access was not ended", zap.Error(err))
		return
	}
	for _, svc := range all {
		if err := db.Delete(&svc).Error; err != nil {
			zap.L().Warn("gmail access was not ended", zap.Error(err))
			continue
		}
		disconnectGmail(ctx, db, svc)
	}
}

// endGoogle tells Google to end LeapMailr's access, after our copy of it was
// deleted. Google ends everything that a person allowed at once, so this waits
// until nothing else here uses the same Google account.
func endGoogle(ctx context.Context, db *gorm.DB, userID uuid.UUID, email, refreshToken string) {
	googleTokensInUse.Delete(hashToken(refreshToken))
	var drives int64
	if err := db.Model(&models.DriveConnection{}).Where("user_id = ? AND LOWER(email) = LOWER(?)", userID, email).Count(&drives).Error; err != nil || drives > 0 {
		return
	}
	others, err := gmailServices(db, userID)
	if err != nil {
		return
	}
	for _, svc := range others {
		if login, err := readGmail(svc); err != nil || strings.EqualFold(login.Email, email) {
			return
		}
	}
	form := strings.NewReader(url.Values{"token": {refreshToken}}.Encode())
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, googleURL("oauth2.googleapis.com", "/revoke"), form)
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if res, err := googleHTTP.Do(req); err == nil {
		_ = res.Body.Close()
	}
}

type tokenInUse struct {
	access  string
	expires time.Time
}

var googleTokensInUse sync.Map // hash of the refresh token -> tokenInUse

// googleAccess returns an access token, and keeps it until shortly before it
// expires.
func googleAccess(ctx context.Context, refreshToken string) (string, error) {
	key := hashToken(refreshToken)
	if v, ok := googleTokensInUse.Load(key); ok && time.Now().Before(v.(tokenInUse).expires) {
		return v.(tokenInUse).access, nil
	}
	t, err := googleToken(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refreshToken}})
	if errors.Is(err, errGoogleRevoked) {
		return "", provider.ErrDisconnected
	}
	if err != nil {
		return "", err
	}
	if life := time.Duration(t.ExpiresIn)*time.Second - 5*time.Minute; life > 0 {
		googleTokensInUse.Store(key, tokenInUse{t.AccessToken, time.Now().Add(life)})
	}
	return t.AccessToken, nil
}
