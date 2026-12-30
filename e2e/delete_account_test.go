package e2e

import (
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
)

// find searches every column of every table and names the tables with a match.
func find(t *testing.T, words ...string) map[string]int {
	t.Helper()
	rows, err := db.Query("SELECT tablename FROM pg_tables WHERE schemaname = 'public'")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var tables []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, name)
	}
	found := map[string]int{}
	for _, table := range tables {
		for _, w := range words {
			if n := count(t, "SELECT count(*) FROM "+table+" x WHERE strpos(lower(x::text), lower($1)) > 0", w); n > 0 {
				found[table] += n
			}
		}
	}
	return found
}

// fill uses every feature, so that every table has something of this account.
func (a account) fill(t *testing.T, mark string) {
	t.Helper()
	svc := a.service(t, good.port, M{"name": mark})
	a.service(t, backup.port, M{"name": mark, "failover_priority": 1})
	a.do(t, 201, "POST", "/api/v1/projects", M{"name": mark})
	tpl := a.tmpl(t, `<p>`+mark+` <a href="https://example.com/x">link</a></p>`, nil)
	a.do(t, 200, "PUT", "/api/v1/templates/"+tpl, M{"subject": "changed " + mark}) // keeps a revision
	id := a.send(t, M{"template_id": tpl, "to_email": mark + "@example.com", "service_id": svc["id"], "enable_tracking": true, "template_params": M{"name": mark}})
	a.wait(t, id, "sent")
	_, p := parts(t, one(t, good, mark+"@example.com").data)
	for _, part := range strings.Split(p["text/html"], `"`) {
		if u, err := url.Parse(part); err == nil && strings.Contains(u.Path, "/track/") {
			call(t, "GET", u.Path, nil)
		}
	}
	a.send(t, M{"template_id": tpl, "to_email": "later-" + mark + "@example.com", "schedule_at": time.Now().Add(time.Hour).Format(time.RFC3339), "template_params": M{"name": "x"}})
	a.do(t, 201, "POST", "/api/v1/suppressions", M{"email": "no-" + mark + "@example.com", "reason": "manual"})
	a.do(t, 201, "POST", "/api/v1/contacts", M{"email": "c-" + mark + "@example.com", "name": mark})
	a.do(t, 201, "POST", "/api/v1/captcha", M{"provider": "hcaptcha", "site_key": mark, "secret_key": "k"})
	a.do(t, 201, "POST", "/api/v1/autoreplies", M{"name": mark, "subject": "We got it", "body": "<p>Thanks</p>"})
	form, path := a.form(t, M{"name": mark, "to_email": "no-" + mark + "@example.com"}) // blocked, so it raises an alert
	a.destination(t, form, "webhook", "http://127.0.0.1:9/"+mark)
	must(t, 200, "POST", path, M{"email": "v-" + mark + "@example.com", "message": mark})
	eventually(t, "no alert", func() bool { return len(alerts(t, a)) == 1 })
	a.do(t, 201, "POST", "/api/v1/api-keys", M{"name": mark})
	must(t, 401, "POST", "/api/v1/auth/login", M{"email": a.email, "password": "wrong"})
}

