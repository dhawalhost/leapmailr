package database

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/dhawalhost/leapmailr/message"
)

func TestStartersRender(t *testing.T) {
	starters, err := readStarters()
	if err != nil || len(starters) == 0 {
		t.Fatal(len(starters), err)
	}
	for _, s := range starters {
		var values map[string]any
		if err := json.Unmarshal(s.Sample, &values); err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
		for _, v := range s.Variables {
			if values[v] == nil {
				t.Errorf("%s has no sample for %s", s.Name, v)
			}
		}
		r, err := message.Render(message.Content{Subject: s.Subject, HTML: s.HTML, Text: s.Text}, values)
		if err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
		for part, out := range map[string]string{"subject": r.Subject, "html": r.HTML, "text": r.Text} {
			if out == "" || strings.Contains(out, "{{") || strings.Contains(out, "<no value>") || strings.Contains(out, "ZgotmplZ") {
				t.Errorf("%s: the %s is wrong:\n%s", s.Name, part, out)
			}
		}
		if s.Name == "Order confirmation" && (!strings.Contains(r.HTML, "<!--[if mso]>") || strings.Count(r.HTML, "Speckled mug") != 1 || !strings.Contains(r.Text, "- Gift wrap  1  ₹650")) {
			t.Errorf("order confirmation:\n%s\n%s", r.HTML, r.Text)
		}
	}
}
