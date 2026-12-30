package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/utils"
)

const (
	driveFolder   = "LeapMailr backups"
	driveKeep     = 14 // newest backups kept; older ones are deleted
	backupEvery   = 24 * time.Hour
	backupRetry   = time.Hour
	backupMaxSize = 50 << 20
)

// ErrDriveOff means the customer has not connected Google Drive.
var ErrDriveOff = errors.New("google drive is not connected")

var driveID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// DriveService saves customers' backups to their own Google Drive.
type DriveService struct{ db *gorm.DB }

// NewDriveService creates the service.
func NewDriveService() *DriveService { return &DriveService{db: database.GetDB()} }

// DriveFile is one backup in the customer's Drive.
type DriveFile struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	CreatedAt time.Time `json:"createdTime"`
	Size      int64     `json:"size,string"`
}

// drive is one customer's Drive, signed in.
type drive struct {
	ctx   context.Context
	token string
}

func (d drive) call(method, path string, body io.Reader, contentType string, out any) error {
	req, err := http.NewRequestWithContext(d.ctx, method, googleURL("www.googleapis.com", path), body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+d.token)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := googleHTTP.Do(req)
	if err != nil {
		return fmt.Errorf("google drive did not answer: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= 300 {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(res.Body, 1<<16)).Decode(&e)
		return &driveError{res.StatusCode, e.Error.Message}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(res.Body, backupMaxSize)).Decode(out)
}

type driveError struct {
	status  int
	message string
}

func (e *driveError) Error() string {
	return fmt.Sprintf("Google Drive said: %s (%d)", e.message, e.status)
}

func driveMissing(err error) bool {
	var e *driveError
	return errors.As(err, &e) && e.status == http.StatusNotFound
}

func (d drive) list(folder string) ([]DriveFile, error) {
	var out struct {
		Files []DriveFile `json:"files"`
	}
	q := url.Values{"q": {fmt.Sprintf("'%s' in parents and trashed = false", folder)}, "orderBy": {"createdTime desc"},
		"pageSize": {"100"}, "fields": {"files(id,name,createdTime,size)"}}
	err := d.call(http.MethodGet, "/drive/v3/files?"+q.Encode(), nil, "", &out)
	return out.Files, err
}

func (d drive) createFolder() (string, error) {
	body, err := json.Marshal(map[string]string{"name": driveFolder, "mimeType": "application/vnd.google-apps.folder"})
	if err != nil {
		return "", err
	}
	var out struct {
		ID string `json:"id"`
	}
	err = d.call(http.MethodPost, "/drive/v3/files?fields=id", bytes.NewReader(body), "application/json", &out)
	return out.ID, err
}

func (d drive) upload(folder, name string, content []byte) error {
	meta, err := json.Marshal(map[string]any{"name": name, "parents": []string{folder}, "mimeType": "application/json"})
	if err != nil {
		return err
	}
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	for _, part := range [][]byte{meta, content} {
		p, err := w.CreatePart(textproto.MIMEHeader{"Content-Type": {"application/json; charset=UTF-8"}})
		if err != nil {
			return err
		}
		if _, err := p.Write(part); err != nil {
			return err
		}
	}
	if err := w.Close(); err != nil {
		return err
	}
	return d.call(http.MethodPost, "/upload/drive/v3/files?uploadType=multipart&fields=id", &body, "multipart/related; boundary="+w.Boundary(), nil)
}

// connection returns the customer's settings, or ErrDriveOff.
func (s *DriveService) connection(userID uuid.UUID) (*models.DriveConnection, error) {
	var c models.DriveConnection
	err := s.db.Where(queryUserID, userID).First(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, ErrDriveOff
	}
	return &c, err
}

func (s *DriveService) open(ctx context.Context, c *models.DriveConnection) (drive, error) {
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return drive{}, err
	}
	refresh, err := enc.Decrypt(c.RefreshToken)
	if err != nil {
		return drive{}, err
	}
	t, err := googleToken(ctx, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}})
	if err != nil {
		return drive{}, err
	}
	return drive{ctx, t.AccessToken}, nil
}

// Connect finishes the trip to Google and schedules the first backup for now.
func (s *DriveService) Connect(ctx context.Context, trip *GoogleTrip, code string) error {
	t, person, err := finishGoogle(ctx, trip, code)
	if err != nil {
		return err
	}
	if !strings.Contains(" "+t.Scope+" ", " "+driveScope+" ") || t.RefreshToken == "" {
		return invalid("drive access was not allowed")
	}
	enc, err := utils.NewEncryptionService()
	if err != nil {
		return err
	}
	refresh, err := enc.Encrypt(t.RefreshToken)
	if err != nil {
		return err
	}
	now := time.Now()
	return s.db.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "user_id"}},
		DoUpdates: clause.Assignments(map[string]any{"email": person.Email, "refresh_token": refresh, "folder_id": "", "next_run_at": now, "last_error": "", "updated_at": now})}).
		Create(&models.DriveConnection{UserID: trip.UserID, Email: person.Email, RefreshToken: refresh, NextRunAt: &now}).Error
}

// Disconnect forgets the connection and tells Google to end it. Backups stay in Drive.
func (s *DriveService) Disconnect(ctx context.Context, userID uuid.UUID) error {
	c, err := s.connection(userID)
	if err != nil {
		return err
	}
	if enc, err := utils.NewEncryptionService(); err == nil {
		if refresh, err := enc.Decrypt(c.RefreshToken); err == nil {
			form := strings.NewReader(url.Values{"token": {refresh}}.Encode())
			if req, err := http.NewRequestWithContext(ctx, http.MethodPost, googleURL("oauth2.googleapis.com", "/revoke"), form); err == nil {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				if res, err := googleHTTP.Do(req); err == nil {
					_ = res.Body.Close()
				}
			}
		}
	}
	return s.db.Delete(c).Error
}

