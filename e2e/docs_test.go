package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/dhawalhost/leapmailr/models"
	"go.yaml.in/yaml/v3"
)

type schema struct {
	Required   []string
	Properties map[string]any
}

type operation struct {
	Tags        []string
	OperationID string `yaml:"operationId"`
	RequestBody struct {
		Content map[string]struct{ Example any }
	} `yaml:"requestBody"`
	Responses map[string]struct {
		Content map[string]struct{ Example any }
	}
}

func readSpec(t *testing.T) (spec struct {
	Paths      map[string]map[string]operation
	Components struct{ Schemas map[string]schema }
}) {
	t.Helper()
	b, err := os.ReadFile("../handlers/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, &spec); err != nil {
		t.Fatal(err)
	}
	return spec
}

// Every example in the API documentation is sent to the real server, and every
// field in an example answer has to be in the real one.
func TestDocumentedExamplesWork(t *testing.T) {
	a := newAccount(t)
	svc := a.service(t, good.port, nil)
	form, path := a.form(t, M{"accept_files": true})
	if code, body := submit(t, path, map[string]string{"name": "Asha", "email": "asha@example.com", "message": "Hi"}, upload{"file", "notes.txt", "x"}); code != 200 {
		t.Fatal(code, body)
	}
	file := a.inbox(t, "")[0].(M)["files"].([]any)[0].(M)["id"].(string)
	template := a.tmpl(t, "<p>x</p>", nil)
	email := a.send(t, M{"template_id": template, "service_id": svc["id"], "to_email": "customer@example.com"})
	a.wait(t, email, "sent")
	exec1(t, "UPDATE email_logs SET error_message='x' WHERE id=$1", email)
	a.do(t, 201, "POST", "/api/v1/suppressions", M{"email": "leo@example.com", "reason": "unsubscribe"})
	a.do(t, 202, "POST", "/api/v1/submissions/"+a.inbox(t, "")[0].(M)["id"].(string)+"/replies", M{"body": "Hello"})
	batch := a.do(t, 202, "POST", "/api/v1/email/send-bulk", M{"template_id": template, "recipients": []M{{"email": "x@example.com"}}})["data"].(M)["batch_id"].(string)
	contact := a.do(t, 201, "POST", "/api/v1/contacts", M{"email": "first@example.com", "name": "Asha", "tags": []string{"vip"}})["id"].(string)
	blocked := a.do(t, 201, "POST", "/api/v1/suppressions", M{"email": "old@example.com", "reason": "manual"})["id"].(string)
	real := strings.NewReplacer("5f0c…", template, "9b1e…", email, "c41d…", form, "e20f…", contact, "a07b…", blocked, "71aa…", batch,
		"3c7a…", a.inbox(t, "")[0].(M)["id"].(string))

	run := func(method, path string, op operation) {
		id := map[string]string{"Emails": email, "Templates": template, "Contacts": contact, "Messages": a.inbox(t, "")[0].(M)["id"].(string), "Blocked addresses": blocked}[op.Tags[0]]
		url := "/api/v1" + strings.NewReplacer("{id}", id, "{file}", file, "{key}", strings.TrimPrefix(formPath(t, form), "/api/v1/f/")).Replace(path)
		if op.OperationID == "cancelEmail" {
			later := a.send(t, M{"template_id": template, "to_email": "later@example.com", "schedule_at": "2099-01-01T00:00:00Z"})
			url = "/api/v1/emails/" + later + "/cancel"
		}
		var body any
		if ex := op.RequestBody.Content["application/json"].Example; ex != nil {
			b, _ := json.Marshal(ex)
			if err := json.Unmarshal([]byte(real.Replace(string(b))), &body); err != nil {
				t.Fatal(err)
			}
		}
		if op.OperationID == "createSuppression" {
			body.(M)["email"] = "new@example.com" // leo is blocked already
		}
		code, got, _ := call(t, strings.ToUpper(method), url, body, "Authorization", a.auth())
		want, ok := op.Responses[fmt.Sprint(code)]
		if !ok || code >= 300 {
			t.Errorf("%s: %s %s answered %d %v", op.OperationID, method, url, code, got)
			return
		}
		b, _ := json.Marshal(want.Content["application/json"].Example)
		var example any
		_ = json.Unmarshal(b, &example)
		sameFields(t, op.OperationID, example, got)
	}

	spec := readSpec(t)
	paths := make([]string, 0, len(spec.Paths))
	for p := range spec.Paths {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	for _, method := range []string{"get", "post", "put", "patch", "delete"} {
		for _, p := range paths {
			if op, ok := spec.Paths[p][method]; ok {
				run(method, p, op)
			}
		}
	}

	if got := must(t, 200, "GET", "/api/v1/openapi.json", nil); got["openapi"] != "3.1.0" {
		t.Fatal(got)
	}
}

func formPath(t *testing.T, id string) string {
	t.Helper()
	var key string
	if err := db.QueryRow("SELECT form_key FROM forms WHERE id=$1", id).Scan(&key); err != nil {
		t.Fatal(err)
	}
	return "/api/v1/f/" + key
}

func sameFields(t *testing.T, at string, want, got any) {
	t.Helper()
	switch w := want.(type) {
	case M:
		g, ok := got.(M)
		if !ok {
			t.Errorf("%s: want an object, got %v", at, got)
			return
		}
		for k, v := range w {
			if _, ok := g[k]; !ok {
				t.Errorf("%s.%s is documented but not in the answer: %v", at, k, g)
				continue
			}
			sameFields(t, at+"."+k, v, g[k])
		}
	case []any:
		g, _ := got.([]any)
		if len(w) > 0 && len(g) == 0 {
			t.Errorf("%s: the answer is empty", at)
		} else if len(w) > 0 {
			sameFields(t, at+"[0]", w[0], g[0])
		}
	}
}

// The documented fields have to be fields that the server reads.
func TestDocumentedFieldsExist(t *testing.T) {
	types := map[string]any{"EmailRequest": models.EmailRequest{}, "EmailAttachment": models.EmailAttachment{}, "EmailRecipient": models.EmailRecipient{},
		"BulkEmailRequest": models.BulkEmailRequest{}, "CreateTemplateRequest": models.CreateTemplateRequest{}, "UpdateTemplateRequest": models.UpdateTemplateRequest{},
		"CreateContactRequest": models.CreateContactRequest{}, "UpdateContactRequest": models.UpdateContactRequest{}, "CreateSuppressionRequest": models.CreateSuppressionRequest{}}
	for name, s := range readSpec(t).Components.Schemas {
		v, ok := types[name]
		if !ok {
			t.Errorf("%s has no type to compare with", name)
			continue
		}
		fields := map[string]bool{}
		for f := range reflect.TypeOf(v).Fields() {
			json, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			fields[json] = true
			if required := strings.HasPrefix(f.Tag.Get("binding"), "required"); required != slices.Contains(s.Required, json) {
				t.Errorf("%s.%s: required is %v in the code", name, json, required)
			}
		}
		for p := range s.Properties {
			if !fields[p] {
				t.Errorf("%s.%s doesn't exist", name, p)
			}
		}
	}
}

func TestSendingOwnContent(t *testing.T) {
	a := newAccount(t)
	a.service(t, good.port, nil)
	id := a.send(t, M{"to_email": "own@example.com", "subject": "Hi\r\nBcc: x@example.com", "html": "<p>{{ not a variable }}</p>", "text": "plain {{x}}"})
	a.wait(t, id, "sent")
	m := good.to("own@example.com")[0].data
	if !strings.Contains(m, "{{ not a variable }}") || !strings.Contains(m, "plain {{x}}") || strings.Contains(m, "\nBcc:") {
		t.Fatal(m)
	}
	for want, body := range map[string]M{
		"Template_id is required, or subject with html or text": {"to_email": "a@example.com"},
		"Subject is required":               {"to_email": "a@example.com", "text": "x"},
		"Send template_id or your own html": {"to_email": "a@example.com", "text": "x", "template_id": a.tmpl(t, "x", nil)},
		"to_email must be an email address": {"to_email": "a", "text": "x"},
	} {
		if e := a.do(t, 400, "POST", "/api/v1/email/send", body)["error"].(string); !strings.Contains(e, want) {
			t.Errorf("got %q, want %q", e, want)
		}
	}
}

// The JavaScript package has its own tests in sdk/javascript. This one checks
// that it agrees with the real server.
func TestJavaScriptPackage(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	a := newAccount(t)
	a.service(t, good.port, nil)
	form, _ := a.form(t, nil)
	key := a.do(t, 201, "POST", "/api/v1/api-keys", M{"name": "js", "permissions": []string{"full"}})["data"].(M)["private_key"].(string)
	const script = `
		import { LeapMailr, submitForm } from './index.js';
		const { URL_, KEY, TEMPLATE, FORM } = process.env;
		const mail = new LeapMailr(KEY, { url: URL_ });
		const once = { to: { email: 'js@example.com', name: 'J' }, template: TEMPLATE, data: { name: 'Asha' }, idempotencyKey: 'k1', attachments: [{ filename: 'a.txt', type: 'text/plain', content: new Uint8Array([104, 105]) }] };
		const a = await mail.send(once), b = await mail.send(once);
		if (a.id !== b.id) throw new Error('sent twice');
		const later = await mail.send({ to: 'later@example.com', subject: 's', html: '<b>x</b>', sendAt: new Date(Date.now() + 1e8) });
		if (later.status !== 'scheduled') throw new Error(later.status);
		await mail.cancel(later.id);
		if ((await mail.get(later.id)).status !== 'canceled') throw new Error('not canceled');
		const many = await mail.sendMany({ template: TEMPLATE, to: ['m1@example.com', 'm1@example.com'] });
		if (many.ids.length !== 1 || many.skipped[0].reason !== 'duplicate') throw new Error(JSON.stringify(many));
		if (typeof (await mail.request('GET', '/contacts')).total !== 'number') throw new Error('no contacts');
		const refused = await mail.send({ to: 'nope', subject: 's', text: 't' }).catch((e) => e);
		if (refused.status !== 400 || refused.message !== 'to_email must be an email address') throw refused;
		await submitForm(FORM, { email: 'v@example.com', message: 'from js' }, { url: URL_ });
		console.log(a.id);`
	cmd := exec.Command(node, "--input-type=module", "-e", script)
	cmd.Dir = "../sdk/javascript"
	cmd.Env = append(os.Environ(), "URL_="+base, "KEY="+key, "TEMPLATE="+a.tmpl(t, "<p>Hello {{name}}</p>", nil), "FORM="+strings.TrimPrefix(formPath(t, form), "/api/v1/f/"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	a.wait(t, strings.TrimSpace(string(out)), "sent")
	if m := good.to("js@example.com")[0].data; !strings.Contains(m, "Hello Asha") || !strings.Contains(m, "aGk=") {
		t.Fatal(m)
	}
	if len(a.inbox(t, "")) != 1 {
		t.Fatal("the form message is missing")
	}
}
