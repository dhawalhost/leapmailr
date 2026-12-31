package e2e

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
)

// fakeGoogle stands in for Google's sign-in, token and Drive servers.
type fakeGoogle struct {
	*httptest.Server
	mu        sync.Mutex
	person    M      // who signs in next
	challenge string // from the last trip
	scope     string
	revoked   bool
	ended     int      // times access was ended
	mail      []string // sent with the Gmail API
	gmail     int      // status to answer with, 0 for success
	files     map[string]*driveFile
	order     []string
}

type driveFile struct {
	name, parent, content string
	created               time.Time
}

func newFakeGoogle() *fakeGoogle {
	g := &fakeGoogle{files: map[string]*driveFile{}}
	g.Server = httptest.NewServer(http.HandlerFunc(g.serve))
	return g
}

func (g *fakeGoogle) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	answer := func(status int, v any) {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(v)
	}
	if r.URL.Path == "/token" {
		_ = r.ParseForm()
		if r.Form.Get("client_secret") != "test-secret" || g.revoked {
			answer(400, M{"error": "invalid_grant"})
			return
		}
		if r.Form.Get("grant_type") == "refresh_token" {
			answer(200, M{"access_token": "drive-token"})
			return
		}
		if sum := sha256.Sum256([]byte(r.Form.Get("code_verifier"))); base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
			answer(400, M{"error": "invalid_grant"})
			return
		}
		answer(200, M{"access_token": "drive-token", "refresh_token": "lasting", "scope": g.scope})
		return
	}
	if r.URL.Path == "/revoke" {
		g.ended++
		answer(200, M{})
		return
	}
	if r.Header.Get("Authorization") != "Bearer drive-token" {
		answer(401, M{"error": M{"message": "no"}})
		return
	}
	if r.URL.Path == "/v1/userinfo" {
		answer(200, g.person)
		return
	}
	if r.URL.Path == "/upload/gmail/v1/users/me/messages/send" {
		raw, _ := io.ReadAll(r.Body)
		if g.gmail != 0 {
			answer(g.gmail, M{"error": M{"message": "no luck", "errors": []M{{"reason": "x"}}}})
			return
		}
		g.mail = append(g.mail, string(raw))
		answer(200, M{"id": "1"})
		return
	}
	id := strings.TrimPrefix(r.URL.Path, "/drive/v3/files/")
	add := func(meta M, content string) {
		id := fmt.Sprintf("file%d", len(g.order)+1)
		parent := ""
		if p, ok := meta["parents"].([]any); ok {
			parent = p[0].(string)
			if g.files[parent] == nil {
				answer(404, M{"error": M{"message": "File not found"}})
				return
			}
		}
		g.files[id] = &driveFile{meta["name"].(string), parent, content, time.Now()}
		g.order = append(g.order, id)
		answer(200, M{"id": id})
	}
	switch {
	case r.Method == "POST" && r.URL.Path == "/upload/drive/v3/files":
		_, p, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		mr := multipart.NewReader(r.Body, p["boundary"])
		first, _ := mr.NextPart()
		meta := M{}
		_ = json.NewDecoder(first).Decode(&meta)
		second, _ := mr.NextPart()
		content, _ := io.ReadAll(second)
		add(meta, string(content))
	case r.Method == "POST":
		meta := M{}
		_ = json.NewDecoder(r.Body).Decode(&meta)
		add(meta, "")
	case r.Method == "GET" && r.URL.Path == "/drive/v3/files":
		list := []M{}
		for i := len(g.order) - 1; i >= 0; i-- {
			if f := g.files[g.order[i]]; f != nil && f.parent != "" && strings.Contains(r.URL.Query().Get("q"), "'"+f.parent+"'") {
				list = append(list, M{"id": g.order[i], "name": f.name, "createdTime": f.created, "size": fmt.Sprint(len(f.content))})
			}
		}
		answer(200, M{"files": list})
	case g.files[id] == nil:
		answer(404, M{"error": M{"message": "File not found"}})
	case r.Method == "DELETE":
		delete(g.files, id)
		w.WriteHeader(204)
	default:
		_, _ = io.WriteString(w, g.files[id].content)
	}
}

func (g *fakeGoogle) set(f func()) { g.mu.Lock(); defer g.mu.Unlock(); f() }

func (g *fakeGoogle) count(parent bool) (n int) {
	g.set(func() {
		for _, f := range g.files {
			if (f.parent != "") == parent {
				n++
			}
		}
	})
	return
}

