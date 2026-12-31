package service

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/provider"
	"github.com/dhawalhost/leapmailr/sender"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	maxDomains     = 50
	recheckAfter   = 24 * time.Hour
	domainGrace    = 5 * 24 * time.Hour // how long a missing record is tolerated
	recheckAtATime = 200
)

// SenderService keeps the domains customers have proved are theirs, and
// decides whether an address may be used.
type SenderService struct{ db *gorm.DB }

// NewSenderService creates a sender service
func NewSenderService() *SenderService { return &SenderService{db: database.GetDB()} }

func withRecord(d models.SenderDomain) models.SenderDomain {
	d.RecordName, d.RecordValue = sender.Record(d.Domain, d.Token)
	return d
}

// List returns the customer's domains. The ones their providers send from are
// added first if they need a record, so nobody has to type them again.
func (s *SenderService) List(userID uuid.UUID) ([]models.SenderDomain, error) {
	var providers []models.EmailService
	if err := s.db.Where(queryUserID, userID).Find(&providers).Error; err != nil {
		return nil, err
	}
	for _, p := range providers {
		_, domain, ok := sender.Split(p.FromEmail)
		if !ok || sender.Mailbox(domain) != nil {
			continue
		}
		why, err := s.Refused(p.FromEmail, p, userID)
		if err != nil {
			return nil, err
		}
		if why != "" {
			if _, err := s.Add(domain, userID); err != nil && !IsInvalid(err) {
				return nil, err
			}
		}
	}
	domains := []models.SenderDomain{}
	if err := s.db.Where(queryUserID, userID).Order("domain").Find(&domains).Error; err != nil {
		return nil, err
	}
	for i := range domains {
		domains[i] = withRecord(domains[i])
	}
	return domains, nil
}

// Add prepares a domain and returns the record that proves it. Adding it again
// changes nothing.
func (s *SenderService) Add(text string, userID uuid.UUID) (*models.SenderDomain, error) {
	domain, err := sender.ParseDomain(text)
	if err != nil {
		return nil, invalid("%s", err.Error())
	}
	if servers := sender.Mailbox(domain); servers != nil {
		return nil, invalid("nobody can verify %s. To send from an address there, add a provider that signs in to %s with that address", domain, servers[0])
	}
	token, err := generateRandomKey(16)
	if err != nil {
		return nil, err
	}
	var d models.SenderDomain
	err = s.db.Transaction(func(tx *gorm.DB) error {
		var n int64
		if err := tx.Model(&models.SenderDomain{}).Where("user_id = ? AND domain <> ?", userID, domain).Count(&n).Error; err != nil {
			return err
		}
		if n >= maxDomains {
			return invalid("an account can have %d domains at most", maxDomains)
		}
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&models.SenderDomain{UserID: userID, Domain: domain, Token: token}).Error; err != nil {
			return err
		}
		return tx.Take(&d, "user_id = ? AND domain = ?", userID, domain).Error
	})
	d = withRecord(d)
	return &d, err
}

// Remove forgets a domain. Emails from it are refused from then on.
func (s *SenderService) Remove(id, userID uuid.UUID) error {
	res := s.db.Delete(&models.SenderDomain{}, "id = ? AND user_id = ?", id, userID)
	if res.Error == nil && res.RowsAffected == 0 {
		return ErrNotFound
	}
	return res.Error
}

