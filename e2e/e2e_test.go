// Package e2e runs the real server against Postgres and a fake mail server.
// Set TEST_DB_PORT (and optionally TEST_DB_HOST/USER/PASSWORD) to run it.
package e2e

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/pquerna/otp/totp"
)

const password = "Vx7!kQz92#mTrL"

var (
	base   string
	db     *sql.DB
	binary string
	env    []string
	proc   *exec.Cmd
	good   *mailServer
	backup *mailServer
	google *fakeGoogle
	dns    *fakeDNS
	seq    int
)

// ---- fake mail server ----

type message struct{ from, to, data string }

type mailServer struct {
	port  int
	l     net.Listener
	mu    sync.Mutex
	got   []message
	reply func(stage, arg string) string // "" accepts; "hangup" drops the connection
}

func (m *mailServer) set(f func(stage, arg string) string) { m.mu.Lock(); m.reply = f; m.mu.Unlock() }
func (m *mailServer) answer(stage, arg string) string {
	m.mu.Lock()
	f := m.reply
	m.mu.Unlock()
	if f == nil {
		return ""
	}
	return f(stage, arg)
}
func (m *mailServer) to(addr string) []message {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []message
	for _, g := range m.got {
		if strings.Contains(g.to, addr) {
			out = append(out, g)
		}
	}
	return out
}

func newMailServer() *mailServer {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	m := &mailServer{l: l, port: l.Addr().(*net.TCPAddr).Port}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go m.serve(c)
		}
	}()
	return m
}

func (m *mailServer) serve(c net.Conn) {
	defer func() { _ = c.Close() }()
	r := bufio.NewReader(c)
	say := func(s string) { _, _ = fmt.Fprintf(c, "%s\r\n", s) }
	if a := m.answer("connect", ""); a == "hangup" {
		return
	}
	say("220 fake")
	var msg message
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		line = strings.TrimSpace(line)
		verb := strings.ToUpper(strings.SplitN(line, " ", 2)[0])
		stage := map[string]string{"AUTH": "auth", "MAIL": "mail", "RCPT": "rcpt"}[verb]
		if a := m.answer(stage, line); stage != "" && a != "" {
			say(a)
			continue
		}
		switch verb {
		case "EHLO":
			say("250-fake")
			say("250 AUTH PLAIN")
		case "AUTH":
			say("235 ok")
		case "MAIL":
			msg = message{from: line}
			say("250 ok")
		case "RCPT":
			msg.to = line
			say("250 ok")
		case "DATA":
			say("354 go")
			var b strings.Builder
			for {
				l, err := r.ReadString('\n')
				if err != nil {
					return
				}
				if l == ".\r\n" {
					break
				}
				b.WriteString(strings.TrimPrefix(l, "."))
			}
			msg.data = b.String()
			switch a := m.answer("data", msg.to); a {
			case "":
				m.mu.Lock()
				m.got = append(m.got, msg)
				m.mu.Unlock()
				say("250 queued")
			case "hangup":
				return
			default:
				say(a)
			}
		case "QUIT":
			say("221 bye")
			return
		default:
			say("250 ok")
		}
	}
}

// ---- server under test ----

