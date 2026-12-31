package e2e

import (
	"net/url"
	"strings"
	"testing"
)

// connectGmail is a trip to Google with a project in the request.
func connectGmail(t *testing.T, a account, who M, allow bool) string {
	t.Helper()
	code, out, h := call(t, "POST", "/api/v1/google/gmail", M{}, "Authorization", a.auth())
	if code != 200 {
		t.Fatal(code, out)
	}
	q := query(t, out["url"].(string))
	if !strings.Contains(q.Get("scope"), "gmail.send") || strings.Contains(q.Get("scope"), "mail.google.com") {
		t.Fatal(q.Get("scope"))
	}
	google.set(func() {
		google.person, google.challenge, google.scope = who, q.Get("code_challenge"), q.Get("scope")
		if !allow {
			google.scope = "openid email profile"
		}
	})
	_, _, back := call(t, "GET", "/api/v1/auth/google/callback?code=c&state="+q.Get("state"), nil, "Cookie", cookies(h))
	return strings.TrimPrefix(back.Get("Location"), "http://app.test")
}

func TestGmailWithAButton(t *testing.T) {
	a := newAccount(t)
	if a.do(t, 200, "GET", "/api/v1/google", nil)["gmail"] != false {
		t.Fatal("offered before Google approved it")
	}
	a.do(t, 503, "POST", "/api/v1/google/gmail", M{})

	boss := newAccount(t)
	exec1(t, "UPDATE users SET email_verified = true WHERE id = $1", boss.id)
	withServer(t, "ADMIN_EMAILS="+boss.email)
	if boss.do(t, 200, "GET", "/api/v1/google", nil)["gmail"] != true {
		t.Fatal("the person who runs the server can't try it")
	}
	withServer(t, "GMAIL_SENDING=true")

	address := unique("mia") + "@gmail.com"
	mia := person("s", strings.ToUpper(address[:1])+address[1:], true)
	services := func() []any { return a.do(t, 200, "GET", "/api/v1/email-services", nil)["services"].([]any) }
	if to := connectGmail(t, a, mia, false); to != "/dashboard/services?error=refused" || len(services()) != 0 {
		t.Fatal(to)
	}
	// Google knows this address, but doesn't run its mailbox.
	if to := connectGmail(t, a, person("s", "mia@elsewhere.example", true), true); to != "/dashboard/services?error=unverified" {
		t.Fatal(to)
	}
	for range 2 { // the second time repairs the first
		if to := connectGmail(t, a, mia, true); to != "/dashboard/services?done=1" || len(services()) != 1 {
			t.Fatal(to, services())
		}
	}
	svc := services()[0].(M)
	if svc["from_email"] != address || svc["from_name"] != "Mia Wong" || svc["is_default"] != true || svc["webhook_url"] != nil || svc["sender_problem"] != nil && svc["sender_problem"] != "" {
		t.Fatalf("%v", svc)
	}
	if count(t, "SELECT count(*) FROM email_services WHERE user_id=$1 AND configuration LIKE '%lasting%'", a.id) != 0 {
		t.Fatal("the token is stored in plain text")
	}
	path := "/api/v1/email-services/" + svc["id"].(string)
	a.do(t, 400, "PUT", path, M{"configuration": M{"email": "victim@gmail.com", "refresh_token": "x"}})
	a.do(t, 400, "POST", "/api/v1/email-services", M{"name": "x", "provider": "gmail", "from_email": "victim@gmail.com", "configuration": M{"email": "victim@gmail.com", "refresh_token": "x"}})

	tmpl := a.tmpl(t, "<p>Hello</p>", nil)
	id := a.send(t, M{"template_id": tmpl, "to_email": "reader@example.com"})
	a.wait(t, id, "sent")
	var mail string
	google.set(func() { mail = google.mail[len(google.mail)-1] })
	if !strings.Contains(mail, "From: \"Mia Wong\" <"+address+">") || !strings.Contains(mail, "To: <reader@example.com>") {
		t.Fatal(mail)
	}
	if r := a.do(t, 200, "POST", path+"/test", M{"to_email": "me@example.com"}); r["success"] != true {
		t.Fatalf("%v", r)
	}
	a.do(t, 400, "POST", "/api/v1/email/send", M{"template_id": tmpl, "to_email": "reader@example.com", "from_email": "someone@gmail.com"})

	// What Google's answers mean.
	fails := func(status int, want string) M {
		t.Helper()
		google.set(func() { google.gmail = status })
		id := a.send(t, M{"template_id": tmpl, "to_email": "reader@example.com"})
		e := a.wait(t, id, want)
		google.set(func() { google.gmail = 0 })
		return M{"id": id, "error": e["error_message"]}
	}
	fails(400, "failed")
	fails(502, "unconfirmed") // it may have gone out
	a.wait(t, fails(429, "retrying")["id"].(string), "sent")

	google.set(func() { google.revoked = true })
	id = a.send(t, M{"template_id": tmpl, "to_email": "reader@example.com"})
	eventually(t, "no alert", func() bool { return len(alerts(t, a)) == 1 })
	google.set(func() { google.revoked = false })
	if to := connectGmail(t, a, mia, true); to != "/dashboard/services?done=1" || len(alerts(t, a)) != 0 {
		t.Fatal(to, alerts(t, a))
	}
	a.wait(t, id, "sent")

	// Google ends everything at once, so Drive has to go too before it is told.
	ended := func() (n int) { google.set(func() { n = google.ended }); return }
	trip(t, &a, "/api/v1/backups/connect", mia)
	before := ended()
	a.do(t, 200, "DELETE", path, nil)
	if ended() != before {
		t.Fatal("deleting Gmail broke the Drive backups")
	}
	a.do(t, 200, "DELETE", "/api/v1/backups/connect", nil)
	if ended() != before+1 {
		t.Fatal("access was not ended")
	}
	connectGmail(t, a, mia, true)
	a.do(t, 204, "DELETE", "/api/v1/account", M{"password": password})
	if ended() != before+2 {
		t.Fatal("access outlived the account")
	}
}

func query(t *testing.T, address string) url.Values {
	t.Helper()
	u, err := url.Parse(address)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}
