package e2e

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestVisualTemplates(t *testing.T) {
	a, b := newAccount(t), newAccount(t)
	design := M{"version": 1, "blocks": []any{M{"id": "a", "type": "divider"}}}
	id := a.do(t, 201, "POST", "/api/v1/templates", M{"name": "n", "subject": "one", "html_content": "<p>one</p>", "text_content": "one", "design": design, "sample_data": M{"name": "Asha"}})["data"].(M)["id"].(string)
	url := "/api/v1/templates/" + id
	get := func() M { t.Helper(); return a.do(t, 200, "GET", url, nil)["data"].(M) }
	hasDesign := func(want bool) {
		t.Helper()
		if got := get()["design"] != nil; got != want {
			t.Fatalf("has a design: %v, want %v", got, want)
		}
	}
	hasDesign(true)
	if get()["sample_data"].(M)["name"] != "Asha" {
		t.Fatal(get())
	}

	a.do(t, 200, "PUT", url, M{"subject": "two"}) // leaves the design alone
	hasDesign(true)
	a.do(t, 200, "PUT", url, M{"html_content": "<p>by hand</p>"}) // now an HTML template
	hasDesign(false)
	versions := a.do(t, 200, "GET", url+"/versions", nil)["data"].([]any)
	if raw, _ := json.Marshal(versions); !strings.Contains(string(raw), `"visual":true`) || strings.Contains(string(raw), `"blocks"`) {
		t.Fatal(string(raw))
	}
	a.do(t, 200, "POST", url+"/versions/1/restore", nil)
	hasDesign(true)
	copied := a.do(t, 201, "POST", url+"/clone", M{"name": "copy"})["data"].(M)
	if copied["design"] == nil || copied["sample_data"] == nil {
		t.Fatal(copied)
	}
	a.do(t, 200, "PUT", url, M{"design": nil, "text_content": ""})
	if d := get(); d["text_content"] != "" || d["design"] != nil || d["html_content"] != "<p>one</p>" {
		t.Fatal(d)
	}

	// Wrong input, and other people's templates.
	a.do(t, 400, "PUT", url, M{"design": []any{1}})
	a.do(t, 400, "PUT", url, M{"sample_data": "x"})
	a.do(t, 400, "PUT", url, M{"design": M{"x": strings.Repeat("x", 600_000)}})
	b.do(t, 404, "PUT", url, M{"design": design})
	b.do(t, 404, "GET", url, nil)
}

func TestTemplatePreview(t *testing.T) {
	a := newAccount(t)
	preview := "/api/v1/templates/preview"
	out := a.do(t, 200, "POST", preview, M{"subject": "Hi {{name}}", "html_content": "<p>{{name}}{{range .items}}<b>{{.t}}</b>{{end}}</p>", "text_content": "{{name}}", "data": M{"name": "<A>", "items": []any{M{"t": "x"}, M{"t": "y"}}}})
	if out["subject"] != "Hi <A>" || out["html"] != "<p>&lt;A&gt;<b>x</b><b>y</b></p>" || out["text"] != "<A>" {
		t.Fatal(out)
	}
	problem := a.do(t, 200, "POST", preview, M{"html_content": "<p>\n{{range .items}}\n{{if .a}}{{else}}{{end}}</p>\n\n"})["problem"].(M)
	if problem["part"] != "html" || problem["line"] != 2.0 || !strings.Contains(problem["message"].(string), "{{end}}") {
		t.Fatal(problem)
	}
	a.do(t, 200, "POST", preview, M{})
	must(t, 401, "POST", preview, M{})

	test := "/api/v1/templates/send-test"
	to := "me-" + a.id[:6] + "@example.com"
	draft := M{"subject": "Hi {{name}}", "html_content": "<p>Dear {{name}}</p>", "text_content": "Dear {{name}}", "data": M{"name": "Asha"}, "to_email": to}
	a.do(t, 400, "POST", test, draft) // no provider yet
	a.service(t, good.port, nil)
	a.do(t, 202, "POST", test, draft)
	mail := one(t, good, to).data
	if _, p := parts(t, mail); !strings.Contains(mail, "Subject: [Test] Hi Asha") || !strings.Contains(p["text/html"], "Dear Asha") {
		t.Fatal(mail)
	}
	for _, bad := range []M{{"to_email": ""}, {"to_email": "nobody"}, {"html_content": "{{if}}"}, {"subject": " "}} {
		wrong := M{}
		for k, v := range draft {
			wrong[k] = v
		}
		for k, v := range bad {
			wrong[k] = v
		}
		a.do(t, 400, "POST", test, wrong)
	}
	a.do(t, 201, "POST", "/api/v1/suppressions", M{"email": to, "reason": "manual"})
	a.do(t, 400, "POST", test, draft)
}

func TestProjectBrand(t *testing.T) {
	a, b := newAccount(t), newAccount(t)
	p := a.do(t, 201, "POST", "/api/v1/projects", M{"name": "Shop"})
	if inner, ok := p["project"].(M); ok {
		p = inner
	}
	url := "/api/v1/projects/" + p["id"].(string)
	a.do(t, 200, "PUT", url, M{"brand": M{"accent": "#0a6b45"}})
	a.do(t, 200, "PUT", url, M{"name": "Shop 2"})
	raw, _ := json.Marshal(a.do(t, 200, "GET", url, nil))
	if !strings.Contains(string(raw), `"brand":{"accent":"#0a6b45"}`) || !strings.Contains(string(raw), "Shop 2") {
		t.Fatal(string(raw))
	}
	a.do(t, 200, "PUT", url, M{"brand": M{}}) // asked, and skipped
	if raw, _ := json.Marshal(a.do(t, 200, "GET", url, nil)); !strings.Contains(string(raw), `"brand":{}`) {
		t.Fatal(string(raw))
	}
	a.do(t, 400, "PUT", url, M{"brand": "green"})
	a.do(t, 400, "PUT", url, M{"brand": M{"x": strings.Repeat("x", 40_000)}})
	b.do(t, 404, "PUT", url, M{"brand": M{}})
}
