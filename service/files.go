package service

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/files"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	maxFilesPerAccount = 100 << 20 // bytes
	defaultFilesMB     = 2048      // on the whole server
	scanAgain          = 30 * time.Second
)

// Upload is a file as it arrived with a form.
type Upload struct {
	Field, Name string
	Data        []byte

	kind string
}

func scannerAddress() string { return os.Getenv("CLAMAV_ADDRESS") }

// checkFiles refuses files that nobody should have to open.
func checkFiles(uploads []Upload) ([]Upload, error) {
	if len(uploads) > files.MaxFiles {
		return nil, invalid("send at most %d files", files.MaxFiles)
	}
	total := 0
	for i := range uploads {
		u := &uploads[i]
		if total += len(u.Data); total > files.MaxBytes {
			return nil, invalid("the files are larger than %d MB together", files.MaxBytes>>20)
		}
		if len(u.Field) > 100 {
			return nil, invalid("a field name is too long")
		}
		u.Name = files.CleanName(u.Name)
		var err error
		if u.kind, err = files.Check(u.Name, u.Data); err != nil {
			return nil, invalid("%s", err.Error())
		}
	}
	return uploads, nil
}

// saveFiles stores the files of a new submission with it, if there is space.
func saveFiles(tx *gorm.DB, sub *models.FormSubmission, uploads []Upload) error {
	if len(uploads) == 0 {
		return nil
	}
	size := int64(0)
	for _, u := range uploads {
		size += int64(len(u.Data))
	}
	limit, _ := strconv.ParseInt(os.Getenv("FILES_TOTAL_MB"), 10, 64)
	if limit <= 0 {
		limit = defaultFilesMB
	}
	var used struct{ Mine, Everyones int64 }
	if err := tx.Raw("SELECT COALESCE(SUM(size) FILTER (WHERE user_id = ?), 0) AS mine, COALESCE(SUM(size), 0) AS everyones FROM submission_files WHERE status <> ?",
		sub.UserID, models.FileBlocked).Scan(&used).Error; err != nil {
		return err
	}
	if used.Mine+size > maxFilesPerAccount || used.Everyones+size > limit<<20 {
		return invalid("this form can't take files at the moment. Please send your message without them")
	}
	status := models.FileUnchecked
	if scannerAddress() != "" {
		status = models.FileWaiting
	}
	for _, u := range uploads {
		f := models.SubmissionFile{ID: uuid.New(), UserID: sub.UserID, SubmissionID: sub.ID, Field: u.Field, Name: u.Name, Type: u.kind, Size: len(u.Data), Status: status}
		if err := tx.Create(&f).Error; err != nil {
			return err
		}
		if err := tx.Create(&models.FileContent{FileID: f.ID, Data: u.Data}).Error; err != nil {
			return err
		}
	}
	return nil
}

func (s *FormService) filesOf(ids ...uuid.UUID) (out []models.SubmissionFile, err error) {
	return out, s.db.Where("submission_id IN ?", ids).Order("created_at, id").Find(&out).Error
}

func (s *FormService) addFiles(rows []SubmissionRow) error {
	if len(rows) == 0 || len(rows) > 200 { // the export doesn't show them
		return nil
	}
	index := make(map[uuid.UUID]*SubmissionRow, len(rows))
	ids := make([]uuid.UUID, len(rows))
	for i := range rows {
		rows[i].Files = []models.SubmissionFile{}
		ids[i], index[rows[i].ID] = rows[i].ID, &rows[i]
	}
	all, err := s.filesOf(ids...)
	for _, f := range all {
		index[f.SubmissionID].Files = append(index[f.SubmissionID].Files, f)
	}
	return err
}

// nameFiles adds the names of the files to the answers for the owner's email.
// The files themselves stay in the inbox, where they are checked first.
func (s *FormService) nameFiles(id uuid.UUID, params map[string]interface{}) error {
	all, err := s.filesOf(id)
	if err != nil || len(all) == 0 {
		return err
	}
	names := map[string][]string{}
	for _, f := range all {
		names[f.Field] = append(names[f.Field], f.Name)
	}
	for field, list := range names {
		text := strings.Join(list, ", ") + " (in your inbox)"
		if before, _ := params[field].(string); before != "" {
			text = before + ", " + text
		}
		params[field] = text
	}
	return nil
}

// File returns a file and its content.
func (s *FormService) File(id, submissionID, userID uuid.UUID) (*models.SubmissionFile, []byte, error) {
	var f models.SubmissionFile
	err := s.db.Take(&f, "id = ? AND submission_id = ? AND user_id = ?", id, submissionID, userID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, ErrNotFound
	}
	if err != nil {
		return nil, nil, err
	}
	switch f.Status {
	case models.FileWaiting:
		return nil, nil, invalid("this file is still being checked for viruses. Try again in a minute")
	case models.FileBlocked:
		return nil, nil, invalid("this file had a virus and was deleted")
	}
	var c models.FileContent
	err = s.db.Take(&c, "file_id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil, invalid("this file was lost when the server was restored from a backup")
	}
	return &f, c.Data, err
}

// newScanner returns a function that checks new files until its context ends,
// or nil if the server has no virus scanner.
func newScanner() func(ctx context.Context) {
	address := scannerAddress()
	if address == "" {
		return nil
	}
	wake := make(chan struct{}, 1)
	wakeScanner = func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
	scanner, db, log := files.Scanner{Address: address}, database.GetDB(), zap.L().Named("scanner")
	return func(ctx context.Context) {
		tick := time.NewTicker(scanAgain)
		defer tick.Stop()
		for {
			for more := true; more && ctx.Err() == nil; {
				var err error
				if more, err = scanNext(ctx, db, scanner); err != nil && ctx.Err() == nil {
					log.Error("a file could not be checked", zap.Error(err))
					break
				}
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			case <-wake:
			}
		}
	}
}

// scanNext checks one waiting file. Other servers skip it meanwhile. The order
// is random, so one that always fails can't hold up the rest.
func scanNext(ctx context.Context, db *gorm.DB, scanner files.Scanner) (found bool, err error) {
	err = db.Transaction(func(tx *gorm.DB) error {
		var f models.SubmissionFile
		err := tx.Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).Where("status = ?", models.FileWaiting).Order("random()").Take(&f).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		var c models.FileContent
		if err := tx.Take(&c, "file_id = ?", f.ID).Error; errors.Is(err, gorm.ErrRecordNotFound) {
			return tx.Model(&f).Update("status", models.FileUnchecked).Error // lost in a restore
		} else if err != nil {
			return fmt.Errorf("content of %s: %w", f.ID, err)
		}
		virus, err := scanner.Scan(ctx, c.Data)
		if err != nil {
			return err
		}
		found = true
		if virus == "" {
			return tx.Model(&f).Update("status", models.FileClean).Error
		}
		if err := tx.Delete(&c).Error; err != nil {
			return err
		}
		return tx.Model(&f).Updates(map[string]any{"status": models.FileBlocked, "virus": truncate(virus, 200)}).Error
	})
	return found, err
}