// Check looks for a domain's record now.
func (s *SenderService) Check(ctx context.Context, id, userID uuid.UUID) (*models.SenderDomain, error) {
	var d models.SenderDomain
	err := s.db.Take(&d, "id = ? AND user_id = ?", id, userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	report, err := sender.Lookup(ctx, d.Domain, d.Token)
	if err != nil {
		return nil, invalid("the DNS servers of %s didn't answer. Try again in a few minutes", d.Domain)
	}
	if err := s.save(&d, report, time.Now()); err != nil {
		return nil, err
	}
	d = withRecord(d)
	return &d, nil
}

// save records what DNS said. A domain that was verified keeps working for a
// few days without its record, because DNS changes go wrong.
func (s *SenderService) save(d *models.SenderDomain, r sender.Report, now time.Time) error {
	d.CheckedAt, d.SPF, d.DMARC = &now, r.SPF, r.DMARC
	lost := false
	switch {
	case r.Found:
		d.MissingSince = nil
		if d.VerifiedAt == nil {
			d.VerifiedAt = &now
		}
	case d.VerifiedAt == nil:
	case d.MissingSince == nil:
		d.MissingSince = &now
	case now.Sub(*d.MissingSince) > domainGrace:
		d.VerifiedAt, d.MissingSince, lost = nil, nil, true
	}
	if err := s.db.Model(d).Select("checked_at", "spf", "dmarc", "missing_since", "verified_at").Updates(d).Error; err != nil {
		return err
	}
	alerts := NewAlertService()
	switch {
	case r.Found:
		alerts.Resolve(d.ID)
	case lost:
		alerts.Resolve(d.ID) // a new alert, because this is worse than the first one
		alerts.Raise(models.Alert{UserID: d.UserID, Kind: models.AlertSender, TargetID: d.ID, Title: "Emails from " + d.Domain + " have stopped",
			Message: "Its DNS record has been missing for five days, so LeapMailr can no longer tell that the domain is yours. Add the record again to continue."})
	case d.MissingSince != nil:
		alerts.Raise(models.Alert{UserID: d.UserID, Kind: models.AlertSender, TargetID: d.ID, Title: "The DNS record of " + d.Domain + " is missing",
			Message: "Add it again before " + d.MissingSince.Add(domainGrace).Format("2 January") + ", or LeapMailr stops sending from this domain."})
	}
	return nil
}

// recheck looks at verified domains again once a day.
func (s *SenderService) recheck(ctx context.Context) {
	var due []models.SenderDomain
	if err := s.db.Where("verified_at IS NOT NULL AND checked_at < ?", time.Now().Add(-recheckAfter)).Order("checked_at").Limit(recheckAtATime).Find(&due).Error; err != nil {
		zap.L().Error("could not list sender domains", zap.Error(err))
		return
	}
	for i := range due {
		if ctx.Err() != nil {
			return
		}
		report, err := sender.Lookup(ctx, due[i].Domain, due[i].Token)
		if err != nil {
			zap.L().Warn("DNS gave no answer", zap.String("domain", due[i].Domain), zap.Error(err))
			continue // tried again in an hour
		}
		if err := s.save(&due[i], report, time.Now()); err != nil {
			zap.L().Error("sender domain was not saved", zap.String("domain", due[i].Domain), zap.Error(err))
		}
	}
}

func (s *SenderService) verified(domain string, userID uuid.UUID) (bool, error) {
	above := sender.Covers(domain)
	if len(above) == 0 {
		return false, nil
	}
	var n int64
	err := s.db.Model(&models.SenderDomain{}).Where("user_id = ? AND domain IN ? AND verified_at IS NOT NULL", userID, above).Count(&n).Error
	return n > 0, err
}

// Refused explains why a provider can't be used to send from an address. It
// returns "" if it can.
func (s *SenderService) Refused(address string, p models.EmailService, userID uuid.UUID) (string, error) {
	clean, domain, ok := sender.Split(address)
	if !ok {
		return "The sender address " + address + " is not valid.", nil
	}
	host, username := provider.Login(p.Provider, p.Configuration)
	if p.Provider == provider.Gmail && clean == strings.ToLower(username) {
		return "", nil // Google confirmed it when it was connected
	}
	if servers := sender.Mailbox(domain); servers != nil {
		if sender.SignedIn(clean, servers, host, username) {
			return "", nil
		}
		return clean + " can only be used with a provider that signs in to " + servers[0] + " as that address.", nil
	}
	if sender.ChecksSenders(host) {
		return "", nil
	}
	verified, err := s.verified(domain, userID)
	if err != nil || verified {
		return "", err
	}
	return domain + " is not verified. Add its DNS record under Settings, Domains to send from " + clean + ".", nil
}
