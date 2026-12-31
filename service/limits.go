package service

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	apperrors "github.com/dhawalhost/gokit/errors"
	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// New accounts can send a little, and more once their emails have gone out
// without trouble on several days.
var limitSteps = []struct {
	days  int // days with email sent, not counting today
	sent  int
	limit int
}{
	{14, 5000, 10000},
	{7, 1000, 2500},
	{3, 100, 500},
	{0, 0, 100},
}

const (
	trialWindow    = 7 * 24 * time.Hour
	minSentToJudge = 50
	maxBounceRate  = 0.10 // of emails sent
	maxComplaints  = 0.003
	minComplaints  = 3
	staleAfter     = 24 * time.Hour
	limitCacheTime = 10 * time.Minute
)

// limitsOn is for servers that strangers can sign up to. Someone who runs
// LeapMailr for themselves doesn't need limits.
func limitsOn() bool { return os.Getenv("SENDING_LIMITS") == "true" }

// overLimit is shown to the customer and answers with "too many requests".
func overLimit(format string, args ...any) error {
	return apperrors.New(http.StatusTooManyRequests, codeInvalid, fmt.Sprintf(format, args...))
}

// Allowance is what an account may send now.
type Allowance struct {
	Limit        int    `json:"limit"` // emails in 24 hours, 0 for no limit
	Used         int    `json:"used"`
	Paused       bool   `json:"paused"`
	PausedReason string `json:"paused_reason,omitempty"`
}

// LimitService decides how much each account may send, and stops accounts
// whose emails bounce or get reported as spam.
type LimitService struct{ db *gorm.DB }

// NewLimitService creates a limit service
func NewLimitService() *LimitService { return &LimitService{db: database.GetDB()} }

type cachedLimit struct {
	limit   int
	expires time.Time
}

var earnedLimits sync.Map // user ID -> cachedLimit

// earned returns the limit that an account's history has earned.
func (s *LimitService) earned(userID uuid.UUID) (int, error) {
	if c, ok := earnedLimits.Load(userID); ok && time.Now().Before(c.(cachedLimit).expires) {
		return c.(cachedLimit).limit, nil
	}
	var h struct{ Days, Sent int }
	err := s.db.Raw(`SELECT COUNT(DISTINCT sent_at::date) AS days, COUNT(*) AS sent FROM email_logs
		WHERE user_id = ? AND sent_at < date_trunc('day', now()) AND status <> 'bounced'`, userID).Scan(&h).Error
	if err != nil {
		return 0, err
	}
	for _, step := range limitSteps {
		if h.Days >= step.days && h.Sent >= step.sent {
			earnedLimits.Store(userID, cachedLimit{step.limit, time.Now().Add(limitCacheTime)})
			return step.limit, nil
		}
	}
	return limitSteps[len(limitSteps)-1].limit, nil
}

// Allowance returns an account's limit and how much of it is used.
func (s *LimitService) Allowance(userID uuid.UUID) (a Allowance, err error) {
	var u models.User
	if err = s.db.Select("id", "paused_at", "paused_reason", "daily_limit").Take(&u, "id = ?", userID).Error; err != nil {
		return a, err
	}
	a.Paused, a.PausedReason = u.PausedAt != nil, u.PausedReason
	switch {
	case u.DailyLimit != nil:
		a.Limit = *u.DailyLimit
	case limitsOn():
		if a.Limit, err = s.earned(userID); err != nil {
			return a, err
		}
	}
	if a.Limit > 0 {
		var used int64
		err = s.db.Model(&models.EmailLog{}).Where("user_id = ? AND created_at > ?", userID, time.Now().Add(-24*time.Hour)).Count(&used).Error
		a.Used = int(used)
	}
	return a, err
}

// Check refuses n more emails if the account is paused or over its limit.
// Emails queued at the same moment can go slightly over, which is fine.
func (s *LimitService) Check(userID uuid.UUID, n int) error {
	a, err := s.Allowance(userID)
	if err != nil {
		return err
	}
	if a.Paused {
		return apperrors.New(http.StatusForbidden, codeInvalid, "sending from this account is paused. "+a.PausedReason)
	}
	if left := max(0, a.Limit-a.Used); a.Limit > 0 && n > left {
		if n == 1 {
			return overLimit("this account has sent its %d emails for the last 24 hours. The limit goes up by itself as your emails arrive without problems", a.Limit)
		}
		return overLimit("this account can send %d more emails in the next 24 hours, and this is %d", left, n)
	}
	return nil
}

