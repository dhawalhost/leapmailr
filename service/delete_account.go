package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/dhawalhost/leapmailr/erasure"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/utils"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"golang.org/x/crypto/bcrypt"
)

const (
	purposeDelete = "delete_account"
	deleteTicket  = 10 * time.Minute
)

// ErrGoogleOther means someone confirmed with a Google account that isn't the linked one.
var ErrGoogleOther = errors.New("this is not the linked google account")

// DeleteProof shows that the owner is asking, not someone at an open laptop.
type DeleteProof struct {
	Password string `json:"password"` // or a Ticket from ConfirmWithGoogle
	Ticket   string `json:"ticket"`
	Code     string `json:"code"` // with two-step sign-in
	IP       string `json:"-"`
	Agent    string `json:"-"`
}

// ConfirmWithGoogle stands in for the password of people who sign in with Google.
func (s *AuthService) ConfirmWithGoogle(ctx context.Context, trip *GoogleTrip, code string) (ticket string, err error) {
	_, person, err := finishGoogle(ctx, trip, code)
	if err != nil {
		return "", err
	}
	var user models.User
	if err := s.db.First(&user, "id = ? AND is_active", trip.UserID).Error; err != nil {
		return "", err
	}
	if user.GoogleSub == nil || *user.GoogleSub != person.Sub {
		return "", ErrGoogleOther
	}
	if ticket, err = generateRandomKey(32); err != nil {
		return "", err
	}
	return ticket, s.db.Create(&models.AccountToken{UserID: user.ID, Purpose: purposeDelete, TokenHash: hashToken(ticket), ExpiresAt: time.Now().Add(deleteTicket)}).Error
}

// DeleteAccount removes an account and everything in it for good.
func (s *AuthService) DeleteAccount(ctx context.Context, userID uuid.UUID, p DeleteProof) error {
	var user models.User
	if err := s.db.First(&user, "id = ? AND is_active", userID).Error; err != nil {
		return err
	}
	if err := s.checkDeleteProof(&user, p); err != nil {
		return err
	}
	// Ends LeapMailr's access at Google. If Google doesn't answer, our copy of
	// the access is deleted all the same.
	disconnectAllGmail(ctx, s.db, user.ID)
	if err := NewDriveService().Disconnect(ctx, user.ID); err != nil && !errors.Is(err, ErrDriveOff) {
		zap.L().Warn("drive access was not ended before deleting an account", zap.Error(err))
	}
	if err := erasure.Account(s.db, user.ID, user.Email); err != nil {
		return fmt.Errorf("delete account %s: %w", user.ID, err)
	}
	zap.L().Info("account deleted", zap.Stringer("user", user.ID))
	go confirmDeletion(user)
	return nil
}

func (s *AuthService) checkDeleteProof(user *models.User, p DeleteProof) error {
	if err := s.checkAccountLockout(user, p.IP, p.Agent); err != nil {
		return invalid("%v", err)
	}
	// Wrong answers count towards the lockout, or they could be guessed.
	wrong := func(message string) error {
		if err := s.handleFailedLogin(user, time.Now(), p.IP, p.Agent); err != nil && err.Error() != errInvalidCredentials {
			return invalid("%v", err)
		}
		return invalid("%s", message)
	}
	if p.Ticket == "" && bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(p.Password)) != nil {
		return wrong("that password is not right")
	}
	if user.MFAEnabled {
		enc, err := utils.NewEncryptionService()
		if err != nil {
			return err
		}
		if ok, err := NewMFAService(enc).VerifyMFACode(user.ID.String(), p.Code); err != nil || !ok {
			return wrong("that code from your authenticator app did not work")
		}
	}
	if p.Ticket != "" {
		owner, err := useToken(s.db, p.Ticket, purposeDelete)
		if err != nil {
			return err
		}
		if owner.ID != user.ID {
			return invalid("this confirmation belongs to another account")
		}
	}
	return nil
}

// confirmDeletion tells the owner, in case it wasn't them.
func confirmDeletion(user models.User) {
	mailbox, from, err := systemMail()
	if err != nil || !user.EmailVerified {
		return
	}
	err = sendNotice(mailbox, from, user, notice{subject: "Your LeapMailr account was deleted",
		body: "Your account and everything in it have been deleted. Copies in our own backups are gone within 60 days. Backups in your Google Drive are yours and stay there.",
		link: appURL() + "/privacy#how-long-we-keep-data", button: "How long we keep data",
		footer: "If you didn't do this, reply to this email as soon as you can."})
	if err != nil {
		zap.L().Warn("deletion email was not sent", zap.Error(err))
	}
}
