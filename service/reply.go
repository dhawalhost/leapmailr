package service

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"os"
	"strings"
	"time"

	"github.com/dhawalhost/leapmailr/config"
	"github.com/dhawalhost/leapmailr/inbound"
	"github.com/dhawalhost/leapmailr/message"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	maxReplyLength = 20000
	maxReplies     = 500 // in one conversation
	maxReferences  = 10
)

// ReplyRow is one email of a conversation with the state of its delivery.
type ReplyRow struct {
	models.SubmissionReply
	EmailStatus string `json:"email_status"`
	EmailError  string `json:"email_error"`
}

func (s *FormService) submission(id, userID uuid.UUID) (*models.FormSubmission, error) {
	var sub models.FormSubmission
	err := s.db.Take(&sub, "id = ? AND user_id = ?", id, userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	return &sub, err
}

// Replies returns the conversation after a submission, oldest first.
func (s *FormService) Replies(id, userID uuid.UUID) ([]ReplyRow, error) {
	if _, err := s.submission(id, userID); err != nil {
		return nil, err
	}
	rows := []ReplyRow{}
	return rows, s.db.Table("submission_replies r").Joins("LEFT JOIN email_logs e ON e.id = r.email_log_id").
		Select("r.*, e.status AS email_status, e.error_message AS email_error").
		Where("r.submission_id = ?", id).Order("r.created_at, r.id").Scan(&rows).Error
}

// Reply emails an answer to the person who sent a submission.
func (s *FormService) Reply(id, userID uuid.UUID, body string) error {
	body = strings.TrimSpace(body)
	switch {
	case body == "":
		return invalid("write a reply first")
	case len([]rune(body)) > maxReplyLength:
		return invalid("a reply can have at most %d characters", maxReplyLength)
	}
	sub, err := s.submission(id, userID)
	if err != nil {
		return err
	}
	if sub.Email == "" {
		return invalid("this person didn't leave an email address")
	}
	blocked, why, err := NewSuppressionService().IsEmailSuppressed(sub.Email, userID)
	if err != nil {
		return err
	}
	if blocked {
		return invalid("%s is on your list of blocked addresses (%s)", sub.Email, why.Reason)
	}
	f, err := s.Get(sub.FormID, userID)
	if err != nil {
		return err
	}
	earlier, err := s.Replies(id, userID)
	if err != nil {
		return err
	}
	if len(earlier) >= maxReplies {
		return invalid("this conversation is too long. Continue it by email")
	}
	emails := NewEmailService()
	svc, err := emails.sendingService(f.ServiceID, f.ProjectID, userID)
	if err != nil {
		return err
	}

	replyTo := f.ToEmail
	if a := replyAddress(id); a != "" {
		replyTo = a
	}
	var references []string
	for _, r := range earlier {
		if r.MessageID != "" {
			references = append(references, r.MessageID)
		}
	}
	references = references[max(0, len(references)-maxReferences):]
	quote := lastWords(sub, earlier)
	email, err := emails.enqueue(draft{userID: userID, service: svc, asIs: true, subject: "Re: " + f.Name, toEmail: sub.Email, toName: sub.Name,
		template: models.Template{TextContent: body + "\n\n" + quotedText(quote), HTMLContent: replyHTML(body, quote)},
		replyTo:  replyTo, references: references, metadata: fmt.Sprintf(`{"submission_id": %q}`, id)})
	if err != nil {
		return err
	}
	err = s.db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&models.SubmissionReply{UserID: userID, SubmissionID: id, Email: sub.Email, Body: body, EmailLogID: &email.ID, MessageID: email.MessageID}).Error; err != nil {
			return err
		}
		now := time.Now()
		return tx.Model(sub).Updates(map[string]any{"replied_at": now, "read_at": gorm.Expr("COALESCE(read_at, ?)", now)}).Error
	})
	wakeQueue()
	return err
}

// lastWords returns what the visitor wrote most recently.
func lastWords(sub *models.FormSubmission, replies []ReplyRow) string {
	for i := len(replies) - 1; i >= 0; i-- {
		if replies[i].FromVisitor {
			return replies[i].Body
		}
	}
	fields := map[string]any{}
	if json.Unmarshal(sub.Fields, &fields) != nil {
		return ""
	}
	for _, k := range []string{"message", "comments", "comment", "question", "enquiry", "inquiry", "details", "body", "text"} {
		if v, _ := fields[k].(string); v != "" {
			return v
		}
	}
	longest := ""
	for _, v := range fields {
		if v, _ := v.(string); len(v) > len(longest) && v != sub.Email && v != sub.Name {
			longest = v
		}
	}
	return longest
}

func quotedText(s string) string {
	if s == "" {
		return ""
	}
	return "You wrote:\n> " + strings.ReplaceAll(s, "\n", "\n> ")
}

