package service

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/dhawalhost/leapmailr/message"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/provider"
	"github.com/dhawalhost/leapmailr/utils"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

const (
	purposeReset  = "reset_password"
	purposeVerify = "verify_email"
)

// ErrSystemMail means the server has no mailbox for account emails.
var ErrSystemMail = errors.New("account email is not configured on this server")

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

// systemMail reads SYSTEM_SMTP_URL, for example
// smtp://user:password@smtp.example.com:587 (or smtps:// for port 465).
func systemMail() (provider.Sender, string, error) {
	u, err := url.Parse(os.Getenv("SYSTEM_SMTP_URL"))
	from := os.Getenv("DEFAULT_SENDER_MAIL")
	if err != nil || u.Host == "" || from == "" {
		return nil, "", ErrSystemMail
	}
	cfg := provider.Config{Host: u.Hostname(), Port: 587, Username: u.User.Username(), UseTLS: u.Query().Get("tls") != "off"}
	cfg.Password, _ = u.User.Password()
	if u.Scheme == "smtps" {
		cfg.Port, cfg.UseSSL = 465, true
	}
	if p, err := strconv.Atoi(u.Port()); err == nil {
		cfg.Port = p
	}
	return provider.SMTP(cfg), from, nil
}

func appURL() string {
	if v := os.Getenv("APP_URL"); v != "" {
		return strings.TrimSuffix(v, "/")
	}
	return "http://localhost:3000"
}

func (s *AuthService) sendAccountEmail(user models.User, purpose, path, subject, intro, button string, life time.Duration) error {
	mailbox, from, err := systemMail()
	if err != nil {
		return err
	}
	token, err := generateRandomKey(32)
	if err != nil {
		return err
	}
	err = s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ? AND purpose = ?", user.ID, purpose).Delete(&models.AccountToken{}).Error; err != nil {
			return err
		}
		return tx.Create(&models.AccountToken{UserID: user.ID, Purpose: purpose, TokenHash: hashToken(token), ExpiresAt: time.Now().Add(life)}).Error
	})
	if err != nil {
		return err
	}
	// The token goes in the fragment, which browsers don't send to servers or log.
	link := appURL() + path + "#token=" + token
	return sendNotice(mailbox, from, user, notice{subject, intro, link, button, "If you didn't ask for this, you can ignore this email."})
}

// notice is a short email from LeapMailr to an account holder.
type notice struct{ subject, body, link, button, footer string }

func sendNotice(mailbox provider.Sender, from string, user models.User, n notice) error {
	r, err := message.Render(message.Content{Subject: "{{.subject}}",
		HTML: `<p>Hi {{.name}},</p><p>{{.body}}</p><p><a href="{{.link}}">{{.button}}</a></p><p>{{.footer}}</p>`,
		Text: "Hi {{.name}},\n\n{{.body}}\n\n{{.link}}\n\n{{.footer}}\n"},
		map[string]interface{}{"subject": n.subject, "name": user.FirstName, "body": n.body, "link": n.link, "button": n.button, "footer": n.footer})
	if err != nil {
		return err
	}
	msg, err := message.Build(message.Message{FromEmail: from, FromName: "LeapMailr", ToEmail: user.Email, Subject: r.Subject,
		HTML: r.HTML, Text: r.Text, MessageID: message.NewID(from)})
	if err != nil {
		return err
	}
	return mailbox.Send(context.Background(), provider.Envelope{From: from, To: user.Email, Data: msg})
}

// SendPasswordReset emails a reset link. It returns nil for unknown addresses
// so the caller can't tell which accounts exist.
func (s *AuthService) SendPasswordReset(email string) error {
	if _, _, err := systemMail(); err != nil {
		return err
	}
	var user models.User
	err := s.db.Where(queryEmailIsActive, email, true).First(&user).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	go func() { // answer in the same time whether or not the account exists
		if err := s.sendAccountEmail(user, purposeReset, "/reset-password", "Reset your LeapMailr password",
			"Use this link within one hour to choose a new password.", "Choose a new password", time.Hour); err != nil {
			zap.S().Errorf("password reset email failed: %v", err)
		}
	}()
	return nil
}

// SendVerification emails a verification link.
func (s *AuthService) SendVerification(user models.User) error {
	if user.EmailVerified {
		return nil
	}
	return s.sendAccountEmail(user, purposeVerify, "/verify-email", "Verify your email for LeapMailr",
		"Please confirm that this is your email address.", "Verify email", 48*time.Hour)
}

// useToken marks a token as used and returns its user. The update is a single
// statement, so a token can't be used twice at the same moment.
func useToken(tx *gorm.DB, token, purpose string) (*models.User, error) {
	now := time.Now()
	var t models.AccountToken
	res := tx.Raw(`UPDATE account_tokens SET used_at = ? WHERE token_hash = ? AND purpose = ? AND used_at IS NULL AND expires_at > ? RETURNING *`,
		now, hashToken(token), purpose, now).Scan(&t)
	if res.Error != nil {
		return nil, res.Error
	}
	if t.UserID == uuid.Nil {
		return nil, invalid("this link has expired or was already used")
	}
	var user models.User
	if err := tx.First(&user, "id = ? AND is_active", t.UserID).Error; err != nil {
		return nil, invalid("this link has expired or was already used")
	}
	return &user, nil
}

// VerifyEmail confirms an address.
func (s *AuthService) VerifyEmail(token string) error {
	return s.db.Transaction(func(tx *gorm.DB) error {
		user, err := useToken(tx, token, purposeVerify)
		if err != nil {
			return err
		}
		return tx.Model(user).Update("email_verified", true).Error
	})
}

// ResetPassword sets a new password and signs out every session. MFA stays on.
func (s *AuthService) ResetPassword(token, password, ip, agent string) error {
	if err := utils.ValidatePassword(password, utils.DefaultPasswordPolicy()); err != nil {
		return invalid("weak password: %v", err)
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	return s.db.Transaction(func(tx *gorm.DB) error {
		user, err := useToken(tx, token, purposeReset)
		if err != nil {
			return err
		}
		if !user.EmailVerified {
			// Someone else may have registered this address. Remove what would
			// still let them in or send them the owner's data.
			for _, sql := range []string{"UPDATE users SET google_sub = NULL WHERE id = ?", "UPDATE api_key_pairs SET is_active = false WHERE user_id = ?",
				"DELETE FROM drive_connections WHERE user_id = ?"} {
				if err := tx.Exec(sql, user.ID).Error; err != nil {
					return err
				}
			}
		}
		if err := tx.Model(user).Updates(map[string]interface{}{"password_hash": string(hash), "failed_login_attempts": 0,
			"locked_until": nil, "email_verified": true}).Error; err != nil {
			return err
		}
		if err := tx.Create(&models.PasswordHistory{UserID: user.ID, PasswordHash: string(hash)}).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.AuthToken{}).Where(queryUserID, user.ID).Update("is_revoked", true).Error; err != nil {
			return err
		}
		_ = NewAuditService().LogPasswordChange(user.ID, ip, agent)
		return nil
	})
}
