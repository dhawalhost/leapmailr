package message

import "testing"

func TestMissingListIsEmpty(t *testing.T) {
	src := "{{range .items}}<b>{{.t}}</b>{{else}}none{{end}}{{range $i, $x := .more}}x{{end}}"
	for _, params := range []map[string]any{nil, {"items": ""}, {"items": nil, "more": []any{}}} {
		r, err := Render(Content{Subject: "s", HTML: src, Text: src}, params)
		if err != nil || r.HTML != "none" || r.Text != "none" {
			t.Errorf("%v: %+v %v", params, r, err)
		}
	}
	if _, err := Render(Content{HTML: "{{if}}x"}, nil); err == nil {
		t.Error("{{if}} without a condition was taken for a variable")
	}
}
