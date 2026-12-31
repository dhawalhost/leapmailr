package service

import (
	"testing"

	"github.com/dhawalhost/leapmailr/models"
)

func TestTemplateProblemsSayWhere(t *testing.T) {
	s := &TemplateService{}
	for src, want := range map[string]models.TemplateProblem{
		"<p>\n{{name}</p>":            {Line: 2, Message: "Something between {{ and }} isn't finished"},
		"<p>\n\n{{nope .x}}</p>":      {Line: 3, Message: `Function "nope" not defined`},
		"<p>{{if .x}}</p>":            {Line: 1, Message: "An {{if}}, {{range}} or {{with}} has no {{end}}"},
		"<p>{{end}}</p>":              {Line: 1, Message: "There is an {{end}} too many"},
		"a\n{{range 9000000}}{{end}}": {Message: "The template repeats too often"},
		"<a href='{{.x}}\n<p>{{.y}}":  {Message: "A tag or a quotation mark isn't closed"},
		"<p>{{index .x 5}}</p>":       {Line: 1, Message: "Index out of range: 5"},
	} {
		_, p := s.Preview(models.TemplatePreviewRequest{Subject: "s", HTMLContent: src})
		want.Part = "html"
		if p == nil || *p != want {
			t.Errorf("%q: got %+v, want %+v", src, p, want)
		}
	}
	if _, p := s.Preview(models.TemplatePreviewRequest{Subject: "{{", TextContent: "x"}); p == nil || p.Part != "subject" {
		t.Error("subject")
	}
}