// judge pauses an account when too many of its recent emails bounced or were
// reported as spam. Providers close accounts for the same reasons.
func (s *LimitService) judge(userID uuid.UUID) {
	if !limitsOn() {
		return
	}
	var u models.User
	if err := s.db.Take(&u, "id = ?", userID).Error; err != nil || u.PausedAt != nil {
		return
	}
	since := time.Now().Add(-trialWindow)
	if u.ResumedAt != nil && u.ResumedAt.After(since) {
		since = *u.ResumedAt // a person looked at what happened before
	}
	var c struct{ Sent, Bounced, Complained int }
	err := s.db.Raw(`SELECT COUNT(*) AS sent, COUNT(*) FILTER (WHERE status = 'bounced') AS bounced, COUNT(complained_at) AS complained
		FROM email_logs WHERE user_id = ? AND sent_at > ?`, userID, since).Scan(&c).Error
	if err != nil {
		zap.L().Error("could not judge an account", zap.Stringer("user", userID), zap.Error(err))
		return
	}
	reason := ""
	switch {
	case c.Sent < minSentToJudge:
	case float64(c.Bounced) > maxBounceRate*float64(c.Sent):
		reason = fmt.Sprintf("%d of the last %d emails went to addresses that don't work.", c.Bounced, c.Sent)
	case c.Complained >= minComplaints && float64(c.Complained) > maxComplaints*float64(c.Sent):
		reason = fmt.Sprintf("%d people reported emails as spam, out of the last %d sent.", c.Complained, c.Sent)
	}
	if reason == "" {
		return
	}
	if err := s.pause(u, reason); err != nil {
		zap.L().Error("account was not paused", zap.Stringer("user", userID), zap.Error(err))
		return
	}
	go tellAdmins("Sending is paused for "+u.Email, "LeapMailr paused this account by itself. Reason: "+reason)
}

func (s *LimitService) pause(u models.User, reason string) error {
	res := s.db.Model(&models.User{}).Where("id = ? AND paused_at IS NULL", u.ID).Updates(map[string]any{"paused_at": time.Now(), "paused_reason": reason})
	if res.Error != nil || res.RowsAffected == 0 {
		return res.Error
	}
	help := "Emails that were waiting are kept."
	if contact := os.Getenv("CONTACT_MAIL"); contact != "" {
		help += " Write to " + contact + " to have it looked at."
	}
	NewAlertService().Raise(models.Alert{UserID: u.ID, Kind: models.AlertAccount, TargetID: u.ID, Title: "Sending is paused", Message: reason + " " + help})
	return nil
}

// tellAdmins emails the people who run this server.
func tellAdmins(subject, body string) {
	mailbox, from, err := systemMail()
	if err != nil {
		return
	}
	for address := range admins() {
		if err := sendNotice(mailbox, from, models.User{Email: address}, notice{subject: subject, body: body,
			link: appURL() + "/dashboard/accounts", button: "See the account", footer: "You get this because you run this LeapMailr server."}); err != nil {
			zap.L().Warn("an admin was not told", zap.Error(err))
		}
	}
}

func admins() map[string]bool {
	out := map[string]bool{}
	for _, a := range strings.Split(os.Getenv("ADMIN_EMAILS"), ",") {
		if a = strings.ToLower(strings.TrimSpace(a)); a != "" {
			out[a] = true
		}
	}
	return out
}

// IsAdmin reports whether someone runs this server. An address only counts once
// it is verified, or anyone could sign up with it.
func IsAdmin(u *models.User) bool { return u.EmailVerified && admins()[strings.ToLower(u.Email)] }

// AccountRow is what an admin sees of an account. It holds no email content.
type AccountRow struct {
	ID           uuid.UUID  `json:"id"`
	Email        string     `json:"email"`
	Name         string     `json:"name"`
	Verified     bool       `json:"verified"`
	CreatedAt    time.Time  `json:"created_at"`
	LastSignIn   *time.Time `json:"last_sign_in"`
	PausedAt     *time.Time `json:"paused_at"`
	PausedReason string     `json:"paused_reason"`
	DailyLimit   *int       `json:"daily_limit"` // set by an admin
	Sent         int        `json:"sent"`        // these three are for the last 7 days
	Bounced      int        `json:"bounced"`
	Complained   int        `json:"complained"`

	Limit int `json:"limit" gorm:"-"` // what applies now, 0 for none
}

