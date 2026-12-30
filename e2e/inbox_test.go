package e2e

import (
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if ok() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal(what)
}

func (a account) inbox(t *testing.T, query string) []any {
	t.Helper()
	return a.do(t, 200, "GET", "/api/v1/submissions"+query, nil)["submissions"].([]any)
}

func (a account) form(t *testing.T, extra M) (string, string) {
	t.Helper()
	b := M{"name": "Contact", "to_email": "leads@example.com"}
	for k, v := range extra {
		b[k] = v
	}
	f := a.do(t, 201, "POST", "/api/v1/forms", b)
	return f["id"].(string), "/api/v1/f/" + f["form_key"].(string)
}

func alerts(t *testing.T, a account) []any {
	t.Helper()
	return a.do(t, 200, "GET", "/api/v1/alerts", nil)["alerts"].([]any)
}

func TestInboxKeepsAMessageThatCannotBeEmailed(t *testing.T) {
	a := newAccount(t)
	_, path := a.form(t, M{"to_email": "nolead@example.com"})
	// There is no provider at all, and the visitor still gets through.
	must(t, 200, "POST", path, M{"name": "Asha", "email": "asha@example.com", "message": "100% sure_"})
	row := a.inbox(t, "")[0].(M)
	if row["name"] != "Asha" || row["email"] != "asha@example.com" || row["fields"].(M)["message"] != "100% sure_" || !strings.Contains(row["problem"].(string), "email service") || row["email_id"] != nil {
		t.Fatalf("%v", row)
	}
	open := alerts(t, a)
	if len(open) != 1 || open[0].(M)["kind"] != "form" {
		t.Fatalf("%v", open)
	}
	id := "/api/v1/submissions/" + row["id"].(string) + "/send"
	a.do(t, 400, "POST", id, nil)

	// Once a provider exists it can be sent again, which closes the alert.
	a.service(t, good.port, nil)
	a.do(t, 202, "POST", id, nil)
	one(t, good, "nolead@example.com")
	eventually(t, "the alert stayed open", func() bool { return len(alerts(t, a)) == 0 })
	if row = a.inbox(t, "")[0].(M); row["email_status"] != "sent" || row["problem"] != "" {
		t.Fatalf("%v", row)
	}
}

func TestInboxFiltersAndActions(t *testing.T) {
	a, b := newAccount(t), newAccount(t)
	a.service(t, good.port, nil)
	formA, pathA := a.form(t, M{"name": "A", "keep_days": 0})
	formB, pathB := a.form(t, M{"name": "B"})
	must(t, 200, "POST", pathA, M{"name": "One", "message": "blue 100%"})
	must(t, 200, "POST", pathA, M{"name": "Two", "message": "=HYPERLINK(\"http://x\")", "phone": "+91 98 76"})
	must(t, 200, "POST", pathB, M{"name": "Three", "message": "green"})
	must(t, 400, "POST", pathB, M{"a": strings.Repeat("x", 19000), "b": strings.Repeat("x", 19000), "c": strings.Repeat("x", 19000), "d": strings.Repeat("x", 19000)})

	for q, want := range map[string]int{"": 3, "?form_id=" + formA: 2, "?search=BLUE": 1, "?search=100%25": 1, "?search=%25": 1, "?search=message": 0, "?view=unread": 3, "?view=spam": 0, "?limit=1": 1} {
		if n := len(a.inbox(t, q)); n != want {
			t.Fatalf("%q: %d, want %d", q, n, want)
		}
	}
	ids := []string{}
	for _, r := range a.inbox(t, "") {
		ids = append(ids, r.(M)["id"].(string))
	}
	// Another account sees and changes nothing.
	if len(b.inbox(t, "")) != 0 || len(b.inbox(t, "?form_id="+formA)) != 0 {
		t.Fatal("another account can read the inbox")
	}
	b.do(t, 204, "PATCH", "/api/v1/submissions", M{"ids": ids, "action": "delete"})
	b.do(t, 404, "POST", "/api/v1/submissions/"+ids[0]+"/send", nil)

	change := func(id, action string) {
		a.do(t, 204, "PATCH", "/api/v1/submissions", M{"ids": []string{id}, "action": action})
	}
	change(ids[0], "read")
	change(ids[1], "spam")
	if n := a.do(t, 200, "GET", "/api/v1/alerts", nil)["unread"]; n != float64(1) {
		t.Fatalf("unread %v", n)
	}
	if len(a.inbox(t, "")) != 2 || len(a.inbox(t, "?view=spam")) != 1 {
		t.Fatal("spam is not kept apart")
	}
	change(ids[1], "not_spam")
	change(ids[0], "unread")
	a.do(t, 400, "PATCH", "/api/v1/submissions", M{"ids": ids, "action": "burn"})

	req, _ := http.NewRequest("GET", base+"/api/v1/submissions/export?form_id="+formA, nil)
	req.Header.Set("Authorization", a.auth())
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	csv := string(raw)
	if !strings.HasPrefix(csv, "Received (UTC),Form,message,name,phone\n") || !strings.Contains(csv, `"'=HYPERLINK(`) || !strings.Contains(csv, ",+91 98 76\n") || strings.Contains(csv, "green") {
		t.Fatal(csv)
	}

	if count(t, "SELECT keep_days FROM forms WHERE id=$1", formA) != 0 || count(t, "SELECT keep_days FROM forms WHERE id=$1", formB) != 365 {
		t.Fatal("wrong time to keep messages")
	}
	a.do(t, 204, "DELETE", "/api/v1/forms/"+formA, nil)
	if count(t, "SELECT count(*) FROM form_submissions WHERE form_id=$1", formA) != 0 {
		t.Fatal("messages outlived their form")
	}
}

