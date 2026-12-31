package forward

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/utils"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const lease = 2 * time.Minute // much longer than one attempt can take

// ErrGone means the message or its destination was deleted.
var ErrGone = errors.New("the message or its destination no longer exists")

// Store keeps the queue. Several servers can share one: Claim gives each
// message to a single worker.
type Store interface {
	// Claim leases up to n messages that are due, leaving out the given customers
	// and those whose sending is paused.
	Claim(n int, except []uuid.UUID) ([]models.Forward, error)
	// Open reads what to send and where, or returns ErrGone.
	Open(f models.Forward) (models.FormDestination, Target, Message, error)
	// Later returns a message to the queue without counting an attempt.
	Later(f models.Forward, delay time.Duration) error
	// Save records an attempt. Unless it was the last, there is another after delay.
	Save(f models.Forward, last bool, delay time.Duration) error
	Drop(f models.Forward) error
}

type postgresStore struct {
	db   *gorm.DB
	link string
}

// NewStore keeps the queue in Postgres. link is the address of the inbox.
func NewStore(db *gorm.DB, link string) Store { return postgresStore{db, link} }

func (s postgresStore) Claim(n int, except []uuid.UUID) ([]models.Forward, error) {
	var out []models.Forward
	now := time.Now()
	skip := ""
	args := []any{now.Add(lease), now, now}
	if len(except) > 0 {
		skip = "AND user_id NOT IN ?"
		args = append(args, except)
	}
	err := s.db.Raw(`UPDATE forwards SET locked_until = ? WHERE id IN (
		SELECT id FROM forwards WHERE run_at <= ? AND (locked_until IS NULL OR locked_until < ?)
		AND NOT EXISTS (SELECT 1 FROM users u WHERE u.id = user_id AND u.paused_at IS NOT NULL) `+skip+`
		ORDER BY run_at LIMIT ? FOR UPDATE SKIP LOCKED) RETURNING *`, append(args, n)...).Scan(&out).Error
	return out, err
}

func (s postgresStore) Open(f models.Forward) (d models.FormDestination, t Target, m Message, err error) {
	var sub models.FormSubmission
	var form models.Form
	if err = s.db.Take(&d, "id = ?", f.DestinationID).Error; err == nil {
		if err = s.db.Take(&sub, "id = ?", f.SubmissionID).Error; err == nil {
			err = s.db.Take(&form, "id = ?", sub.FormID).Error
		}
	}
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = ErrGone
	}
	if err != nil {
		return d, t, m, err
	}
	if t, err = OpenTarget(d); err != nil {
		return d, t, m, &Error{Reason: "its address can't be read any more. Remove it and add it again", Final: true}
	}
	m = Message{ID: sub.ID, FormID: form.ID, FormName: form.Name, Name: sub.Name, Email: sub.Email, ReceivedAt: sub.CreatedAt, Link: s.link}
	return d, t, m, json.Unmarshal(sub.Fields, &m.Fields)
}

// OpenTarget decrypts a stored destination.
func OpenTarget(d models.FormDestination) (Target, error) {
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return Target{}, err
	}
	t := Target{Kind: d.Kind}
	if t.Address, err = enc.Decrypt(d.Address); err != nil {
		return t, err
	}
	if d.Secret != "" {
		t.Secret, err = enc.Decrypt(d.Secret)
	}
	return t, err
}

func (s postgresStore) Later(f models.Forward, delay time.Duration) error {
	return s.db.Model(&f).Updates(map[string]any{"locked_until": nil, "run_at": time.Now().Add(delay)}).Error
}

func (s postgresStore) Save(f models.Forward, last bool, delay time.Duration) error {
	updates := map[string]any{"status": f.Status, "error": f.Error, "attempts": f.Attempts, "locked_until": nil, "run_at": nil}
	if !last {
		updates["run_at"] = time.Now().Add(delay)
	}
	return s.db.Model(&f).Updates(updates).Error
}

func (s postgresStore) Drop(f models.Forward) error {
	return s.db.Delete(&models.Forward{}, "id = ?", f.ID).Error
}
