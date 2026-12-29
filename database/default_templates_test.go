package database

import (
	"html/template"
	"strings"
	"testing"
)

func TestStartersRender(t *testing.T) {
	for _, s := range starters {
		values := map[string]string{}
		for _, v := range s.variables() {
			values[v] = "x-" + v
		}
		for _, source := range []string{s.subject, s.html(), s.text()} {
			tmpl, err := template.New("").Option("missingkey=error").Parse(source)
			if err != nil {
				t.Fatalf("%s: %v", s.name, err)
			}
			var out strings.Builder
			if err := tmpl.Execute(&out, values); err != nil {
				t.Fatalf("%s: %v", s.name, err)
			}
		}
	}
}