func replyHTML(body, quote string) string {
	lines := func(s string) string { return strings.ReplaceAll(html.EscapeString(s), "\n", "<br>\n") }
	out := `<div style="font-family:sans-serif;font-size:15px;line-height:1.5">` + lines(body) + "</div>"
	if quote != "" {
		out += `<div class="gmail_quote" style="font-family:sans-serif;font-size:14px;line-height:1.5;color:#666;margin-top:24px">You wrote:` +
			`<blockquote style="margin:8px 0 0;padding-left:12px;border-left:2px solid #ccc">` + lines(quote) + "</blockquote></div>"
	}
	return out
}

// ---- answers ----

// replyAddress is where a visitor's answer goes, so that it is added to the
// conversation. It is signed, so nobody can write into someone else's. It is
// empty when the server doesn't receive email.
func replyAddress(id uuid.UUID) string {
	if !ReceivesEmail() {
		return ""
	}
	return "reply+" + hex.EncodeToString(append(id[:], replySignature(id)...)) + "@" + os.Getenv("INBOUND_DOMAIN")
}

// ReceivesEmail reports whether answers come back to the inbox.
func ReceivesEmail() bool {
	return os.Getenv("INBOUND_DOMAIN") != "" && os.Getenv("INBOUND_SECRET") != ""
}

func replySignature(id uuid.UUID) []byte {
	m := hmac.New(sha256.New, []byte("reply:"+config.GetConfig().JWTSecret))
	m.Write(id[:])
	return m.Sum(nil)[:12]
}

func conversationOf(address string) (uuid.UUID, bool) {
	local, _, _ := strings.Cut(strings.ToLower(address), "@")
	token, ok := strings.CutPrefix(strings.Trim(local, "< "), "reply+")
	raw, err := hex.DecodeString(token)
	if !ok || err != nil || len(raw) != 28 {
		return uuid.Nil, false
	}
	id, _ := uuid.FromBytes(raw[:16])
	return id, hmac.Equal(raw[16:], replySignature(id))
}

// Receive adds an email to the conversation it was sent to. Emails that belong
// to none are ErrNotFound. Automatic answers and repeats are ignored.
func (s *FormService) Receive(to string, raw []byte) error {
	id, ok := conversationOf(to)
	if !ok {
		return ErrNotFound
	}
	e, err := inbound.Parse(raw)
	if err != nil {
		return invalid("the email can't be read: %v", err)
	}
	if e.Automatic {
		return nil
	}
	if e.Text == "" && e.Attachments == 0 {
		return nil
	}
	if e.MessageID == "" {
		e.MessageID = message.NewID(e.From) // it can't be recognised if it comes again
	}
	var sub models.FormSubmission
	if err := s.db.Take(&sub, "id = ?", id).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		return ErrNotFound // deleted since
	} else if err != nil {
		return err
	}
	var n int64
	if err := s.db.Model(&models.SubmissionReply{}).Where("submission_id = ?", id).Count(&n).Error; err != nil {
		return err
	}
	if n >= maxReplies {
		return ErrNotFound
	}
	reply := models.SubmissionReply{UserID: sub.UserID, SubmissionID: id, FromVisitor: true, Email: truncate(e.From, 255),
		Body: truncate(e.Text, maxReplyLength), Attachments: e.Attachments, MessageID: truncate(e.MessageID, 500)}
	isNew := false
	err = s.db.Transaction(func(tx *gorm.DB) error {
		res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&reply)
		if isNew = res.RowsAffected == 1; res.Error != nil || !isNew {
			return res.Error
		}
		return tx.Model(&sub).Updates(map[string]any{"read_at": nil, "answered_at": time.Now()}).Error
	})
	if err == nil && isNew && sub.SpamAt == nil {
		s.tellOwner(sub, reply)
	}
	return err
}

// tellOwner emails an answer to the form's owner. The inbox has it already, so
// a problem here isn't one for the visitor.
func (s *FormService) tellOwner(sub models.FormSubmission, r models.SubmissionReply) {
	f, err := s.Get(sub.FormID, sub.UserID)
	if err != nil {
		return
	}
	emails := NewEmailService()
	svc, err := emails.sendingService(f.ServiceID, f.ProjectID, f.UserID)
	if err == nil {
		who := firstNonEmpty(sub.Name, r.Email)
		body := r.Body
		if r.Attachments > 0 {
			body += "\n\n(Files in this email were not kept.)"
		}
		text := who + " answered:\n\n" + body + "\n\nReply in your inbox: " + inboxLink()
		_, err = emails.enqueue(draft{userID: f.UserID, service: svc, asIs: true, subject: who + " answered (" + f.Name + ")", toEmail: f.ToEmail,
			template: models.Template{TextContent: text}, replyTo: r.Email, metadata: fmt.Sprintf(`{"form_id": %q}`, f.ID)})
	}
	if err != nil && IsInvalid(err) {
		NewAlertService().Raise(formAlert(f.UserID, f.ID, f.Name, err.Error()))
	}
	wakeQueue()
}
