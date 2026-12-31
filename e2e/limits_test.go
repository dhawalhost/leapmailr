package e2e

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// withServer restarts the server with other settings for one test.
func withServer(t *testing.T, settings ...string) {
	t.Helper()
	restart := func() {
		_ = proc.Process.Kill()
		_ = proc.Wait()
		start()
	}
	usual := env
	env = append(append([]string{}, env...), settings...)
	restart()
	t.Cleanup(func() { env = usual; restart() })
}

func exec1(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestNewAccountsStartSmall(t *testing.T) {
	boss, a, fake := newAccount(t), newAccount(t), newAccount(t)
	exec1(t, "UPDATE users SET email_verified = true WHERE id = $1", boss.id)
	withServer(t, "SENDING_LIMITS=true", "ADMIN_EMAILS= "+strings.ToUpper(boss.email)+", "+fake.email)
	svc, tmpl := a.service(t, good.port, nil), a.tmpl(t, "<p>x</p>", nil)
	allowance := func(a account) M { return a.do(t, 200, "GET", "/api/v1/alerts", nil)["account"].(M) }
	if got := allowance(a); got["limit"] != 100.0 || got["used"] != 0.0 {
		t.Fatalf("%v", got)
	}

	// Only a verified admin sees accounts, and never with an API key.
	if a.do(t, 200, "GET", "/api/v1/alerts", nil)["admin"] != false || boss.do(t, 200, "GET", "/api/v1/alerts", nil)["admin"] != true {
		t.Fatal("wrong admin")
	}
	for _, x := range []account{a, fake} {
		x.do(t, 404, "GET", "/api/v1/accounts", nil)
		x.do(t, 404, "PUT", "/api/v1/accounts/"+a.id+"/limit", M{"limit": 0})
		x.do(t, 404, "POST", "/api/v1/accounts/"+a.id+"/resume", nil)
	}
	row := func() M {
		t.Helper()
		l := boss.do(t, 200, "GET", "/api/v1/accounts?search="+a.email, nil)
		if l["total"] != 1.0 {
			t.Fatalf("%v", l)
		}
		return l["accounts"].([]any)[0].(M)
	}
	if row()["limit"] != 100.0 || strings.Contains(fmt.Sprint(row()), "assword") {
		t.Fatalf("%v", row())
	}

	limit := "/api/v1/accounts/" + a.id + "/limit"
	boss.do(t, 204, "PUT", limit, M{"limit": 2})
	send := M{"template_id": tmpl, "service_id": svc["id"], "to_email": "l1@example.com"}
	three := M{"template_id": tmpl, "service_id": svc["id"], "recipients": []M{{"email": "l1@example.com"}, {"email": "l2@example.com"}, {"email": "l3@example.com"}}}
	if e := a.do(t, 429, "POST", "/api/v1/email/send-bulk", three)["error"].(string); !strings.Contains(e, "2 more emails") {
		t.Fatal(e)
	}
	a.do(t, 202, "POST", "/api/v1/email/send", send)
	a.do(t, 202, "POST", "/api/v1/email/send", send)
	if e := a.do(t, 429, "POST", "/api/v1/email/send", send)["error"].(string); !strings.Contains(e, "sent its 2 emails") {
		t.Fatal(e)
	}
	// A form message is never lost to the limit.
	_, path := a.form(t, nil)
	must(t, 200, "POST", path, M{"message": "over"})
	if m := a.inbox(t, "")[0].(M); !strings.Contains(fmt.Sprint(m["problem"]), "sent its 2 emails") {
		t.Fatalf("%v", m)
	}
	boss.do(t, 204, "PUT", limit, M{"limit": nil})
	a.do(t, 202, "POST", "/api/v1/email/send", send)

	// Good days raise it.
	exec1(t, `INSERT INTO email_logs (user_id, from_email, to_email, status, sent_at, created_at, metadata)
		SELECT $1, 'a@example.org', 'x@example.com', 'sent', now() - (i % 4 + 1) * interval '1 day', now() - (i % 4 + 1) * interval '1 day', '{}' FROM generate_series(1, 120) i`, fake.id)
	if got := allowance(fake); got["limit"] != 500.0 {
		t.Fatalf("%v", got)
	}
}

func TestPausedAccountsSendNothing(t *testing.T) {
	boss, a := newAccount(t), newAccount(t)
	exec1(t, "UPDATE users SET email_verified = true WHERE id = $1", boss.id)
	withServer(t, "SENDING_LIMITS=true", "ADMIN_EMAILS="+boss.email)
	app := newOtherApp(t, nil)
	svc, tmpl := a.service(t, good.port, nil), a.tmpl(t, "<p>x</p>", nil)
	form, path := a.form(t, nil)
	a.destination(t, form, "webhook", app.URL)
	hook := strings.TrimPrefix(svc["webhook_url"].(string), base)
	to := func(s string) string { return s + "-" + a.id[:8] + "@example.com" }
	send := func(who string) string {
		return a.send(t, M{"template_id": tmpl, "service_id": svc["id"], "to_email": to(who), "schedule_at": time.Now().Add(time.Hour).Format(time.RFC3339)})
	}
	exec1(t, `INSERT INTO email_logs (user_id, service_id, from_email, to_email, status, sent_at, created_at, metadata)
			SELECT $1, $2, 'a@example.org', 'u' || i || '-' || $3 || '@example.com', 'sent', now() - interval '1 hour', now() - interval '1 hour', '{}' FROM generate_series(1, 60) i`, a.id, svc["id"], a.id[:8])
	paused := func() bool { return a.do(t, 200, "GET", "/api/v1/alerts", nil)["account"].(M)["paused"] == true }
	bounce := func(n int, event string) {
		must(t, 200, "POST", hook, M{"email": to(fmt.Sprintf("u%d", n)), "event": event})
	}
	for i := 1; i <= 6; i++ {
		bounce(i, "bounced")
	}
	if paused() {
		t.Fatal("paused at 10%")
	}
	waiting, old := send("waiting"), send("old")
	bounce(7, "bounced")
	if !paused() {
		t.Fatal("not paused")
	}
	exec1(t, "UPDATE email_jobs SET run_at = now() - interval '1 minute' WHERE email_log_id = $1", waiting)
	exec1(t, "UPDATE email_jobs SET run_at = now() - interval '2 days' WHERE email_log_id = $1", old)
	if e := a.do(t, 403, "POST", "/api/v1/email/send", M{"template_id": tmpl, "service_id": svc["id"], "to_email": to("no")})["error"].(string); !strings.Contains(e, "7 of your last 6") {
		t.Fatal(e)
	}
	must(t, 200, "POST", path, M{"message": "kept"})
	if al := alerts(t, a); !strings.Contains(fmt.Sprint(al), "Sending is paused") {
		t.Fatalf("%v", al)
	}
	if l := boss.do(t, 200, "GET", "/api/v1/accounts?view=paused&search="+a.email, nil); l["total"] != 1.0 {
		t.Fatalf("%v", l)
	}
	eventually(t, "never", func() bool { return count(t, "SELECT count(*) FROM forwards WHERE user_id=$1", a.id) == 1 })
	if len(good.to(to("waiting"))) != 0 || len(app.all()) != 0 {
		t.Fatal("a paused account sent something")
	}

	boss.do(t, 204, "POST", "/api/v1/accounts/"+a.id+"/resume", nil)
	a.wait(t, waiting, "sent")
	a.wait(t, old, "canceled")
	eventually(t, "the form message is stuck", func() bool { return len(app.all()) == 1 })
	bounce(8, "bounced")
	if paused() || strings.Contains(fmt.Sprint(alerts(t, a)), "Sending is paused") {
		t.Fatal("paused again for what an admin already looked at")
	}

	// Complaints count too, each email once. An admin can also pause by hand.
	exec1(t, "UPDATE users SET resumed_at = now() - interval '2 hours' WHERE id = $1", a.id)
	exec1(t, "UPDATE email_logs SET status = 'sent' WHERE user_id = $1", a.id)
	for range 3 {
		bounce(20, "complained")
	}
	if paused() {
		t.Fatal("one complaint counted three times")
	}
	bounce(21, "complained")
	bounce(22, "complained")
	if !paused() {
		t.Fatal("complaints ignored")
	}
	boss.do(t, 204, "POST", "/api/v1/accounts/"+a.id+"/resume", nil)
	boss.do(t, 400, "POST", "/api/v1/accounts/"+a.id+"/pause", M{})
	boss.do(t, 204, "POST", "/api/v1/accounts/"+a.id+"/pause", M{"reason": "Fake shop"})
	if !strings.Contains(fmt.Sprint(a.do(t, 200, "GET", "/api/v1/alerts", nil)["account"]), "Fake shop.") {
		t.Fatal("no reason shown")
	}
	boss.do(t, 400, "POST", "/api/v1/accounts/"+boss.id+"/pause", M{"reason": "x"})
	a.do(t, 200, "GET", "/api/v1/submissions/export", nil)
}
