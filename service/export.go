package service

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/utils"
)

const (
	exportVersion = 1
	sealPrefix    = "backup-login:"
)

// Export is one customer's setup: enough to bring back what they deleted. It
// has no contacts, sent emails or API keys.
type Export struct {
	Version     int                      `json:"version"`
	CreatedAt   time.Time                `json:"created_at"`
	Projects    []models.Project         `json:"projects"`
	Providers   []sealedProvider         `json:"providers"`
	Captchas    []sealedCaptcha          `json:"captchas"`
	Templates   []models.Template        `json:"templates"`
	Forms       []models.Form            `json:"forms"`
	AutoReplies []models.AutoReplyConfig `json:"auto_replies"`

	Destinations []sealedDestination `json:"destinations"`
}

// Logins stay encrypted with this server's key, so a stolen file does not
// reveal them. They can only be restored here, into the same account.
type sealedProvider struct {
	models.EmailService
	Login        string `json:"login"`
	WebhookToken string `json:"webhook"`
}

type sealedCaptcha struct {
	models.CaptchaConfig
	Secret string `json:"secret"`
}

type sealedDestination struct {
	models.FormDestination
	Address string `json:"address"`
	Secret  string `json:"secret"`
}

type sealed struct {
	UserID uuid.UUID `json:"user_id"`
	Value  string    `json:"value"`
}

func seal(enc *utils.EncryptionService, userID uuid.UUID, value string) (string, error) {
	raw, err := json.Marshal(sealed{userID, value})
	if err != nil {
		return "", err
	}
	return enc.Encrypt(sealPrefix + string(raw))
}

// unseal returns "" for values that belong to another account or server.
func unseal(enc *utils.EncryptionService, userID uuid.UUID, value string) string {
	plain, err := enc.Decrypt(value)
	raw, ok := strings.CutPrefix(plain, sealPrefix)
	var s sealed
	if err != nil || !ok || json.Unmarshal([]byte(raw), &s) != nil || s.UserID != userID {
		return ""
	}
	return s.Value
}

// exportUser collects what the user owns.
func exportUser(db *gorm.DB, userID uuid.UUID) (*Export, error) {
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return nil, err
	}
	e := &Export{Version: exportVersion, CreatedAt: time.Now().UTC()}
	var providers []models.EmailService
	var captchas []models.CaptchaConfig
	var destinations []models.FormDestination
	// One snapshot, so a template and the form that uses it always match.
	err = db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("SET TRANSACTION ISOLATION LEVEL REPEATABLE READ READ ONLY").Error; err != nil {
			return err
		}
		for _, list := range []any{&e.Projects, &providers, &captchas, &e.Templates, &e.Forms, &e.AutoReplies, &destinations} {
			if err := tx.Where(queryUserID, userID).Order("created_at").Find(list).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, p := range providers {
		s := sealedProvider{EmailService: p}
		if s.Login, err = seal(enc, userID, p.Configuration); err != nil {
			return nil, err
		}
		if s.WebhookToken, err = seal(enc, userID, p.WebhookToken); err != nil {
			return nil, err
		}
		e.Providers = append(e.Providers, s)
	}
	for _, c := range captchas {
		s := sealedCaptcha{CaptchaConfig: c}
		if s.Secret, err = seal(enc, userID, c.SecretKey); err != nil {
			return nil, err
		}
		e.Captchas = append(e.Captchas, s)
	}
	for _, d := range destinations {
		s := sealedDestination{FormDestination: d}
		if s.Address, err = seal(enc, userID, d.Address); err != nil {
			return nil, err
		}
		if s.Secret, err = seal(enc, userID, d.Secret); err != nil {
			return nil, err
		}
		e.Destinations = append(e.Destinations, s)
	}
	return e, nil
}

// Restored counts what a restore brought back.
type Restored struct {
	Projects    int64 `json:"projects"`
	Providers   int64 `json:"providers"`
	Captchas    int64 `json:"captchas"`
	Templates   int64 `json:"templates"`
	Forms       int64 `json:"forms"`
	AutoReplies int64 `json:"auto_replies"`
	NeedLogin   int64 `json:"need_login"` // providers whose login could not be read
}

