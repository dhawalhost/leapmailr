package database

import (
	"fmt"
	"time"

	"github.com/dhawalhost/leapmailr/utils"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

// appliedMigration records one-off data changes that have already run.
type appliedMigration struct {
	Name      string `gorm:"primaryKey"`
	AppliedAt time.Time
}

func (appliedMigration) TableName() string { return "applied_migrations" }

var dataMigrations = []struct{ name, sql string }{
	// Secrets that only need comparing are stored as hashes.
	{"hash_private_api_keys", `UPDATE api_key_pairs SET private_key = encode(sha256(private_key::bytea), 'hex') WHERE private_key LIKE 'sk\_%'`},
	{"hash_account_api_keys", `UPDATE users SET api_key = encode(sha256(api_key::bytea), 'hex') WHERE api_key <> ''`},
	{"clear_plaintext_sessions", `DELETE FROM auth_tokens`},
	{"webhook_tokens", `UPDATE email_services SET webhook_token = replace(gen_random_uuid()::text || gen_random_uuid()::text, '-', '') WHERE webhook_token IS NULL OR webhook_token = ''`},
	// These were marked as scheduled, but nothing ever sent them. Sending old
	// mail now would surprise people.
	{"fail_unsent_scheduled", `UPDATE email_logs SET status = 'failed', error_message = 'Never sent: scheduled before scheduled sending worked.'
		WHERE status IN ('scheduled', 'queued') AND NOT EXISTS (SELECT 1 FROM email_jobs j WHERE j.email_log_id = email_logs.id)`},
}

func runDataMigrations() error {
	return DB.Transaction(func(tx *gorm.DB) error {
		// Only one server migrates at a time.
		if err := tx.Exec("SELECT pg_advisory_xact_lock(727483)").Error; err != nil {
			return err
		}
		for _, m := range dataMigrations {
			var n int64
			if err := tx.Model(&appliedMigration{}).Where("name = ?", m.name).Count(&n).Error; err != nil {
				return err
			}
			if n > 0 {
				continue
			}
			if err := tx.Exec(m.sql).Error; err != nil {
				return fmt.Errorf("%s: %w", m.name, err)
			}
			if err := tx.Create(&appliedMigration{Name: m.name, AppliedAt: time.Now()}).Error; err != nil {
				return err
			}
		}
		return rotateEncryptionKey(tx)
	})
}

// rotateEncryptionKey re-encrypts stored values while ENCRYPTION_KEY_PREVIOUS is set.
func rotateEncryptionKey(tx *gorm.DB) error {
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return err
	}
	columns := [][2]string{{"email_services", "configuration"}, {"captcha_configs", "secret_key"},
		{"users", "private_key"}, {"users", "mfa_secret"}, {"users", "mfa_backup_codes"}, {"email_jobs", "payload"},
		{"drive_connections", "refresh_token"},
		{"form_destinations", "address"}, {"form_destinations", "secret"}}
	total := 0
	for _, c := range columns {
		table, column := c[0], c[1]
		read, write := column, "?"
		if table == "email_jobs" {
			read, write = "convert_from(payload, 'UTF8')", "convert_to(?, 'UTF8')"
		}
		var rows []struct{ ID, Value string }
		if err := tx.Raw(fmt.Sprintf("SELECT id, %s AS value FROM %s WHERE %s IS NOT NULL", read, table, column)).Scan(&rows).Error; err != nil {
			return err
		}
		for _, r := range rows {
			if !enc.NeedsRotation(r.Value) {
				continue
			}
			plain, err := enc.Decrypt(r.Value)
			if err != nil {
				return err
			}
			value, err := enc.Encrypt(plain)
			if err != nil {
				return err
			}
			if err := tx.Exec(fmt.Sprintf("UPDATE %s SET %s = %s WHERE id = ?", table, column, write), value, r.ID).Error; err != nil {
				return err
			}
			total++
		}
	}
	if total > 0 {
		zap.S().Infof("Re-encrypted %d values with the new ENCRYPTION_KEY. You can now remove ENCRYPTION_KEY_PREVIOUS.", total)
	}
	return nil
}