// Accounts lists the server's accounts, the busiest first.
func (s *LimitService) Accounts(search string, paused bool, limit, offset int) (rows []AccountRow, total int64, err error) {
	q := s.db.Table("users u")
	if search = strings.TrimSpace(search); search != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(search)) + "%"
		q = q.Where("LOWER(u.email) LIKE ? OR LOWER(u.first_name || ' ' || u.last_name) LIKE ?", like, like)
	}
	if paused {
		q = q.Where("u.paused_at IS NOT NULL")
	}
	if err = q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	rows = []AccountRow{}
	err = q.Select(`u.id, u.email, TRIM(u.first_name || ' ' || u.last_name) AS name, u.email_verified AS verified, u.created_at,
		u.last_login_success AS last_sign_in, u.paused_at, u.paused_reason, u.daily_limit, c.sent, c.bounced, c.complained`).
		Joins(`CROSS JOIN LATERAL (SELECT COUNT(sent_at) AS sent, COUNT(*) FILTER (WHERE status = 'bounced') AS bounced, COUNT(complained_at) AS complained
			FROM email_logs e WHERE e.user_id = u.id AND e.sent_at > ?) c`, time.Now().Add(-trialWindow)).
		Order("(u.paused_at IS NOT NULL) DESC, c.sent DESC, u.created_at DESC").Limit(limit).Offset(offset).Scan(&rows).Error
	if err != nil {
		return nil, 0, err
	}
	for i := range rows {
		if rows[i].DailyLimit != nil {
			rows[i].Limit = *rows[i].DailyLimit
		} else if limitsOn() {
			if rows[i].Limit, err = s.earned(rows[i].ID); err != nil {
				return nil, 0, err
			}
		}
	}
	return rows, total, nil
}

func (s *LimitService) account(id uuid.UUID) (u models.User, err error) {
	err = s.db.Take(&u, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = ErrNotFound
	}
	return u, err
}

// Pause stops an account from sending. It can still sign in, read its data,
// export it and delete the account.
func (s *LimitService) Pause(id uuid.UUID, reason string, admin *models.User) error {
	u, err := s.account(id)
	if err != nil {
		return err
	}
	if IsAdmin(&u) {
		return invalid("an account that runs this server can't be paused")
	}
	if err := s.pause(u, strings.TrimSuffix(strings.TrimSpace(reason), ".")+"."); err != nil {
		return err
	}
	s.note(admin, id, "ACCOUNT_PAUSED", reason)
	return nil
}

// Resume lets an account send again. Emails that should have gone out more than
// a day ago are canceled, because old news confuses people.
func (s *LimitService) Resume(id uuid.UUID, admin *models.User) error {
	if _, err := s.account(id); err != nil {
		return err
	}
	err := s.db.Transaction(func(tx *gorm.DB) error {
		var stale []uuid.UUID
		if err := tx.Raw("DELETE FROM email_jobs WHERE user_id = ? AND run_at < ? AND EXISTS (SELECT 1 FROM users WHERE id = ? AND paused_at IS NOT NULL) RETURNING email_log_id",
			id, time.Now().Add(-staleAfter), id).Scan(&stale).Error; err != nil {
			return err
		}
		if len(stale) > 0 {
			if err := tx.Model(&models.EmailLog{}).Where("id IN ?", stale).
				Updates(map[string]any{"status": models.StatusCanceled, "error_message": "Sending was paused for more than a day"}).Error; err != nil {
				return err
			}
		}
		return tx.Model(&models.User{}).Where("id = ? AND paused_at IS NOT NULL", id).
			Updates(map[string]any{"paused_at": nil, "paused_reason": "", "resumed_at": time.Now()}).Error
	})
	if err != nil {
		return err
	}
	NewAlertService().Resolve(id)
	s.note(admin, id, "ACCOUNT_RESUMED", "")
	wakeQueue()
	wakeForwards()
	return nil
}

// SetLimit gives an account its own limit: 0 for none, nil for the usual one.
func (s *LimitService) SetLimit(id uuid.UUID, limit *int, admin *models.User) error {
	if _, err := s.account(id); err != nil {
		return err
	}
	if err := s.db.Model(&models.User{}).Where("id = ?", id).Update("daily_limit", limit).Error; err != nil {
		return err
	}
	text := "usual"
	if limit != nil {
		text = fmt.Sprint(*limit)
	}
	s.note(admin, id, "ACCOUNT_LIMIT_CHANGED", text)
	return nil
}

func (s *LimitService) note(admin *models.User, id uuid.UUID, action, reason string) {
	if err := NewAuditService().LogEvent(&AuditEventParams{UserID: &admin.ID, Action: action, Resource: "account", ResourceID: &id, Status: "success",
		Details: &AuditEventDetails{Reason: reason}}); err != nil {
		zap.L().Error("audit entry was not saved", zap.String("action", action), zap.Error(err))
	}
}
