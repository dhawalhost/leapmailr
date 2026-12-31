package message

import (
	"strings"
	"testing"
	"time"
)

func TestTemplatesCantKeepTheServerBusy(t *testing.T) {
	list := make([]any, 300)
	params := map[string]any{"items": list, "long": strings.Repeat("x", 1<<19)}
	for _, src := range []string{
		`{{range 100000}}{{range 100000}}{{end}}{{end}}`,
		`{{range 1000000000}}{{end}}`,
		`{{range .items}}{{range $.items}}{{range $.items}}{{end}}{{end}}{{end}}`,
		`{{if true}}{{range 1000000000}}x{{end}}{{end}}`,
		`{{with .long}}{{range 1000000000}}{{end}}{{end}}`,
		`{{range .none}}{{else}}{{range 1000000000}}{{end}}{{end}}`,
		`{{define "a"}}{{template "a"}}{{template "a"}}{{end}}{{template "a"}}`,
		`{{define "a"}}{{range 1000000000}}{{end}}{{end}}{{template "a"}}`,
		`{{block "b" .}}{{range 1000000000}}{{end}}{{end}}`,
		`{{printf "%999999999d" 1}}`,
		`{{printf "%[1]s%[1]s%[1]s" .long}}`,
		`{{printf "%*d" 999999999 1}}`,
		`{{$x := "aaaaaaaaaaaaaaaa"}}{{range 60}}{{$x = printf "%s%s" $x $x}}{{end}}`,
		`{{$x := "aaaaaaaaaaaaaaaa"}}{{range 60}}{{$x = print $x $x}}{{end}}`,
		`{{range 5000}}{{$.long}}{{end}}`,
	} {
		for _, c := range []Content{{Subject: "s", Text: src}, {Subject: "s", HTML: "<p>" + src + "</p>"}, {Subject: src, Text: "x"}} {
			started := time.Now()
			if _, err := Render(c, params); err == nil {
				t.Errorf("%s was accepted", src)
			}
			if took := time.Since(started); took > 2*time.Second {
				t.Errorf("%s took %v", src, took)
			}
		}
	}
}

func TestOrdinaryTemplatesStillWork(t *testing.T) {
	src := `{{define "row"}}<li>{{.name}}: {{printf "%.2f" .price}}</li>{{end}}<ul>{{range $i, $x := .items}}{{if $i}} {{end}}{{template "row" $x}}{{else}}none{{end}}</ul>{{with .note}}<p title="{{.}}">{{print . "!"}}</p>{{end}}{{len .items}}`
	r, err := Render(Content{Subject: `{{range .items}}{{.name}} {{end}}`, HTML: src}, map[string]any{"note": `"hi"`, "items": []any{map[string]any{"name": "A&B", "price": 1.5}, map[string]any{"name": "C", "price": 2.0}}})
	if err != nil {
		t.Fatal(err)
	}
	if want := `<ul><li>A&amp;B: 1.50</li> <li>C: 2.00</li></ul><p title="&#34;hi&#34;">&#34;hi&#34;!</p>2`; r.HTML != want || strings.TrimSpace(r.Subject) != "A&B C" {
		t.Fatalf("%q\n%q", r.HTML, r.Subject)
	}
}