func cookies(h http.Header) string {
	var out []string
	for _, c := range (&http.Response{Header: h}).Cookies() {
		if c.Value != "" {
			out = append(out, c.Name+"="+c.Value)
		}
	}
	return strings.Join(out, "; ")
}

// trip goes to Google and back, and returns where the dashboard opens next.
func trip(t *testing.T, a *account, start string, person M) (string, http.Header) {
	t.Helper()
	var address string
	var h http.Header
	if a == nil {
		_, _, h = call(t, "GET", start, nil)
		address = h.Get("Location")
	} else {
		code, out, head := call(t, "POST", start, nil, "Authorization", a.auth())
		if code != 200 {
			t.Fatalf("%s: %d %v", start, code, out)
		}
		address, h = out["url"].(string), head
	}
	u, err := url.Parse(address)
	if err != nil || u.Query().Get("client_id") != "test-client" || u.Query().Get("code_challenge") == "" {
		t.Fatalf("bad Google address %q", address)
	}
	google.set(func() {
		google.person, google.challenge, google.scope = person, u.Query().Get("code_challenge"), u.Query().Get("scope")
	})
	code, _, back := call(t, "GET", "/api/v1/auth/google/callback?code=c&state="+u.Query().Get("state"), nil, "Cookie", cookies(h))
	if code != 303 {
		t.Fatalf("callback: %d", code)
	}
	return strings.TrimPrefix(back.Get("Location"), "http://app.test"), back
}

func person(sub, email string, verified bool) M {
	return M{"sub": sub, "email": email, "email_verified": verified, "given_name": "Mia", "family_name": "Wong"}
}

func unique(name string) string {
	seq++
	return fmt.Sprintf("%s%d%d", name, seq, time.Now().UnixNano())
}

func TestGoogleSignInCreatesAndReturns(t *testing.T) {
	sub := unique("sub")
	for range 2 { // the second time finds the same account, even with a new address
		to, h := trip(t, nil, "/api/v1/auth/google", person(sub, unique("mia")+"@gmail.com", true))
		if to != "/login/google?done=1" {
			t.Fatal(to)
		}
		d := must(t, 200, "POST", "/api/v1/auth/refresh", nil, "Cookie", cookies(h))["data"].(M)
		if u := d["user"].(M); u["first_name"] != "Mia" || u["email_verified"] != true || d["csrf_token"] == "" {
			t.Fatalf("%v", d)
		}
	}
	if n := count(t, "SELECT count(*) FROM users WHERE google_sub = $1", sub); n != 1 {
		t.Fatalf("%d accounts", n)
	}
	if n := count(t, "SELECT count(*) FROM projects p JOIN users u ON u.id = p.user_id WHERE google_sub = $1", sub); n != 1 {
		t.Fatalf("%d projects", n)
	}
}

