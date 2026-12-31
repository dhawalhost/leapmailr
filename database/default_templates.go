package database

import (
	_ "embed"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"

	"github.com/dhawalhost/leapmailr/models"
)

// starter is a template that people can copy and change.
type starter struct {
	Name      string          `json:"name"`
	OldName   string          `json:"oldName"` // Name used before, so the saved row is updated in place.
	About     string          `json:"about"`
	Category  string          `json:"category"`
	Subject   string          `json:"subject"`
	HTML      string          `json:"html"`
	Text      string          `json:"text"`
	Variables []string        `json:"variables"`
	Design    json.RawMessage `json:"design"`
	Sample    json.RawMessage `json:"sample"`
}

// The dashboard's editor makes this file, so a starter opens in it like any
// other template. To change one, edit lib/email/starters.ts in leapmailr-ui and
// run: npm run starters -- ../leapmailr/database/starters.json
//
//go:embed starters.json
var startersFile []byte

func readStarters() ([]starter, error) {
	var list []starter
	err := json.Unmarshal(startersFile, &list)
	return list, err
}

// SeedDefaultTemplates saves the starter templates, updating the ones that exist.
func SeedDefaultTemplates() error {
	starters, err := readStarters()
	if err != nil {
		return fmt.Errorf("starters.json: %w", err)
	}
	for _, s := range starters {
		variables, err := json.Marshal(s.Variables)
		if err != nil {
			return err
		}
		t := models.Template{
			Name: s.Name, Description: s.About, Category: s.Category, Subject: s.Subject,
			HTMLContent: s.HTML, TextContent: s.Text, Variables: string(variables), Design: s.Design, SampleData: s.Sample,
		}
		res := DB.Model(&models.Template{}).Where("is_default AND name IN ?", []string{s.Name, s.OldName}).
			Select("name", "description", "category", "subject", "html_content", "text_content", "variables", "design", "sample_data", "preview_image").
			Updates(&t)
		if res.Error != nil {
			return fmt.Errorf("starter template %q: %w", s.Name, res.Error)
		}
		if res.RowsAffected > 0 {
			continue
		}
		t.ID, t.IsDefault, t.IsPublic, t.IsActive, t.Version = uuid.New(), true, true, true, 1
		if err := DB.Create(&t).Error; err != nil {
			return fmt.Errorf("starter template %q: %w", s.Name, err)
		}
	}
	return nil
}