func start() {
	proc = exec.Command(binary)
	proc.Dir = filepath.Dir(binary)
	proc.Env = env
	if os.Getenv("E2E_LOG") != "" {
		proc.Stdout, proc.Stderr = os.Stdout, os.Stderr
	}
	if err := proc.Start(); err != nil {
		panic(err)
	}
	for i := 0; i < 100; i++ {
		if r, err := http.Get(base + "/health/live"); err == nil {
			_ = r.Body.Close()
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	panic("server did not start; set E2E_LOG=1 to see why")
}

func TestMain(m *testing.M) {
	port := os.Getenv("TEST_DB_PORT")
	if port == "" {
		fmt.Println("skipping end-to-end tests: TEST_DB_PORT is not set")
		os.Exit(0)
	}
	get := func(k, d string) string {
		if v := os.Getenv(k); v != "" {
			return v
		}
		return d
	}
	host, user, pass := get("TEST_DB_HOST", "127.0.0.1"), get("TEST_DB_USER", "postgres"), get("TEST_DB_PASSWORD", "postgres")
	dsn := func(name string) string {
		return fmt.Sprintf("host=%s port=%s user=%s password=%s dbname=%s sslmode=disable", host, port, user, pass, name)
	}
	name := fmt.Sprintf("leapmailr_e2e_%d", os.Getpid())
	admin, err := sql.Open("postgres", dsn(get("TEST_DB_NAME", "postgres")))
	if err != nil {
		panic(err)
	}
	if _, err := admin.Exec("CREATE DATABASE " + name); err != nil {
		panic(err)
	}
	dir, _ := os.MkdirTemp("", "leapmailr-e2e")
	binary = filepath.Join(dir, "leapmailr")
	build := exec.Command("go", "build", "-o", binary, "..")
	build.Stderr = os.Stderr
	if err := build.Run(); err != nil {
		panic(err)
	}
	good, backup, google, dns = newMailServer(), newMailServer(), newFakeGoogle(), newFakeDNS()
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	appPort := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	base = fmt.Sprintf("http://127.0.0.1:%d", appPort)
	env = append(os.Environ(), fmt.Sprintf("PORT=%d", appPort), "ENV_MODE=development", "DB_HOST="+host, "DB_PORT="+port,
		"DB_USER="+user, "DB_PASSWORD="+pass, "DB_NAME="+name, "DB_SSLMODE=disable", "BASE_URL="+base,
		"JWT_SECRET=e2e-secret-e2e-secret-e2e-secret-e2e", "ENCRYPTION_KEY=a2tra2tra2tra2tra2tra2tra2tra2tra2tra2tra2s=",
		"ALLOW_PRIVATE_SMTP=true", "RETRY_BASE_SECONDS=0.3", "RATE_LIMIT=100000", "TRUSTED_PROXIES=127.0.0.1",
		"DEFAULT_SENDER_MAIL=system@example.org", "APP_URL=http://app.test", "DNS_SERVER="+dns.addr,
		"GOOGLE_CLIENT_ID=test-client", "GOOGLE_CLIENT_SECRET=test-secret", "GOOGLE_TEST_URL="+google.URL,
		fmt.Sprintf("SYSTEM_SMTP_URL=smtp://u:p@127.0.0.1:%d?tls=off", good.port))
	db, _ = sql.Open("postgres", dsn(name))
	start()
	code := m.Run()
	_ = proc.Process.Signal(syscall.SIGTERM)
	_ = proc.Wait()
	_ = db.Close()
	_, _ = admin.Exec("DROP DATABASE " + name)
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// ---- helpers ----

type M = map[string]any

func call(t *testing.T, method, path string, body any, headers ...string) (int, M, http.Header) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, base+path, r)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	seq++
	req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.0.%d.%d", seq/250, seq%250+1))
	for i := 0; i+1 < len(headers); i += 2 {
		req.Header.Set(headers[i], headers[i+1])
	}
	client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(res.Body)
	out := M{}
	if json.Unmarshal(raw, &out) != nil {
		out["raw"] = string(raw)
	}
	return res.StatusCode, out, res.Header
}

func must(t *testing.T, want int, method, path string, body any, headers ...string) M {
	t.Helper()
	code, out, _ := call(t, method, path, body, headers...)
	if code != want {
		t.Fatalf("%s %s: got %d, want %d: %v", method, path, code, want, out)
	}
	return out
}

type account struct{ id, email, token string }

func (a account) auth() string { return "Bearer " + a.token }

func newAccount(t *testing.T) account {
	t.Helper()
	seq++
	email := fmt.Sprintf("user%d-%d@example.org", seq, time.Now().UnixNano())
	d := must(t, 201, "POST", "/api/v1/auth/register", M{"email": email, "password": password, "first_name": "Zoë", "last_name": "O'Neil"})["data"].(M)
	return account{d["user"].(M)["id"].(string), email, d["access_token"].(string)}
}

func (a account) do(t *testing.T, want int, method, path string, body any) M {
	t.Helper()
	return must(t, want, method, path, body, "Authorization", a.auth())
}

// owns marks domains as verified without going through DNS.
func (a account) owns(t *testing.T, domains ...string) {
	t.Helper()
	for _, d := range domains {
		if _, err := db.Exec("INSERT INTO sender_domains (user_id, domain, token, verified_at, checked_at) VALUES ($1, $2, 'x', now(), now()) ON CONFLICT DO NOTHING", a.id, d); err != nil {
			t.Fatal(err)
		}
	}
}

func (a account) service(t *testing.T, port int, extra M) M {
	t.Helper()
	a.owns(t, "example.org", "example.net")
	b := M{"name": "svc", "provider": "smtp", "from_email": "from@example.org", "from_name": "Shop",
		"configuration": M{"host": "127.0.0.1", "port": port, "username": "u", "password": "p", "use_tls": false}}
	for k, v := range extra {
		b[k] = v
	}
	return a.do(t, 201, "POST", "/api/v1/email-services", b)
}

func (a account) tmpl(t *testing.T, html string, extra M) string {
	t.Helper()
	b := M{"name": "t", "subject": "Hello {{name}}", "html_content": html}
	for k, v := range extra {
		b[k] = v
	}
	return a.do(t, 201, "POST", "/api/v1/templates", b)["data"].(M)["id"].(string)
}

func (a account) send(t *testing.T, body M) string {
	t.Helper()
	return a.do(t, 202, "POST", "/api/v1/email/send", body)["data"].(M)["email_id"].(string)
}

func (a account) wait(t *testing.T, id string, want ...string) M {
	t.Helper()
	var e M
	for i := 0; i < 150; i++ {
		e = a.do(t, 200, "GET", "/api/v1/emails/"+id, nil)["data"].(M)
		for _, w := range want {
			if e["status"] == w {
				return e
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("email %s: status %v, want %v (%v) %v", id, e["status"], want, e["error_message"], e["attempts"])
	return nil
}

func one(t *testing.T, m *mailServer, to string) message {
	t.Helper()
	for i := 0; i < 50; i++ {
		if g := m.to(to); len(g) > 0 {
			if len(g) > 1 {
				t.Fatalf("%s got %d copies", to, len(g))
			}
			return g[0]
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("nothing arrived for %s", to)
	return message{}
}

// parts decodes a message into its headers and decoded parts by content type.
func parts(t *testing.T, raw string) (mail.Header, map[string]string) {
	t.Helper()
	m, err := mail.ReadMessage(strings.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	var walk func(ct, cte string, r io.Reader)
	walk = func(ct, cte string, r io.Reader) {
		mt, p, err := mime.ParseMediaType(ct)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(mt, "multipart/") {
			mr := multipart.NewReader(r, p["boundary"])
			for {
				part, err := mr.NextRawPart()
				if err != nil {
					return
				}
				walk(part.Header.Get("Content-Type"), part.Header.Get("Content-Transfer-Encoding"), part)
			}
		}
		out[mt] = decode(cte, r)
	}
	walk(m.Header.Get("Content-Type"), m.Header.Get("Content-Transfer-Encoding"), m.Body)
	return m.Header, out
}

func count(t *testing.T, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ---- tests ----

func TestSendRendersSafelyAndTracks(t *testing.T) {
	a := newAccount(t)
	a.service(t, good.port, nil)
	id := a.tmpl(t, `<html><body><!--[if mso]><b>outlook</b><![endif]--><p>Hi {{name}}{{.missing}}</p><a href="https://example.com/x?a=1&amp;b=2">x</a><a href='mailto:a@b.co'>m</a></body></html>`,
		M{"text_content": "Hi {{name}}"})
	e := a.send(t, M{"template_id": id, "to_email": "render@example.com", "enable_tracking": true, "to_name": "Bob, Jr.",
		"template_params": M{"name": "<script>alert(1)</script>é"}})
	a.wait(t, e, "sent")
	h, p := parts(t, one(t, good, "render@example.com").data)
	html := p["text/html"]
	if strings.Contains(html, "<script>") || !strings.Contains(html, "&lt;script&gt;") {
		t.Fatalf("value not escaped: %s", html)
	}
	if !strings.Contains(p["text/plain"], "<script>alert(1)</script>é") {
		t.Fatalf("text part: %q", p["text/plain"])
	}
	if !strings.Contains(html, "<!--[if mso]>") || !strings.Contains(html, "<![endif]-->") {
		t.Fatalf("outlook comments lost: %s", html)
	}
	if strings.Contains(html, "no value") {
		t.Fatal("missing variable leaked")
	}
	if s, _ := new(mime.WordDecoder).DecodeHeader(h.Get("Subject")); s != "Hello <script>alert(1)</script>é" {
		t.Fatalf("subject %q", s)
	}
	if h.Get("Date") == "" {
		t.Fatal("no Date header")
	}

	pixel := regexp.MustCompile(`/api/v1/track/open/[^"]+`).FindString(html)
	click := regexp.MustCompile(`/api/v1/track/click/[^"]+`).FindString(html)
	if pixel == "" || click == "" || !strings.Contains(html, "mailto:a@b.co") {
		t.Fatalf("tracking missing: %s", html)
	}
	code, _, head := call(t, "GET", click, nil)
	if code != 302 || head.Get("Location") != "https://example.com/x?a=1&b=2" {
		t.Fatalf("click: %d %s", code, head.Get("Location"))
	}
	must(t, 200, "GET", pixel, nil)
	time.Sleep(400 * time.Millisecond)
	an := a.do(t, 200, "GET", "/api/v1/analytics/email/"+e, nil)["data"].(M)
	if an["total_opens"] != 1.0 || an["total_clicks"] != 1.0 {
		t.Fatalf("analytics %v", an)
	}
	o := a.do(t, 200, "GET", "/api/v1/analytics/overview?days=7", nil)["data"].(M)
	if tot := o["totals"].(M); tot["sent"] != 1.0 || tot["opened"] != 1.0 || tot["clicked"] != 1.0 || len(o["daily"].([]any)) != 1 {
		t.Fatalf("overview %v", o)
	}
	if set := o["setup"].(M); set["service"] != true || set["sender"] != true || set["sent"] != true || set["api_key"] != false {
		t.Fatalf("setup %v", set)
	}
	// Another customer can't see any of it.
	b := newAccount(t)
	b.do(t, 404, "GET", "/api/v1/analytics/email/"+e, nil)
	b.do(t, 404, "GET", "/api/v1/analytics/email/"+e+"/events", nil)
	b.do(t, 404, "GET", "/api/v1/emails/"+e, nil)
}

func TestOverviewShowsWhichProviderCarriedTheEmail(t *testing.T) {
	a := newAccount(t)
	a.service(t, 1, M{"name": "Down"}) // nothing listens here
	a.service(t, backup.port, M{"name": "Spare", "failover_priority": 1})
	id := a.tmpl(t, "<p>x</p>", nil)
	e := a.wait(t, a.send(t, M{"template_id": id, "to_email": "relay@example.com"}), "sent")
	o := a.do(t, 200, "GET", "/api/v1/analytics/overview?days=7", nil)["data"].(M)
	ps := o["providers"].([]any)
	if len(ps) != 2 || o["rerouted"] != 1.0 {
		t.Fatalf("overview %v (email %v)", o, e)
	}
	down, spare := ps[0].(M), ps[1].(M)
	if down["name"] != "Down" || down["sent"] != 0.0 || down["problems"] != 1.0 || spare["name"] != "Spare" || spare["sent"] != 1.0 || len(spare["daily"].([]any)) != 1 {
		t.Fatalf("providers %v", ps)
	}
	if ts := o["templates"].([]any); len(ts) != 1 || ts[0].(M)["sent"] != 1.0 {
		t.Fatalf("templates %v", ts)
	}
	if h := a.do(t, 200, "GET", "/api/v1/emails?limit=5", nil)["data"].([]any); len(h[0].(M)["attempts"].([]any)) != 2 {
		t.Fatalf("history has no attempts: %v", h)
	}
	b := newAccount(t)
	if o := b.do(t, 200, "GET", "/api/v1/analytics/overview?days=7", nil)["data"].(M); len(o["providers"].([]any)) != 0 || o["rerouted"] != 0.0 {
		t.Fatalf("another customer sees %v", o)
	}
}

func TestDefaultProjectIncludesItemsWithoutAProject(t *testing.T) {
	a := newAccount(t)
	a.service(t, good.port, nil)
	a.tmpl(t, "<p>x</p>", nil)
	def := a.do(t, 200, "GET", "/api/v1/projects/default", nil)["id"].(string)
	other := a.do(t, 201, "POST", "/api/v1/projects", M{"name": "Other", "color": "#123456"})["id"].(string)
	for project, want := range map[string]int{def: 1, other: 0} {
		if n := len(a.do(t, 200, "GET", "/api/v1/email-services?project_id="+project, nil)["services"].([]any)); n != want {
			t.Fatalf("services: got %d, want %d", n, want)
		}
		list, _ := a.do(t, 200, "GET", "/api/v1/templates?project_id="+project, nil)["data"].([]any)
		if len(list) != want {
			t.Fatalf("templates: got %d, want %d", len(list), want)
		}
	}
}

func TestProjectWithProvidersCannotBeDeleted(t *testing.T) {
	a := newAccount(t)
	id := a.do(t, 201, "POST", "/api/v1/projects", M{"name": "Other", "color": "#123456"})["id"].(string)
	svc := a.service(t, good.port, M{"project_id": id})
	a.do(t, 409, "DELETE", "/api/v1/projects/"+id, nil)
	a.do(t, 200, "DELETE", "/api/v1/email-services/"+svc["id"].(string), nil)
	a.do(t, 200, "DELETE", "/api/v1/projects/"+id, nil)
}

func TestHeadersCannotBeInjected(t *testing.T) {
	a := newAccount(t)
	a.service(t, good.port, nil)
	id := a.tmpl(t, "<p>x</p>", nil)
	a.wait(t, a.send(t, M{"template_id": id, "to_email": "inject@example.com", "from_name": "A\r\nBcc: v@example.net",
		"to_name": "B\r\nX-Evil: 1", "subject": "Hi\r\nBcc: v@example.net"}), "sent")
	h, _ := parts(t, one(t, good, "inject@example.com").data)
	if h.Get("Bcc") != "" || h.Get("X-Evil") != "" {
		t.Fatalf("injected: %v", h)
	}
}

func TestLongTemplatesAndAttachmentsSurvive(t *testing.T) {
	a := newAccount(t)
	a.service(t, good.port, nil)
	id := a.tmpl(t, "<p>"+strings.Repeat("long ", 10000)+"FOOTER</p>", nil)
	file := bytes.Repeat([]byte("0123456789"), 300000) // 3 MB
	a.wait(t, a.send(t, M{"template_id": id, "to_email": "big@example.com",
		"attachments": []M{{"filename": "résumé.pdf", "content_type": "application/pdf", "content": file, "size": len(file)}}}), "sent")
	_, p := parts(t, one(t, good, "big@example.com").data)
	if !strings.Contains(p["text/html"], "FOOTER") || p["application/pdf"] != string(file) {
		t.Fatalf("content was changed: html %d bytes, file %d bytes", len(p["text/html"]), len(p["application/pdf"]))
	}
}

func TestRejectedMailIsReportedAsFailed(t *testing.T) {
	a := newAccount(t)
	s := newMailServer()
	a.service(t, s.port, nil)
	id := a.tmpl(t, "<p>x</p>", nil)
	s.set(func(stage, _ string) string {
		if stage == "data" {
			return "554 5.7.1 spam"
		}
		return ""
	})
	e := a.wait(t, a.send(t, M{"template_id": id, "to_email": "rej@example.com"}), "failed", "sent")
	if e["status"] != "failed" || !strings.Contains(e["error_message"].(string), "5.7.1") {
		t.Fatalf("got %v", e)
	}
	s.set(func(stage, _ string) string {
		if stage == "rcpt" {
			return "550 5.1.1 no such user"
		}
		return ""
	})
	a.wait(t, a.send(t, M{"template_id": id, "to_email": "ghost@example.com"}), "failed")
	time.Sleep(200 * time.Millisecond)
	a.do(t, 400, "POST", "/api/v1/email/send", M{"template_id": id, "to_email": "Ghost@example.com"}) // now suppressed
}

func TestFailoverRetryAndNoDuplicates(t *testing.T) {
	a := newAccount(t)
	main := newMailServer()
	a.service(t, main.port, nil)
	a.service(t, backup.port, M{"name": "backup", "from_email": "other@example.net", "failover_priority": 1})
	id := a.tmpl(t, "<p>x</p>", nil)
	if e := a.wait(t, a.send(t, M{"template_id": id, "to_email": "fail0@example.com"}), "sent"); len(main.to("fail0@example.com")) != 1 {
		t.Fatalf("the default service was not used first: %v", e["attempts"])
	}

	main.set(func(stage, _ string) string {
		if stage == "connect" {
			return "hangup"
		}
		return ""
	})
	e := a.wait(t, a.send(t, M{"template_id": id, "to_email": "fail1@example.com"}), "sent")
	if got := one(t, backup, "fail1@example.com"); !strings.Contains(got.from, "other@example.net") {
		t.Fatalf("backup used the wrong sender: %s", got.from)
	}
	if n := len(e["attempts"].([]any)); n != 2 {
		t.Fatalf("attempts recorded: %d", n)
	}

	// Both down, then the main one recovers: retried until it works.
	backup.set(func(stage, _ string) string {
		if stage == "mail" {
			return "451 busy"
		}
		return ""
	})
	r := a.send(t, M{"template_id": id, "to_email": "fail2@example.com"})
	a.wait(t, r, "retrying")
	main.set(nil)
	a.wait(t, r, "sent")
	backup.set(nil)
	one(t, main, "fail2@example.com")

	// No answer after the body: it may have been delivered, so never resend.
	main.set(func(stage, _ string) string {
		if stage == "data" {
			return "hangup"
		}
		return ""
	})
	a.wait(t, a.send(t, M{"template_id": id, "to_email": "unsure@example.com"}), "unconfirmed")
	if len(backup.to("unsure@example.com")) != 0 {
		t.Fatal("an unconfirmed email was sent again")
	}
}

func TestScheduleCancelAndIdempotency(t *testing.T) {
	a := newAccount(t)
	a.service(t, good.port, nil)
	id := a.tmpl(t, "<p>x</p>", nil)
	e := a.send(t, M{"template_id": id, "to_email": "later@example.com", "schedule_at": time.Now().Add(2 * time.Second)})
	c := a.send(t, M{"template_id": id, "to_email": "never@example.com", "schedule_at": time.Now().Add(2 * time.Second)})
	if a.wait(t, e, "scheduled"); len(good.to("later@example.com")) != 0 {
		t.Fatal("sent early")
	}
	newAccount(t).do(t, 400, "POST", "/api/v1/emails/"+c+"/cancel", nil)
	a.do(t, 200, "POST", "/api/v1/emails/"+c+"/cancel", nil)
	a.wait(t, e, "sent")
	time.Sleep(time.Second)
	if len(good.to("never@example.com")) != 0 {
		t.Fatal("a canceled email was sent")
	}

	var wg sync.WaitGroup
	ids := make([]any, 8)
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			b, _ := json.Marshal(M{"template_id": id, "to_email": "idem@example.com"})
			req, _ := http.NewRequest("POST", base+"/api/v1/email/send", bytes.NewReader(b))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", a.auth())
			req.Header.Set("Idempotency-Key", "order-1")
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				return
			}
			defer func() { _ = res.Body.Close() }()
			var out M
			_ = json.NewDecoder(res.Body).Decode(&out)
			ids[i] = out["data"].(M)["email_id"]
		}()
	}
	wg.Wait()
	for _, v := range ids {
		if v != ids[0] {
			t.Fatalf("different emails for one key: %v", ids)
		}
	}
	a.wait(t, ids[0].(string), "sent")
	one(t, good, "idem@example.com")
}

func TestBulkSurvivesRestart(t *testing.T) {
	a := newAccount(t)
	s := newMailServer()
	a.service(t, s.port, M{"max_per_second": 100})
	id := a.tmpl(t, `<p>Hi {{name}}</p><a href="{{unsubscribe_url}}">Unsubscribe</a>`, nil)
	const n = 300
	to := []M{{"email": "R0@example.com"}}
	for i := 0; i < n; i++ {
		to = append(to, M{"email": fmt.Sprintf("r%d@example.com", i), "template_params": M{"name": i}})
	}
	d := a.do(t, 202, "POST", "/api/v1/email/send-bulk", M{"template_id": id, "recipients": to})["data"].(M)
	if d["total_emails"] != float64(n) || len(d["skipped"].([]any)) != 1 {
		t.Fatalf("bulk: %v accepted, %v skipped", d["total_emails"], d["skipped"])
	}
	time.Sleep(500 * time.Millisecond)
	_ = proc.Process.Signal(syscall.SIGTERM)
	_ = proc.Wait()
	before := len(s.to("@example.com"))
	if before == 0 || before == n {
		t.Fatalf("restart did not happen mid-send (%d sent)", before)
	}
	start()
	batch := d["batch_id"].(string)
	for i := 0; i < 200; i++ {
		if count(t, "SELECT count(*) FROM email_logs WHERE batch_id=$1 AND status='sent'", batch) == n {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	seen := map[string]int{}
	for _, m := range s.to("@example.com") {
		seen[m.to]++
	}
	if len(seen) != n || len(s.to("@example.com")) != n {
		t.Fatalf("%d recipients got %d emails, want %d each once", len(seen), len(s.to("@example.com")), n)
	}
	if c := a.do(t, 200, "GET", "/api/v1/analytics/campaign/"+batch, nil)["data"].(M); c["total_sent"] != float64(n) {
		t.Fatalf("campaign %v", c)
	}
	newAccount(t).do(t, 404, "GET", "/api/v1/analytics/campaign/"+batch, nil)

	// One-click unsubscribe: opening the link changes nothing, POST does.
	h, _ := parts(t, one(t, s, "<r7@example.com>").data)
	link := strings.TrimPrefix(strings.Trim(h.Get("List-Unsubscribe"), "<>"), base)
	if h.Get("List-Unsubscribe-Post") != "List-Unsubscribe=One-Click" {
		t.Fatal("missing one-click header")
	}
	must(t, 200, "GET", link, nil)
	if count(t, "SELECT count(*) FROM suppressions WHERE email='r7@example.com'") != 0 {
		t.Fatal("GET unsubscribed someone")
	}
	res, err := http.PostForm(base+link, url.Values{"List-Unsubscribe": {"One-Click"}})
	if err != nil || res.StatusCode != 200 {
		t.Fatal(res.StatusCode, err)
	}
	a.do(t, 400, "POST", "/api/v1/email/send", M{"template_id": id, "to_email": "r7@example.com"})
	must(t, 404, "POST", link[:len(link)-3]+"AAA", nil)
}

func TestTenantsAreIsolated(t *testing.T) {
	a, b := newAccount(t), newAccount(t)
	a.service(t, good.port, nil)
	b.service(t, good.port, nil)
	private := a.tmpl(t, "<p>PRIVATE</p>", nil)
	mine := b.tmpl(t, "<p>mine</p>", M{"auto_reply_enabled": true, "auto_reply_template_id": private})
	b.wait(t, b.send(t, M{"template_id": mine, "to_email": "thief@example.com"}), "sent")
	time.Sleep(1500 * time.Millisecond)
	for _, m := range good.to("thief@example.com") {
		if strings.Contains(m.data, "PRIVATE") {
			t.Fatal("another customer's template was sent")
		}
	}
	b.do(t, 400, "POST", "/api/v1/email/send", M{"template_id": private, "to_email": "x@example.com"})
	for _, q := range []string{"(select 1)", "name; drop table users", "(case when 1=1 then 1 else 1/(select 0) end)"} {
		code, _, _ := call(t, "GET", "/api/v1/templates?order_by="+url.QueryEscape(q), nil, "Authorization", a.auth())
		if code == 200 {
			t.Fatalf("order_by accepted %q", q)
		}
	}
	a.do(t, 200, "GET", "/api/v1/templates?order_by=name+desc", nil)
}

func TestAutoRepliesStayInTheirAccount(t *testing.T) {
	a, b := newAccount(t), newAccount(t)
	a.service(t, good.port, nil)
	theirs := b.service(t, good.port, nil)["id"].(string)

	// The dashboard sends an empty service when none is picked.
	form := M{"name": "r", "email_service_id": "", "subject": "Hi", "body": "<p>Hi</p>", "delay_seconds": 0}
	id := a.do(t, 201, "POST", "/api/v1/autoreplies", form)["id"].(string)
	path := "/api/v1/autoreplies/" + id
	a.do(t, 200, "PUT", path, form)
	a.do(t, 200, "PUT", path, M{"is_active": false})
	if r := a.do(t, 200, "GET", path, nil); r["is_active"] != false || r["subject"] != "Hi" {
		t.Fatalf("partial update went wrong: %v", r)
	}

	for _, key := range []string{"user_id", "UserID", "USER_ID"} {
		a.do(t, 200, "PUT", path, M{key: b.id, "name": "moved"})
		if n := count(t, "SELECT count(*) FROM auto_reply_configs WHERE user_id=$1", b.id); n != 0 {
			t.Fatalf("%s moved an auto-reply into another account", key)
		}
	}
	a.do(t, 400, "PUT", path, M{"email_service_id": theirs})
	a.do(t, 400, "POST", "/api/v1/autoreplies", M{"name": "r", "subject": "Hi", "body": "Hi", "email_service_id": theirs})
	a.do(t, 400, "PUT", path, M{"subject": ""})
	b.do(t, 404, "PUT", path, M{"name": "x"})
}

func TestWebhooksNeedTheServiceToken(t *testing.T) {
	a, b := newAccount(t), newAccount(t)
	a.service(t, good.port, nil)
	bs := b.service(t, good.port, nil)
	id := a.tmpl(t, "<p>x</p>", nil)
	e := a.send(t, M{"template_id": id, "to_email": "hook@example.com"})
	msgID := a.wait(t, e, "sent")["message_id"].(string)
	svc := a.do(t, 200, "GET", "/api/v1/email-services", nil)["services"].([]any)[0].(M)
	path := strings.TrimPrefix(svc["webhook_url"].(string), base)

	must(t, 404, "POST", "/api/v1/webhooks/generic", M{"email": "hook@example.com", "event": "complained"})
	must(t, 404, "POST", "/api/v1/webhooks/generic/"+strings.Repeat("a", 48), M{"email": "hook@example.com", "event": "complained"})
	must(t, 200, "POST", strings.TrimPrefix(bs["webhook_url"].(string), base), M{"email": "hook@example.com", "event": "complained"})
	if count(t, "SELECT count(*) FROM suppressions WHERE email='hook@example.com'") != 0 {
		t.Fatal("another customer's webhook had an effect")
	}
	sg := strings.Replace(path, "/generic/", "/sendgrid/", 1)
	must(t, 200, "POST", sg, []M{{"email": "hook@example.com", "event": "delivered", "smtp-id": "<" + msgID + ">", "timestamp": time.Now().Unix()}})
	a.wait(t, e, "delivered")
	mg := strings.Replace(path, "/generic/", "/mailgun/", 1)
	ev := M{"event-data": M{"event": "failed", "severity": "temporary", "recipient": "hook@example.com", "message": M{"headers": M{"message-id": msgID}}}}
	must(t, 200, "POST", mg, ev)
	if count(t, "SELECT count(*) FROM suppressions WHERE email='hook@example.com'") != 0 {
		t.Fatal("a temporary failure suppressed the recipient")
	}
	ev["event-data"].(M)["severity"] = "permanent"
	must(t, 200, "POST", mg, ev)
	a.wait(t, e, "bounced")
	a.do(t, 400, "POST", "/api/v1/email/send", M{"template_id": id, "to_email": "hook@example.com"})
}

func TestAPIKeys(t *testing.T) {
	a := newAccount(t)
	a.service(t, good.port, nil)
	id := a.tmpl(t, "<p>x</p>", nil)
	k := a.do(t, 201, "POST", "/api/v1/api-keys", M{"name": "server", "permissions": []string{"send"}, "rate_limit": 3})["data"].(M)
	secret, public := k["private_key"].(string), k["public_key"].(string)
	if count(t, "SELECT count(*) FROM api_key_pairs WHERE private_key=$1", secret) != 0 {
		t.Fatal("key stored in plain text")
	}
	body := M{"template_id": id, "to_email": "key@example.com"}
	must(t, 202, "POST", "/api/v1/email/send", body, "Authorization", "Bearer "+secret)
	must(t, 202, "POST", "/api/v1/email/send", body, "X-Public-Key", public, "X-Private-Key", secret)
	must(t, 401, "POST", "/api/v1/email/send", body, "X-Public-Key", public)
	must(t, 403, "GET", "/api/v1/templates", nil, "Authorization", "Bearer "+secret)
	must(t, 202, "POST", "/api/v1/email/send", body, "Authorization", "Bearer "+secret)
	must(t, 429, "POST", "/api/v1/email/send", body, "Authorization", "Bearer "+secret)

	full := a.do(t, 201, "POST", "/api/v1/api-keys", M{"name": "full"})["data"].(M)
	fk := full["private_key"].(string)
	must(t, 200, "GET", "/api/v1/templates", nil, "X-API-Key", fk)
	must(t, 403, "POST", "/api/v1/api-keys", M{"name": "more"}, "X-API-Key", fk)
	rotated := a.do(t, 200, "POST", "/api/v1/api-keys/"+full["id"].(string)+"/rotate", nil)
	if raw, _ := json.Marshal(rotated); !strings.Contains(string(raw), "sk_live_") {
		t.Fatalf("rotate: %v", rotated)
	}
	must(t, 401, "GET", "/api/v1/templates", nil, "X-API-Key", fk)
}

func TestFeaturesThatUsedToCrash(t *testing.T) {
	a := newAccount(t)
	a.service(t, good.port, nil)
	c := a.do(t, 201, "POST", "/api/v1/contacts", M{"email": "Con@example.com"})
	a.do(t, 200, "GET", "/api/v1/contacts/"+c["id"].(string), nil)
	a.do(t, 200, "GET", "/api/v1/contacts", nil)
	a.do(t, 200, "GET", "/api/v1/contacts/stats", nil)
	a.do(t, 201, "POST", "/api/v1/suppressions", M{"email": "stop@example.com", "reason": "manual"})
	r := a.do(t, 201, "POST", "/api/v1/autoreplies", M{"name": "r", "subject": "Thanks {{name}}", "body": "<p>Thanks {{name}}</p>"})
	a.do(t, 200, "POST", "/api/v1/autoreplies/"+r["id"].(string)+"/test", M{"test_email": "ar@example.com", "variables": M{"name": "Al"}})
	if _, p := parts(t, one(t, good, "ar@example.com").data); !strings.Contains(p["text/html"], "Thanks Al") {
		t.Fatal(p)
	}
	a.do(t, 200, "GET", "/api/v1/autoreplies/logs", nil)
	d := a.do(t, 200, "GET", "/api/v1/templates/defaults", nil)["data"].([]any)
	for _, x := range d { // every built-in template can be cloned and rendered
		id := a.do(t, 201, "POST", "/api/v1/templates/"+x.(M)["id"].(string)+"/clone", M{"name": "copy"})["data"].(M)["id"].(string)
		out := a.do(t, 200, "POST", "/api/v1/templates/"+id+"/test", M{"template_params": M{"name": "A"}, "test_data": M{"name": "A"}})
		raw, _ := json.Marshal(out)
		if !strings.Contains(string(raw), `"success":true`) || strings.Contains(string(raw), "ZgotmplZ") {
			t.Fatalf("template %v: %s", x.(M)["name"], raw)
		}
	}
	id := a.tmpl(t, "<p>one</p>", nil)
	a.do(t, 200, "PUT", "/api/v1/templates/"+id, M{"html_content": "<p>two</p>"})
	a.do(t, 200, "POST", "/api/v1/templates/"+id+"/versions/1/restore", nil)
	if n := len(a.do(t, 200, "GET", "/api/v1/templates/"+id+"/versions", nil)["data"].([]any)); n != 3 {
		t.Fatalf("%d versions, want 3", n)
	}
}

func TestForms(t *testing.T) {
	a := newAccount(t)
	a.service(t, good.port, nil)
	a.do(t, 201, "POST", "/api/v1/autoreplies", M{"name": "r", "subject": "We got it", "body": "<p>Thanks {{name}}</p>"})
	f := a.do(t, 201, "POST", "/api/v1/forms", M{"name": "Contact", "to_email": "owner@example.com", "allowed_domains": []string{"https://shop.example"}, "collect_contacts": true})
	path := "/api/v1/f/" + f["form_key"].(string)
	body := M{"email": "visitor@example.com", "name": "Vic", "message": "<b>hi</b> {{.x}}", "to_email": "stranger@example.net"}

	must(t, 400, "POST", path, body, "Origin", "https://evil.example")
	must(t, 400, "POST", path, body)
	must(t, 200, "POST", path, M{"_gotcha": "bot", "message": "spam"}, "Origin", "https://www.shop.example")
	code, _, h := call(t, "OPTIONS", path, nil, "Origin", "https://shop.example", "Access-Control-Request-Method", "POST")
	if code != 204 || h.Get("Access-Control-Allow-Origin") != "*" || h.Get("Access-Control-Allow-Credentials") != "" {
		t.Fatalf("preflight %d %v", code, h)
	}
	must(t, 200, "POST", path, body, "Origin", "https://www.shop.example")
	head, p := parts(t, one(t, good, "owner@example.com").data)
	if !strings.Contains(head.Get("Reply-To"), "visitor@example.com") || !strings.Contains(p["text/html"], "&lt;b&gt;hi&lt;/b&gt; {{.x}}") {
		t.Fatalf("%v\n%s", head, p["text/html"])
	}
	one(t, good, "visitor@example.com") // auto-reply
	if len(good.to("stranger@example.net")) != 0 {
		t.Fatal("a visitor chose the recipient")
	}
	if count(t, "SELECT count(*) FROM contacts WHERE email='visitor@example.com'") != 1 {
		t.Fatal("contact not collected")
	}
	// EmailJS-style call, and the form key grants nothing else.
	must(t, 200, "POST", "/api/v1/email/send-form", M{"service_id": "x", "template_id": "y", "user_id": f["form_key"], "template_params": M{"message": "js"}}, "Origin", "https://shop.example")
	must(t, 401, "GET", "/api/v1/templates", nil, "X-API-Key", f["form_key"].(string))
	limited := false
	for i := 0; i < 8; i++ {
		code, _, _ := call(t, "POST", path, M{"message": "x"}, "Origin", "https://shop.example", "X-Forwarded-For", "198.51.100.7")
		limited = limited || code == 429
	}
	if !limited {
		t.Fatal("no form rate limit")
	}

	// A configured CAPTCHA can't be skipped, and must belong to the account.
	cap := a.do(t, 201, "POST", "/api/v1/captcha", M{"provider": "hcaptcha", "site_key": "s", "secret_key": "k"})
	g := a.do(t, 201, "POST", "/api/v1/forms", M{"name": "C", "to_email": "owner2@example.com", "captcha_config_id": cap["id"]})
	must(t, 400, "POST", "/api/v1/f/"+g["form_key"].(string), M{"message": "x"})
	newAccount(t).do(t, 400, "POST", "/api/v1/forms", M{"name": "C", "to_email": "o@example.com", "captcha_config_id": cap["id"]})
}

func TestSessionsAndPasswords(t *testing.T) {
	a := newAccount(t)
	login := func(pw string, want int) M {
		return must(t, want, "POST", "/api/v1/auth/login", M{"email": strings.ToUpper(a.email), "password": pw})
	}
	one1 := login(password, 200)["data"].(M)
	two := login(password, 200)["data"].(M)
	r := must(t, 200, "POST", "/api/v1/auth/refresh", M{"refresh_token": one1["refresh_token"]})["data"].(M)
	must(t, 401, "POST", "/api/v1/auth/refresh", M{"refresh_token": one1["refresh_token"]})
	must(t, 200, "GET", "/api/v1/profile", nil, "Authorization", "Bearer "+two["access_token"].(string)) // other device unaffected
	must(t, 200, "POST", "/api/v1/auth/logout", nil, "Authorization", "Bearer "+r["access_token"].(string))
	must(t, 401, "GET", "/api/v1/profile", nil, "Authorization", "Bearer "+r["access_token"].(string))
	must(t, 401, "POST", "/api/v1/auth/refresh", M{"refresh_token": r["refresh_token"]})

	// Email verification and password reset.
	link := regexp.MustCompile(`#token=([0-9a-f]+)`)
	_, p := parts(t, one(t, good, a.email).data)
	tok := link.FindStringSubmatch(p["text/plain"])[1]
	must(t, 400, "POST", "/api/v1/auth/reset-password", M{"token": tok, "password": "Qw8!zRt53#pXmN"}) // wrong purpose
	must(t, 200, "POST", "/api/v1/auth/verify-email", M{"token": tok})
	must(t, 200, "POST", "/api/v1/auth/forgot-password", M{"email": "nobody@example.org"})
	must(t, 200, "POST", "/api/v1/auth/forgot-password", M{"email": a.email})
	for i := 0; i < 50 && len(good.to(a.email)) < 2; i++ {
		time.Sleep(100 * time.Millisecond)
	}
	_, p = parts(t, good.to(a.email)[1].data)
	tok = link.FindStringSubmatch(p["text/plain"])[1]
	must(t, 200, "POST", "/api/v1/auth/reset-password", M{"token": tok, "password": "Qw8!zRt53#pXmN"})
	must(t, 400, "POST", "/api/v1/auth/reset-password", M{"token": tok, "password": "Qw8!zRt53#pXmK"})
	must(t, 401, "GET", "/api/v1/profile", nil, "Authorization", "Bearer "+two["access_token"].(string))
	login(password, 401)
	n := login("Qw8!zRt53#pXmN", 200)["data"].(M)
	must(t, 200, "POST", "/api/v1/auth/change-password", M{"old_password": "Qw8!zRt53#pXmN", "new_password": "Hj3!vKn72#wTgR"}, "Authorization", "Bearer "+n["access_token"].(string))
	login("Hj3!vKn72#wTgR", 200)
}

func TestTokenTypesAreNotInterchangeable(t *testing.T) {
	a := newAccount(t)
	d := must(t, 200, "POST", "/api/v1/auth/login", M{"email": a.email, "password": password})["data"].(M)
	access, refresh := d["access_token"].(string), d["refresh_token"].(string)
	must(t, 401, "GET", "/api/v1/profile", nil, "Authorization", "Bearer "+refresh)
	must(t, 401, "POST", "/api/v1/auth/refresh", M{"refresh_token": access})
	must(t, 200, "GET", "/api/v1/profile", nil, "Authorization", "Bearer "+access)
	must(t, 200, "POST", "/api/v1/auth/refresh", M{"refresh_token": refresh})
	must(t, 401, "POST", "/api/v1/auth/refresh", M{"refresh_token": refresh})
}

func TestMFA(t *testing.T) {
	a := newAccount(t)
	raw, _ := json.Marshal(a.do(t, 200, "POST", "/api/v1/mfa/setup", M{"password": password}))
	secret := regexp.MustCompile(`"secret":"([A-Z2-7]+)"`).FindStringSubmatch(string(raw))[1]
	codes := regexp.MustCompile(`"backup_codes":\["([^"]+)"`).FindStringSubmatch(string(raw))[1]
	code, _ := totp.GenerateCode(secret, time.Now())
	a.do(t, 200, "POST", "/api/v1/mfa/verify-setup", M{"code": code})
	out := must(t, 200, "POST", "/api/v1/auth/login", M{"email": a.email, "password": password})
	if out["status"] != "mfa_required" {
		t.Fatalf("MFA skipped: %v", out)
	}
	must(t, 200, "POST", "/api/v1/auth/login-mfa", M{"email": a.email, "password": password, "code": code})
	must(t, 200, "POST", "/api/v1/auth/login-backup-code", M{"email": a.email, "password": password, "backup_code": codes})
	must(t, 401, "POST", "/api/v1/auth/login-backup-code", M{"email": a.email, "password": password, "backup_code": codes})
	wrong := "000000"
	if code == wrong {
		wrong = "111111"
	}
	for i := 0; i < 5; i++ {
		must(t, 401, "POST", "/api/v1/auth/login-mfa", M{"email": a.email, "password": password, "code": wrong})
	}
	code, _ = totp.GenerateCode(secret, time.Now())
	must(t, 401, "POST", "/api/v1/auth/login-mfa", M{"email": a.email, "password": password, "code": code}) // locked
}

func TestCookieSessionsNeedCSRF(t *testing.T) {
	a := newAccount(t)
	d := must(t, 200, "POST", "/api/v1/auth/login", M{"email": a.email, "password": password})["data"].(M)
	cookie := "access_token=" + d["access_token"].(string)
	must(t, 403, "POST", "/api/v1/projects", M{"name": "p"}, "Cookie", cookie)
	must(t, 201, "POST", "/api/v1/projects", M{"name": "p"}, "Cookie", cookie, "X-CSRF-Token", d["csrf_token"].(string))
	code, _, h := call(t, "OPTIONS", "/api/v1/projects", nil, "Origin", "https://evil.example")
	if code != 403 || h.Get("Access-Control-Allow-Origin") != "" {
		t.Fatal("CORS allows any site")
	}
}

func TestRateLimitIgnoresUntrustedForwardedFor(t *testing.T) {
	limited := false
	for i := 0; i < 15; i++ {
		code, _, _ := call(t, "POST", "/api/v1/auth/login", M{"email": "x@example.org", "password": "x"}, "X-Forwarded-For", fmt.Sprintf("8.8.8.%d, 192.0.2.99", i))
		limited = limited || code == 429
	}
	if !limited {
		t.Fatal("changing X-Forwarded-For avoids the login limit")
	}
}

func TestUnsafeSettingsAreRefused(t *testing.T) {
	run := func(over ...string) string {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		c := exec.CommandContext(ctx, binary)
		c.Dir = filepath.Dir(binary)
		c.Env = append(append([]string{}, env...), over...)
		out, _ := c.CombinedOutput()
		return string(out)
	}
	for _, bad := range []string{"JWT_SECRET=short", "ENCRYPTION_KEY=nope"} {
		if !strings.Contains(run(bad), "Configuration error") {
			t.Fatalf("started with %s", bad)
		}
	}
	a := newAccount(t)
	out := a.do(t, 201, "POST", "/api/v1/email-services", M{"name": "x", "provider": "sendgrid", "from_email": "a@example.org", "configuration": M{"api_key": "SG.x"}})
	if !strings.Contains(out["webhook_url"].(string), "/webhooks/sendgrid/") {
		t.Fatal(out)
	}
}