// Status returns the connection and the backups in the customer's Drive.
func (s *DriveService) Status(ctx context.Context, userID uuid.UUID) (*models.DriveConnection, []DriveFile, error) {
	c, err := s.connection(userID)
	if err != nil {
		return nil, nil, err
	}
	if c.FolderID == "" || c.NextRunAt == nil {
		return c, nil, nil
	}
	d, err := s.open(ctx, c)
	if err != nil {
		return c, nil, s.failed(c, err)
	}
	files, err := d.list(c.FolderID)
	if driveMissing(err) {
		return c, nil, nil // the customer deleted the folder; the next backup makes a new one
	}
	return c, files, err
}

// failed notes the problem for the customer. Without a valid sign-in there is no point in trying again.
func (s *DriveService) failed(c *models.DriveConnection, err error) error {
	next, text := time.Now().Add(backupRetry), "The backup could not be saved. It will be tried again within the hour."
	c.NextRunAt = &next
	var e *driveError
	if errors.As(err, &e) && e.status < 500 {
		text = e.Error()
	}
	if errors.Is(err, errGoogleRevoked) {
		c.NextRunAt, text = nil, "Google no longer accepts this connection. Connect your Drive again."
	}
	c.LastError = text
	if dbErr := s.db.Model(c).Select("next_run_at", "last_error").Updates(c).Error; dbErr != nil {
		return dbErr
	}
	return err
}

// Backup saves a new backup now and deletes the oldest ones.
func (s *DriveService) Backup(ctx context.Context, userID uuid.UUID) error {
	c, err := s.connection(userID)
	if err != nil {
		return err
	}
	if err := s.backup(ctx, c); err != nil {
		return s.failed(c, err)
	}
	now := time.Now()
	next := now.Add(backupEvery)
	return s.db.Model(c).Select("folder_id", "next_run_at", "last_backup_at", "last_error").
		Updates(models.DriveConnection{FolderID: c.FolderID, NextRunAt: &next, LastBackupAt: &now}).Error
}

func (s *DriveService) backup(ctx context.Context, c *models.DriveConnection) error {
	export, err := exportUser(s.db.WithContext(ctx), c.UserID)
	if err != nil {
		return err
	}
	content, err := json.MarshalIndent(export, "", "  ")
	if err != nil {
		return err
	}
	if len(content) > backupMaxSize {
		return &driveError{http.StatusRequestEntityTooLarge, "the backup is larger than 50 MB"}
	}
	d, err := s.open(ctx, c)
	if err != nil {
		return err
	}
	name := "leapmailr-" + export.CreatedAt.Format("2006-01-02-1504") + ".json"
	if c.FolderID != "" {
		if err = d.upload(c.FolderID, name, content); err != nil && !driveMissing(err) {
			return err
		}
	}
	if c.FolderID == "" || driveMissing(err) {
		if c.FolderID, err = d.createFolder(); err != nil {
			return err
		}
		if err := d.upload(c.FolderID, name, content); err != nil {
			return err
		}
	}
	files, err := d.list(c.FolderID)
	if err != nil {
		return err
	}
	for i := driveKeep; i < len(files); i++ {
		if err := d.call(http.MethodDelete, "/drive/v3/files/"+files[i].ID, nil, "", nil); err != nil && !driveMissing(err) {
			return err
		}
	}
	return nil
}

// Restore brings back deleted items from one of the customer's backups.
func (s *DriveService) Restore(ctx context.Context, userID uuid.UUID, fileID string) (*Restored, error) {
	if !driveID.MatchString(fileID) {
		return nil, ErrNotFound
	}
	c, err := s.connection(userID)
	if err != nil {
		return nil, err
	}
	d, err := s.open(ctx, c)
	if err != nil {
		return nil, s.failed(c, err)
	}
	var export Export
	err = d.call(http.MethodGet, "/drive/v3/files/"+fileID+"?alt=media", nil, "", &export)
	if driveMissing(err) {
		return nil, ErrNotFound
	}
	var e *driveError
	if errors.As(err, &e) {
		return nil, err
	}
	if err != nil {
		return nil, invalid("this file is not a LeapMailr backup")
	}
	return restoreUser(s.db.WithContext(ctx), userID, &export)
}

// RunScheduled makes the daily backups until ctx ends.
func (s *DriveService) RunScheduled(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		for ctx.Err() == nil && s.runNext(ctx) {
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// runNext makes one due backup. It claims the row first, so several servers don't do the same one.
func (s *DriveService) runNext(ctx context.Context) bool {
	var c models.DriveConnection
	err := s.db.Raw(`UPDATE drive_connections SET next_run_at = ? WHERE id = (
		SELECT id FROM drive_connections WHERE next_run_at <= now() ORDER BY next_run_at FOR UPDATE SKIP LOCKED LIMIT 1) RETURNING *`,
		time.Now().Add(backupRetry)).Scan(&c).Error
	if err != nil {
		zap.S().Errorf("customer backups: %v", err)
		return false
	}
	if c.UserID == uuid.Nil {
		return false
	}
	run, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := s.Backup(run, c.UserID); err != nil && !errors.Is(err, ErrDriveOff) {
		zap.S().Errorf("backup for user %s: %v", c.UserID, err)
	}
	return true
}