func TestGoogleNeverTakesOverAnAccount(t *testing.T) {
	address := unique("shared") + "@gmail.com"
	reg := M{"email": address, "password": password, "first_name": "Eve", "last_name": "Early"}
	d := must(t, 201, "POST", "/api/v1/auth/register", reg)["data"].(M)
	early := account{token: d["access_token"].(string)}

	// Registered by someone who never proved it is their address.
	if to, _ := trip(t, nil, "/api/v1/auth/google", person(unique("s"), address, true)); to != "/login/google?error=exists" {
		t.Fatal(to)
	}
	// That person links their own Google account, then the owner resets the password.
	eve := unique("eve")
	if to, _ := trip(t, &early, "/api/v1/google/link", person(eve, "eve@gmail.com", true)); to != "/dashboard/settings/security?done=1" {
		t.Fatal(to)
	}
	must(t, 200, "POST", "/api/v1/auth/forgot-password", M{"email": address})
	_, p := parts(t, one(t, good, address).data) // the verification email was sent first
	_ = p
	var token string
	for i := 0; i < 50 && token == ""; i++ {
		for _, m := range good.to(address) {
			if _, p := parts(t, m.data); strings.Contains(p["text/plain"], "/reset-password#token=") {
				token = strings.Fields(strings.SplitN(p["text/plain"], "#token=", 2)[1])[0]
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	must(t, 200, "POST", "/api/v1/auth/reset-password", M{"token": token, "password": password + "2"})
	if n := count(t, "SELECT count(*) FROM users WHERE google_sub = $1", eve); n != 0 {
		t.Fatal("the old Google account can still sign in")
	}
	// Now both sides have proof, so Google signs the owner in.
	if to, _ := trip(t, nil, "/api/v1/auth/google", person(unique("owner"), address, true)); to != "/login/google?done=1" {
		t.Fatal(to)
	}

	// Google does not run this mailbox, so a match is not proof enough.
	other := newAccount(t)
	if _, err := db.Exec("UPDATE users SET email_verified = true WHERE id = $1", other.id); err != nil {
		t.Fatal(err)
	}
	if to, _ := trip(t, nil, "/api/v1/auth/google", person(unique("s"), other.email, true)); to != "/login/google?error=exists" {
		t.Fatal(to)
	}
	if to, _ := trip(t, nil, "/api/v1/auth/google", person(unique("s"), unique("n")+"@gmail.com", false)); to != "/login/google?error=unverified" {
		t.Fatal(to)
	}
	// One Google account can't be linked twice.
	sub := unique("sub")
	trip(t, &other, "/api/v1/google/link", person(sub, "x@gmail.com", true))
	third := newAccount(t)
	if to, _ := trip(t, &third, "/api/v1/google/link", person(sub, "x@gmail.com", true)); to != "/dashboard/settings/security?error=taken" {
		t.Fatal(to)
	}
}

func TestGoogleAnswerMustMatchTheTrip(t *testing.T) {
	_, _, h := call(t, "GET", "/api/v1/auth/google", nil)
	u, _ := url.Parse(h.Get("Location"))
	for name, c := range map[string][2]string{
		"no cookie":   {u.Query().Get("state"), ""},
		"wrong state": {"x", cookies(h)},
		"fake cookie": {u.Query().Get("state"), "google_trip=abc"},
	} {
		_, _, back := call(t, "GET", "/api/v1/auth/google/callback?code=c&state="+c[0], nil, "Cookie", c[1])
		if !strings.HasSuffix(back.Get("Location"), "?error=expired") || strings.Contains(cookies(back), "access_token") {
			t.Fatalf("%s: %s", name, back.Get("Location"))
		}
	}
	// A code from another trip, and an answer without a person.
	google.set(func() { google.challenge = "other" })
	_, _, back := call(t, "GET", "/api/v1/auth/google/callback?code=c&state="+u.Query().Get("state"), nil, "Cookie", cookies(h))
	if !strings.HasSuffix(back.Get("Location"), "?error=failed") {
		t.Fatal(back.Get("Location"))
	}
	if to, _ := trip(t, nil, "/api/v1/auth/google", M{"email": "x@gmail.com", "email_verified": true}); to != "/login/google?error=failed" {
		t.Fatal(to)
	}
}

func TestGoogleStillAsksForTheSecondStep(t *testing.T) {
	a := newAccount(t)
	setup := a.do(t, 200, "POST", "/api/v1/mfa/setup", M{"password": password})
	code := func() string { c, _ := totp.GenerateCode(setup["secret"].(string), time.Now()); return c }
	a.do(t, 200, "POST", "/api/v1/mfa/verify-setup", M{"code": code()})
	p := person(unique("sub"), "m@gmail.com", true)
	trip(t, &a, "/api/v1/google/link", p)
	to, h := trip(t, nil, "/api/v1/auth/google", p)
	ticket, ok := strings.CutPrefix(to, "/login/google#code=")
	if !ok || strings.Contains(cookies(h), "access_token") {
		t.Fatalf("signed in without the second step: %s", to)
	}
	must(t, 400, "POST", "/api/v1/auth/google/mfa", M{"ticket": ticket, "code": "000000"})
	backup := setup["backup_codes"].([]any)[0].(string)
	must(t, 200, "POST", "/api/v1/auth/google/mfa", M{"ticket": ticket, "code": backup, "backup": true})
	must(t, 400, "POST", "/api/v1/auth/google/mfa", M{"ticket": ticket, "code": code()}) // works once
	// Guessing locks the account.
	to, _ = trip(t, nil, "/api/v1/auth/google", p)
	ticket = strings.TrimPrefix(to, "/login/google#code=")
	for range 5 {
		must(t, 400, "POST", "/api/v1/auth/google/mfa", M{"ticket": ticket, "code": "000000"})
	}
	must(t, 400, "POST", "/api/v1/auth/google/mfa", M{"ticket": ticket, "code": code()})
}

func TestDriveBackupAndRestore(t *testing.T) {
	a := newAccount(t)
	project := a.do(t, 201, "POST", "/api/v1/projects", M{"name": "Shop", "color": "#123456"})["id"].(string)
	svc := a.service(t, good.port, M{"project_id": project})["id"].(string)
	reply := a.tmpl(t, "<p>reply</p>", M{"project_id": project})
	tmpl := a.tmpl(t, "<p>restored {{name}}</p>", M{"project_id": project, "auto_reply_template_id": reply})
	form := a.do(t, 201, "POST", "/api/v1/forms", M{"name": "f", "to_email": "o@example.org", "template_id": tmpl, "service_id": svc, "project_id": project})
	if f, ok := form["form"].(M); ok {
		form = f
	}
	a.do(t, 201, "POST", "/api/v1/autoreplies", M{"name": "r", "subject": "s", "body": "b", "email_service_id": svc, "is_active": false, "trigger_on_form": true})

	app := newOtherApp(t, nil)
	a.do(t, 201, "POST", "/api/v1/forms/"+form["id"].(string)+"/destinations", M{"kind": "webhook", "name": "CRM", "address": app.URL + "/restored-hook"})

	a.do(t, 200, "PUT", "/api/v1/templates/"+tmpl, M{"design": M{"version": 1}, "sample_data": M{"name": "Asha"}})
	a.do(t, 200, "PUT", "/api/v1/projects/"+project, M{"brand": M{"accent": "#0a6b45"}})

	a.do(t, 409, "POST", "/api/v1/backups", nil)
	if to, _ := trip(t, &a, "/api/v1/backups/connect", person("d", "owner@gmail.com", true)); to != "/dashboard/settings/backups?done=1" {
		t.Fatal(to)
	}
	a.do(t, 200, "POST", "/api/v1/backups", nil)
	status := a.do(t, 200, "GET", "/api/v1/backups", nil)
	files := status["files"].([]any)
	if len(files) != 1 || status["connection"].(M)["email"] != "owner@gmail.com" {
		t.Fatalf("%v", status)
	}
	file := files[0].(M)["id"].(string)
	var content string
	google.set(func() { content = google.files[file].content })
	for _, secret := range []string{`"password"`, "127.0.0.1", "restored-hook", a.email} {
		if strings.Contains(content, secret) {
			t.Fatalf("the backup shows %s", secret)
		}
	}

	// Nothing is missing, so nothing changes.
	r := a.do(t, 200, "POST", "/api/v1/backups/"+file+"/restore", nil)["restored"].(M)
	if r["templates"] != 0.0 || r["providers"] != 0.0 {
		t.Fatalf("%v", r)
	}
	a.do(t, 204, "DELETE", "/api/v1/forms/"+form["id"].(string), nil)
	list := a.do(t, 200, "GET", "/api/v1/autoreplies", nil)["autoreplies"].([]any)
	a.do(t, 200, "DELETE", "/api/v1/autoreplies/"+list[0].(M)["id"].(string), nil)
	a.do(t, 200, "DELETE", "/api/v1/templates/"+tmpl, nil)
	a.do(t, 200, "DELETE", "/api/v1/templates/"+reply, nil)
	a.do(t, 200, "DELETE", "/api/v1/email-services/"+svc, nil)
	a.do(t, 200, "DELETE", "/api/v1/projects/"+project, nil)
	r = a.do(t, 200, "POST", "/api/v1/backups/"+file+"/restore", nil)["restored"].(M)
	want := M{"projects": 1.0, "providers": 1.0, "templates": 2.0, "forms": 1.0, "auto_replies": 1.0, "captchas": 0.0, "need_login": 0.0}
	for k, v := range want {
		if r[k] != v {
			t.Fatalf("%s: got %v, want %v (%v)", k, r[k], v, r)
		}
	}
	if n := count(t, "SELECT count(*) FROM templates t JOIN projects p ON p.user_id = t.user_id WHERE t.id = $1 AND p.id = $2 AND t.design IS NOT NULL AND t.sample_data IS NOT NULL AND p.brand IS NOT NULL", tmpl, project); n != 1 {
		t.Fatal("the design or the look was lost")
	}
	if n := count(t, "SELECT count(*) FROM auto_reply_configs WHERE user_id = $1 AND NOT is_active AND email_service_id = $2", a.id, svc); n != 1 {
		t.Fatal("the auto-reply came back turned on or without its provider")
	}
	// The same IDs work again, with the saved login.
	a.wait(t, a.send(t, M{"template_id": tmpl, "service_id": svc, "to_email": "restored@example.com"}), "sent")

	must(t, 200, "POST", "/api/v1/f/"+form["form_key"].(string), M{"message": "back"})
	eventually(t, "the form came back without its web address", func() bool { return len(app.all()) == 1 })

	// Someone else's file gives them no logins, and never touches the owner's items.
	b := newAccount(t)
	trip(t, &b, "/api/v1/backups/connect", person("e", "b@gmail.com", true))
	a.do(t, 200, "DELETE", "/api/v1/email-services/"+svc, nil)
	r = b.do(t, 200, "POST", "/api/v1/backups/"+file+"/restore", nil)["restored"].(M)
	if r["need_login"] != 1.0 || r["templates"] != 0.0 {
		t.Fatalf("%v", r)
	}
	if n := count(t, "SELECT count(*) FROM email_services WHERE user_id = $1 AND (configuration <> '' OR status <> 'inactive' OR project_id IS NOT NULL)", b.id); n != 0 {
		t.Fatal("a login or project leaked to another account")
	}
	b.do(t, 400, "POST", "/api/v1/backups/file1/restore", nil) // a folder, not a backup
	b.do(t, 404, "POST", "/api/v1/backups/nope/restore", nil)
}

func TestDriveScheduleAndDisconnect(t *testing.T) {
	a := newAccount(t)
	trip(t, &a, "/api/v1/backups/connect", person("z", "z@gmail.com", true))
	for i := 0; i < 16; i++ {
		a.do(t, 200, "POST", "/api/v1/backups", nil)
	}
	if n := len(a.do(t, 200, "GET", "/api/v1/backups", nil)["files"].([]any)); n != 14 {
		t.Fatalf("%d backups kept, want 14", n)
	}
	// The customer deletes the folder; the next backup makes a new one.
	google.set(func() { google.files = map[string]*driveFile{} })
	a.do(t, 200, "POST", "/api/v1/backups", nil)
	if google.count(false) != 1 || google.count(true) != 1 {
		t.Fatal("no new folder")
	}
	// The customer removes LeapMailr in their Google account.
	google.set(func() { google.revoked = true })
	a.do(t, 502, "POST", "/api/v1/backups", nil)
	google.set(func() { google.revoked = false })
	c := a.do(t, 200, "GET", "/api/v1/backups", nil)["connection"].(M)
	if c["next_run_at"] != nil || !strings.Contains(c["last_error"].(string), "Connect your Drive again") {
		t.Fatalf("%v", c)
	}
	a.do(t, 200, "DELETE", "/api/v1/backups/connect", nil)
	if s := a.do(t, 200, "GET", "/api/v1/backups", nil); s["connection"] != nil || s["enabled"] != true {
		t.Fatalf("%v", s)
	}
	if google.count(true) != 1 {
		t.Fatal("disconnecting deleted the customer's backups")
	}
	// Drive access that was not ticked on Google's page is refused.
	b := newAccount(t)
	_, out, h := call(t, "POST", "/api/v1/backups/connect", nil, "Authorization", b.auth())
	u, _ := url.Parse(out["url"].(string))
	google.set(func() {
		google.person, google.challenge, google.scope = person("q", "q@gmail.com", true), u.Query().Get("code_challenge"), "openid email"
	})
	_, _, back := call(t, "GET", "/api/v1/auth/google/callback?code=c&state="+u.Query().Get("state"), nil, "Cookie", cookies(h))
	if !strings.HasSuffix(back.Get("Location"), "/backups?error=refused") {
		t.Fatal(back.Get("Location"))
	}
}

func TestDailyBackupRunsByItself(t *testing.T) {
	a := newAccount(t)
	trip(t, &a, "/api/v1/backups/connect", person("s", "s@gmail.com", true))
	_ = proc.Process.Kill()
	_ = proc.Wait()
	start() // due backups are made on start and then every minute
	for i := 0; i < 50; i++ {
		if count(t, "SELECT count(*) FROM drive_connections WHERE user_id = $1 AND last_backup_at IS NOT NULL AND next_run_at > now() + interval '23 hours'", a.id) == 1 {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("no backup was made")
}
