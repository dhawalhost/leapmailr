package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/utils"
)

const purposeGoogleMFA = "google_mfa"

var (
	// ErrGoogleExists means the address has an account that must be linked by its owner.
	ErrGoogleExists = errors.New("this address already has an account")
	// ErrGoogleUnverified means Google has not confirmed the person's address.
	ErrGoogleUnverified = errors.New("google has not verified this address")
	// ErrGoogleTaken means the Google account is linked to someone else.
	ErrGoogleTaken = errors.New("this google account is linked to another account")
)

// LoginWithGoogle signs someone in, creating their account the first time. If
// they use two-step sign-in it returns a ticket for LoginWithGoogleMFA instead.
func (s *AuthService) LoginWithGoogle(ctx context.Context, trip *GoogleTrip, code, ip, agent string) (res *models.AuthResponse, ticket string, err error) {
	_, person, err := finishGoogle(ctx, trip, code)
	if err != nil {
		return nil, "", err
	}
	user, err := s.googleUser(person)
	if err != nil {
		return nil, "", err
	}
	if err := s.checkAccountLockout(user, ip, agent); err != nil {
		return nil, "", invalid("%v", err)
	}
	if user.MFAEnabled {
		ticket, err := generateRandomKey(32)
		if err != nil {
			return nil, "", err
		}
		err = s.db.Create(&models.AccountToken{UserID: user.ID, Purpose: purposeGoogleMFA, TokenHash: hashToken(ticket), ExpiresAt: time.Now().Add(googleTripMax)}).Error
		return nil, ticket, err
	}
	res, err = s.handleSuccessfulLogin(user, time.Now(), ip, agent)
	return res, "", err
}

func (s *AuthService) googleUser(p *GooglePerson) (*models.User, error) {
	var user models.User
	err := s.db.Where("google_sub = ?", p.Sub).First(&user).Error
	if err == nil && !user.IsActive {
		return nil, invalid("this account is turned off")
	}
	if err == nil || !errors.Is(err, gorm.ErrRecordNotFound) {
		return &user, err
	}
	if !p.EmailVerified || utils.ValidateEmail(p.Email) != nil {
		return nil, ErrGoogleUnverified
	}

	err = s.db.Where("LOWER(email) = LOWER(?)", p.Email).First(&user).Error
	if err == nil {
		// Someone else may have registered this address first, or owned it before.
		// Link it only if both sides have proof that it is the same person.
		if !user.IsActive || !user.EmailVerified || user.GoogleSub != nil || !p.ownsAddress() {
			return nil, ErrGoogleExists
		}
		user.GoogleSub = &p.Sub
		return &user, s.db.Model(&user).Update("google_sub", p.Sub).Error
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	// Nobody knows this password. "Forgot password" sets a real one.
	random, err := generateRandomKey(32)
	if err != nil {
		return nil, err
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(random), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	user, err = s.createUser(models.User{Email: strings.ToLower(p.Email), PasswordHash: string(hash), EmailVerified: true, GoogleSub: &p.Sub,
		FirstName: nameOr(p.FirstName, "there"), LastName: nameOr(p.LastName, "")})
	return &user, err
}

// nameOr keeps names that could also be typed at sign-up.
func nameOr(name, fallback string) string {
	if name = strings.TrimSpace(name); utils.ValidateName(name) != nil {
		return fallback
	}
	return name
}

// LoginWithGoogleMFA finishes a Google sign-in with a code from the authenticator app or a backup code.
func (s *AuthService) LoginWithGoogleMFA(ticket, code string, backup bool, ip, agent string) (*models.AuthResponse, error) {
	var t models.AccountToken
	err := s.db.Where("token_hash = ? AND purpose = ? AND used_at IS NULL AND expires_at > ?", hashToken(ticket), purposeGoogleMFA, time.Now()).First(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, invalid("this sign-in has expired, please start again")
	}
	if err != nil {
		return nil, err
	}
	var user models.User
	if err := s.db.First(&user, "id = ? AND is_active", t.UserID).Error; err != nil {
		return nil, err
	}
	if err := s.checkAccountLockout(&user, ip, agent); err != nil {
		return nil, invalid("%v", err)
	}
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return nil, err
	}
	verify := NewMFAService(enc).VerifyMFACode
	if backup {
		verify = NewMFAService(enc).VerifyBackupCode
	}
	valid, err := verify(user.ID.String(), code)
	if err != nil || !valid {
		// Wrong codes count towards the lockout, or they could be guessed.
		if err := s.handleFailedLogin(&user, time.Now(), ip, agent); err.Error() != errInvalidCredentials {
			return nil, invalid("%v", err)
		}
		return nil, invalid("that code did not work")
	}
	if _, err := useToken(s.db, ticket, purposeGoogleMFA); err != nil {
		return nil, err
	}
	s.db.Model(&user).Updates(map[string]interface{}{"failed_login_attempts": 0, "locked_until": nil, "last_login_success": time.Now()})
	return s.generateAuthResponse(&user, ip, agent, "successful login with Google and MFA")
}

// LinkGoogle connects a Google account to the signed-in account.
func (s *AuthService) LinkGoogle(ctx context.Context, trip *GoogleTrip, code string) error {
	_, person, err := finishGoogle(ctx, trip, code)
	if err != nil {
		return err
	}
	var others int64
	if err := s.db.Model(&models.User{}).Where("google_sub = ? AND id <> ?", person.Sub, trip.UserID).Count(&others).Error; err != nil {
		return err
	}
	if others > 0 {
		return ErrGoogleTaken
	}
	return s.db.Model(&models.User{}).Where("id = ? AND is_active", trip.UserID).Update("google_sub", person.Sub).Error
}

// UnlinkGoogle stops the Google account from signing in.
func (s *AuthService) UnlinkGoogle(userID uuid.UUID) error {
	return s.db.Model(&models.User{}).Where("id = ?", userID).Update("google_sub", nil).Error
}