func TestDeleteAccountLeavesNothingBehind(t *testing.T) {
	a, neighbor := newAccount(t), newAccount(t)
	mark, other := unique("zz"), unique("yy")
	a.fill(t, mark)
	neighbor.fill(t, other)
	trip(t, &a, "/api/v1/backups/connect", person(unique("drive"), mark+"@gmail.com", true))

	before := find(t, a.id, a.email, mark)
	for _, table := range []string{"email_logs", "email_jobs", "form_submissions", "alerts", "audit_logs", "template_revisions", "drive_connections", "form_destinations", "forwards", "sender_domains"} {
		if before[table] == 0 {
			t.Errorf("the test put nothing in %s", table)
		}
	}
	trackings := count(t, "SELECT count(*) FROM email_trackings")
	links := count(t, "SELECT count(*) FROM tracked_links")
	kept := find(t, neighbor.id, neighbor.email, other)

	a.do(t, 400, "DELETE", "/api/v1/account", M{})
	a.do(t, 400, "DELETE", "/api/v1/account", M{"password": "wrong"})
	a.do(t, 200, "GET", "/api/v1/profile", nil)
	a.do(t, 204, "DELETE", "/api/v1/account", M{"password": password})

	if left := find(t, a.id, a.email, mark); len(left) != 0 {
		t.Fatalf("still in the database: %v", left)
	}
	if n := count(t, "SELECT count(*) FROM email_trackings"); n != trackings-1 {
		t.Fatalf("trackings: %d, had %d", n, trackings)
	}
	if n := count(t, "SELECT count(*) FROM tracked_links"); n != links-1 {
		t.Fatalf("links: %d, had %d", n, links)
	}
	if now := find(t, neighbor.id, neighbor.email, other); len(now) != len(kept) || now["email_logs"] != kept["email_logs"] || now["templates"] != kept["templates"] {
		t.Fatalf("another account changed: %v, was %v", now, kept)
	}
	a.do(t, 401, "GET", "/api/v1/profile", nil)
	must(t, 401, "POST", "/api/v1/auth/login", M{"email": a.email, "password": password})
	// The address is free again.
	must(t, 201, "POST", "/api/v1/auth/register", M{"email": a.email, "password": password, "first_name": "New", "last_name": "Start"})
}

func TestDeleteAccountWithGoogle(t *testing.T) {
	a, b := newAccount(t), newAccount(t)
	mine := unique("sub")
	trip(t, &a, "/api/v1/google/link", person(mine, "a@gmail.com", true))
	if to, _ := trip(t, &a, "/api/v1/google/confirm", person(unique("sub"), "a@gmail.com", true)); to != "/dashboard/settings/security?error=other" {
		t.Fatal(to)
	}
	to, _ := trip(t, &a, "/api/v1/google/confirm", person(mine, "a@gmail.com", true))
	ticket, ok := strings.CutPrefix(to, "/dashboard/settings/security#delete=")
	if !ok {
		t.Fatal(to)
	}
	b.do(t, 400, "DELETE", "/api/v1/account", M{"ticket": ticket}) // someone else's
	to, _ = trip(t, &a, "/api/v1/google/confirm", person(mine, "a@gmail.com", true))
	ticket = strings.TrimPrefix(to, "/dashboard/settings/security#delete=")
	a.do(t, 204, "DELETE", "/api/v1/account", M{"ticket": ticket})
	b.do(t, 200, "GET", "/api/v1/profile", nil)
	a.do(t, 401, "GET", "/api/v1/profile", nil)
}

func TestDeleteAccountNeedsTheSecondStep(t *testing.T) {
	a := newAccount(t)
	secret := a.do(t, 200, "POST", "/api/v1/mfa/setup", M{"password": password})["secret"].(string)
	code, _ := totp.GenerateCode(secret, time.Now())
	a.do(t, 200, "POST", "/api/v1/mfa/verify-setup", M{"code": code})
	a.do(t, 400, "DELETE", "/api/v1/account", M{"password": password})
	for range 5 {
		a.do(t, 400, "DELETE", "/api/v1/account", M{"password": "guess", "code": code})
	}
	a.do(t, 400, "DELETE", "/api/v1/account", M{"password": password, "code": code}) // locked after too many guesses
	if _, err := db.Exec("UPDATE users SET locked_until = NULL, failed_login_attempts = 0 WHERE id = $1", a.id); err != nil {
		t.Fatal(err)
	}
	a.do(t, 204, "DELETE", "/api/v1/account", M{"password": password, "code": code})
}

// Some tables are empty in the test above, so check that each one is listed.
func TestEveryTableIsCoveredByAccountDeletion(t *testing.T) {
	source, err := os.ReadFile("../erasure/erasure.go")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := db.Query("SELECT tablename FROM pg_tables WHERE schemaname = 'public'")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		if table != "applied_migrations" && !strings.Contains(string(source), `{"`+table+`", `) {
			t.Errorf("deleting an account leaves %s behind: add it to erasure.go", table)
		}
	}
}
