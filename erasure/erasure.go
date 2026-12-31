// Package erasure deletes everything that belongs to an account.
//
// A new table with account data needs a line in steps. The end-to-end test
// searches the whole database after a deletion, so it fails if one is missing.
package erasure

import (
	"fmt"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// steps run in this order, because rows that others point to must go last.
var steps = []struct{ table, where string }{
	// Emails and what is known about them
	{"email_jobs", "user_id = @user"},
	{"email_attempts", "email_log_id IN (SELECT id FROM email_logs WHERE user_id = @user)"},
	{"webhook_events", "email_log_id IN (SELECT id FROM email_logs WHERE user_id = @user)"},
	{"email_open_events", "tracking_id IN (" + trackings + ")"},
	{"email_click_events", "tracking_id IN (" + trackings + ")"},
	{"tracked_links", "tracking_pixel_id IN (SELECT t.tracking_pixel_id FROM email_trackings t JOIN email_logs e ON e.id = t.email_log_id WHERE e.user_id = @user)"},
	{"email_trackings", "email_log_id IN (SELECT id FROM email_logs WHERE user_id = @user)"},
	{"email_logs", "user_id = @user"},

	// Forms, people and settings
	{"forwards", "user_id = @user"},
	{"form_destinations", "user_id = @user"},
	{"submission_replies", "user_id = @user"},
	{"file_contents", "file_id IN (SELECT id FROM submission_files WHERE user_id = @user)"},
	{"submission_files", "user_id = @user"},
	{"form_submissions", "user_id = @user"},
	{"forms", "user_id = @user"},
	{"alerts", "user_id = @user"},
	{"contacts", "user_id = @user"},
	{"contact_lists", "user_id = @user"},
	{"suppressions", "user_id = @user"},
	{"captcha_configs", "user_id = @user"},
	{"auto_reply_logs", "user_id = @user"},
	{"auto_reply_configs", "user_id = @user"},
	{"template_revisions", "template_id IN (SELECT id FROM templates WHERE user_id = @user)"},
	{"templates", "user_id = @user"},
	{"email_services", "user_id = @user"},
	{"sender_domains", "user_id = @user"},
	{"projects", "user_id = @user"},

	// Ways in, and the record of using them
	{"api_key_usage_logs", "api_key_id IN (SELECT id FROM api_key_pairs WHERE user_id = @user)"},
	{"api_key_pairs", "user_id = @user"},
	{"api_keys", "user_id = @user"},
	{"auth_tokens", "user_id = @user"},
	{"account_tokens", "user_id = @user"},
	{"user_sessions", "user_id = @user"},
	{"password_histories", "user_id = @user"},
	{"drive_connections", "user_id = @user"},
	{"audit_logs", "user_id = @user OR (user_id IS NULL AND lower(details->>'email') = lower(@email))"},
	{"user_organizations", "user_id = @user OR organization_id IN (SELECT id FROM organizations WHERE owner_id = @user)"},
	{"organizations", "owner_id = @user"},
	{"users", "id = @user"},
}

// unlink lists where other people may point to a template that was shared.
var unlink = []struct{ table, column string }{
	{"templates", "cloned_from"},
	{"templates", "auto_reply_template_id"},
	{"email_logs", "template_id"},
}

const trackings = "SELECT t.id FROM email_trackings t JOIN email_logs e ON e.id = t.email_log_id WHERE e.user_id = @user"

// Account deletes one account completely, or nothing at all if a step fails.
func Account(db *gorm.DB, userID uuid.UUID, email string) error {
	args := map[string]any{"user": userID, "email": email}
	return db.Transaction(func(tx *gorm.DB) error {
		for _, u := range unlink {
			if err := tx.Exec("UPDATE "+u.table+" SET "+u.column+" = NULL WHERE "+u.column+" IN (SELECT id FROM templates WHERE user_id = @user)", args).Error; err != nil {
				return fmt.Errorf("unlink %s: %w", u.table, err)
			}
		}
		for _, s := range steps {
			if err := tx.Exec("DELETE FROM "+s.table+" WHERE "+s.where, args).Error; err != nil {
				return fmt.Errorf("delete %s: %w", s.table, err)
			}
		}
		return nil
	})
}

// Leftovers removes rows that a request or delivery saved just as its account
// was being deleted.
func Leftovers(db *gorm.DB) error {
	for _, table := range []string{"alerts", "contacts", "submission_replies", "submission_files", "form_submissions", "email_jobs", "forwards", "form_destinations", "sender_domains"} {
		if err := db.Exec("DELETE FROM " + table + " WHERE user_id NOT IN (SELECT id FROM users)").Error; err != nil {
			return fmt.Errorf("leftover %s: %w", table, err)
		}
	}
	return nil
}