func TestProviderAlert(t *testing.T) {
	broken := newMailServer()
	broken.set(func(stage, _ string) string {
		if stage == "auth" {
			return "535 5.7.8 bad credentials"
		}
		return ""
	})
	a := newAccount(t)
	main := a.service(t, broken.port, M{"name": "Main", "is_default": true})
	a.service(t, backup.port, M{"name": "Spare", "failover_priority": 1})
	tpl := a.tmpl(t, "<p>x</p>", nil)
	send := func(to string) {
		a.wait(t, a.send(t, M{"template_id": tpl, "to_email": to, "service_id": main["id"], "template_params": M{"name": "x"}}), "sent")
	}
	send("one@example.com")
	open := alerts(t, a)
	if len(open) != 1 || open[0].(M)["title"] != "Main is not delivering" || !strings.Contains(open[0].(M)["message"].(string), "backup is tried") || !strings.Contains(open[0].(M)["message"].(string), "535") {
		t.Fatalf("%v", open)
	}
	// The address isn't verified, so the owner hears through the working provider, once.
	if head, p := parts(t, one(t, backup, a.email).data); head.Get("Subject") != "Main is not delivering" || !strings.Contains(p["text/plain"], "http://app.test/dashboard/services") {
		t.Fatalf("%v %v", head, p)
	}
	send("two@example.com")
	time.Sleep(500 * time.Millisecond)
	if n := len(backup.to(a.email)); n != 1 || len(alerts(t, a)) != 1 {
		t.Fatalf("%d alert emails", n)
	}
	broken.set(nil)
	send("three@example.com")
	eventually(t, "no word that it works again", func() bool {
		return len(alerts(t, a)) == 0 && len(backup.to(a.email))+len(broken.to(a.email)) == 2
	})
}

func TestProviderAlertNeedsAPattern(t *testing.T) {
	flaky := newMailServer()
	flaky.set(func(stage, _ string) string {
		if stage == "connect" {
			return "hangup"
		}
		return ""
	})
	a := newAccount(t)
	a.do(t, 200, "PUT", "/api/v1/alerts/settings", M{"email": false})
	a.service(t, flaky.port, M{"name": "Flaky"})
	tpl := a.tmpl(t, "<p>x</p>", nil)
	id := a.send(t, M{"template_id": tpl, "to_email": "x@example.com", "template_params": M{"name": "x"}})
	a.wait(t, id, "retrying")
	if n := len(alerts(t, a)); n != 0 && count(t, "SELECT count(*) FROM email_attempts WHERE email_log_id=$1", id) < 3 {
		t.Fatal("one failure raised an alert")
	}
	eventually(t, "no alert after three failures", func() bool { return len(alerts(t, a)) == 1 })
	alert := alerts(t, a)[0].(M)
	if !strings.Contains(alert["message"].(string), "no backup") {
		t.Fatalf("%v", alert)
	}
	newAccount(t).do(t, 404, "POST", "/api/v1/alerts/"+alert["id"].(string)+"/dismiss", nil)
	if count(t, "SELECT count(*) FROM alerts WHERE user_id=$1 AND emailed_at IS NOT NULL", a.id) != 0 {
		t.Fatal("emailed although turned off")
	}
	flaky.set(nil)
	a.wait(t, id, "sent", "failed")
}