// restoreUser brings back items that are gone and leaves everything that still
// exists as it is. Items keep their IDs, so code and website forms that use
// them work again. The file comes from the customer's Drive, so nothing in it
// is trusted: every row is given to this user and may only refer to their own.
func restoreUser(db *gorm.DB, userID uuid.UUID, e *Export) (*Restored, error) {
	if e.Version != exportVersion {
		return nil, invalid("this backup was made by a different version of LeapMailr")
	}
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return nil, err
	}
	var r Restored
	err = db.Transaction(func(tx *gorm.DB) error {
		own := func(model any, id *uuid.UUID) (*uuid.UUID, error) {
			if id == nil {
				return nil, nil
			}
			var n int64
			err := tx.Model(model).Where("id = ? AND user_id = ?", *id, userID).Count(&n).Error
			if err != nil || n == 0 {
				return nil, err
			}
			return id, nil
		}
		// add saves a row unless its ID is in use.
		add := func(count *int64, row any) error {
			res := tx.Select("*").Omit(clause.Associations).Clauses(clause.OnConflict{DoNothing: true}).Create(row)
			*count += res.RowsAffected
			return res.Error
		}
		// revive undoes a deletion that only hid the row.
		revive := func(count *int64, model any, id uuid.UUID) error {
			res := tx.Unscoped().Model(model).Where("id = ? AND user_id = ? AND deleted_at IS NOT NULL", id, userID).Update("deleted_at", nil)
			*count += res.RowsAffected
			return res.Error
		}
		hasMain := func(model any) (bool, error) {
			var n int64
			err := tx.Model(model).Where("user_id = ? AND is_default", userID).Count(&n).Error
			return n > 0, err
		}

		for i := range e.Projects {
			p := &e.Projects[i]
			if err := revive(&r.Projects, &models.Project{}, p.ID); err != nil {
				return err
			}
			p.UserID, p.DeletedAt = userID, gorm.DeletedAt{}
			main, err := hasMain(&models.Project{})
			if err != nil {
				return err
			}
			p.IsDefault = p.IsDefault && !main
			if err := add(&r.Projects, p); err != nil {
				return err
			}
		}
		for i := range e.Providers {
			p := e.Providers[i].EmailService
			p.UserID, p.OrganizationID, p.LastError = &userID, nil, ""
			if p.ProjectID, err = own(&models.Project{}, p.ProjectID); err != nil {
				return err
			}
			var mains int64
			if err := tx.Model(&models.EmailService{}).Where("user_id = ? AND is_default AND project_id IS NOT DISTINCT FROM ?", userID, p.ProjectID).Count(&mains).Error; err != nil {
				return err
			}
			p.IsDefault = p.IsDefault && mains == 0
			p.Configuration, p.WebhookToken = unseal(enc, userID, e.Providers[i].Login), unseal(enc, userID, e.Providers[i].WebhookToken)
			unreadable := p.Configuration == ""
			if unreadable {
				p.Status, p.IsDefault = "inactive", false
				p.LastError = "Its login could not be restored. Delete it and add it again."
			}
			if p.WebhookToken == "" {
				if p.WebhookToken, err = generateRandomKey(32); err != nil {
					return err
				}
			}
			before := r.Providers
			if err := add(&r.Providers, &p); err != nil {
				return err
			}
			if unreadable {
				r.NeedLogin += r.Providers - before
			}
		}
		for i := range e.Captchas {
			c := e.Captchas[i].CaptchaConfig
			if err := revive(&r.Captchas, &models.CaptchaConfig{}, c.ID); err != nil {
				return err
			}
			c.UserID, c.OrganizationID, c.DeletedAt = &userID, nil, gorm.DeletedAt{}
			if c.SecretKey = unseal(enc, userID, e.Captchas[i].Secret); c.SecretKey == "" {
				continue
			}
			if err := add(&r.Captchas, &c); err != nil {
				return err
			}
		}
		// Templates can point at each other, so those links are set at the end.
		replies := map[uuid.UUID]uuid.UUID{}
		for i := range e.Templates {
			t := &e.Templates[i]
			t.UserID, t.OrganizationID, t.IsDefault, t.IsPublic, t.ClonedFrom = &userID, nil, false, false, nil
			if t.ProjectID, err = own(&models.Project{}, t.ProjectID); err != nil {
				return err
			}
			if !json.Valid([]byte(t.Variables)) {
				t.Variables = "[]"
			}
			reply := t.AutoReplyTemplateID
			t.AutoReplyTemplateID = nil
			before := r.Templates
			if err := add(&r.Templates, t); err != nil {
				return err
			}
			if reply != nil && r.Templates > before {
				replies[t.ID] = *reply
			}
		}
		for id, reply := range replies {
			link, err := own(&models.Template{}, &reply)
			if err != nil {
				return err
			}
			if err := tx.Model(&models.Template{}).Where("id = ?", id).Update("auto_reply_template_id", link).Error; err != nil {
				return err
			}
		}
		for i := range e.Forms {
			f := &e.Forms[i]
			captcha := f.CaptchaConfigID
			f.UserID = userID
			for _, ref := range []struct {
				id    **uuid.UUID
				model any
			}{{&f.ProjectID, &models.Project{}}, {&f.TemplateID, &models.Template{}}, {&f.ServiceID, &models.EmailService{}}, {&f.CaptchaConfigID, &models.CaptchaConfig{}}} {
				if *ref.id, err = own(ref.model, *ref.id); err != nil {
					return err
				}
			}
			if captcha != nil && f.CaptchaConfigID == nil {
				f.IsActive = false // don't open a form to spam that had a CAPTCHA
			}
			if err := add(&r.Forms, f); err != nil {
				return err
			}
		}
		for i := range e.Destinations {
			d := e.Destinations[i].FormDestination
			d.UserID, d.Address, d.Secret = userID, unseal(enc, userID, e.Destinations[i].Address), unseal(enc, userID, e.Destinations[i].Secret)
			if d.Address == "" || (d.Kind == models.DestinationWebhook) != (d.Secret != "") {
				continue // it can't be used without them
			}
			var n int64
			if err := tx.Model(&models.FormDestination{}).Where("id = ?", d.ID).Count(&n).Error; err != nil {
				return err
			}
			if n > 0 {
				continue
			}
			if err := addDestination(tx, &d); err != nil && !IsNotFound(err) && !IsInvalid(err) {
				return err
			}
		}
		for i := range e.AutoReplies {
			a := &e.AutoReplies[i]
			a.UserID = userID
			service := a.EmailServiceID
			link, err := own(&models.EmailService{}, &service)
			if err != nil {
				return err
			}
			if link == nil {
				a.EmailServiceID = uuid.Nil // the main provider
			}
			if err := add(&r.AutoReplies, a); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil && !IsInvalid(err) {
		return nil, fmt.Errorf("restore: %w", err)
	}
	return &r, err
}
