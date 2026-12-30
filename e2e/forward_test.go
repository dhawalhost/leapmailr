package e2e

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

type hook struct {
	path   string
	body   M
	raw    string
	header http.Header
}

// otherApp stands in for Slack, Discord and web addresses.
type otherApp struct {
	*httptest.Server
	mu    sync.Mutex
	got   []hook
	reply func(n int, w http.ResponseWriter) // n counts requests from 1
}

func newOtherApp(t *testing.T, reply func(n int, w http.ResponseWriter)) *otherApp {
	o := &otherApp{reply: reply}
	o.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		h := hook{path: r.URL.Path, raw: string(raw), header: r.Header}
		_ = json.Unmarshal(raw, &h.body)
		o.mu.Lock()
		o.got = append(o.got, h)
		n, reply := len(o.got), o.reply
		o.mu.Unlock()
		if reply != nil {
			reply(n, w)
		}
	}))
	t.Cleanup(o.Close)
	return o
}

func (o *otherApp) all() []hook { o.mu.Lock(); defer o.mu.Unlock(); return append([]hook{}, o.got...) }

func (o *otherApp) set(reply func(int, http.ResponseWriter)) {
	o.mu.Lock()
	o.reply = reply
	o.mu.Unlock()
}

func (a account) destination(t *testing.T, form, kind, address string) (id, secret string) {
	t.Helper()
	r := a.do(t, 201, "POST", "/api/v1/forms/"+form+"/destinations", M{"kind": kind, "address": address})
	secret, _ = r["secret"].(string)
	return r["destination"].(M)["id"].(string), secret
}

func (a account) forwards(t *testing.T) []any {
	t.Helper()
	return a.inbox(t, "")[0].(M)["forwards"].([]any)
}

func TestFormMessagesReachOtherApps(t *testing.T) {
	app := newOtherApp(t, nil)
	a, b := newAccount(t), newAccount(t)
	a.service(t, good.port, nil)
	form, path := a.form(t, nil)
	a.destination(t, form, "slack", app.URL+"/slack")
	a.destination(t, form, "discord", app.URL+"/discord")
	hookID, secret := a.destination(t, form, "webhook", app.URL+"/hook?token=hidden-token")

	must(t, 200, "POST", path, M{"name": "Asha", "email": "asha@example.com", "message": "Hello <there>"})
	eventually(t, "not every app got it", func() bool { return len(app.all()) == 3 })
	for _, h := range app.all() {
		if !strings.Contains(h.raw, "Asha") || !strings.Contains(h.raw, "asha@example.com") {
			t.Fatal(h.raw)
		}
		if h.path != "/hook" {
			continue
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(h.header.Get("X-Webhook-Timestamp") + "." + h.raw))
		if h.header.Get("X-Webhook-Signature") != "sha256="+hex.EncodeToString(mac.Sum(nil)) {
			t.Fatal("wrong signature")
		}
		if h.body["event"] != "form.message" || h.body["form"].(M)["id"] != form || h.body["fields"].(M)["message"] != "Hello <there>" {
			t.Fatalf("%v", h.body)
		}
	}
	eventually(t, "the inbox doesn't show it", func() bool {
		sent := 0
		for _, f := range a.forwards(t) {
			if f.(M)["status"] == "sent" {
				sent++
			}
		}
		return sent == 3
	})

	// The address and the secret are never shown again, and aren't stored readable.
	list := a.do(t, 200, "GET", "/api/v1/forms", nil)
	shown, _ := json.Marshal(list)
	if n := len(list["forms"].([]any)[0].(M)["destinations"].([]any)); n != 3 || strings.Contains(string(shown), "hidden-token") || strings.Contains(string(shown), secret) {
		t.Fatalf("%s", shown)
	}
	if left := find(t, "hidden-token", secret); len(left) != 0 {
		t.Fatalf("readable in %v", left)
	}

	// Nobody else can use or change them.
	one := "/api/v1/forms/" + form + "/destinations/" + hookID
	b.do(t, 404, "POST", "/api/v1/forms/"+form+"/destinations", M{"kind": "slack", "address": app.URL})
	b.do(t, 404, "POST", one+"/test", nil)
	b.do(t, 404, "DELETE", one, nil)
	b.do(t, 404, "POST", "/api/v1/submissions/"+a.inbox(t, "")[0].(M)["id"].(string)+"/forward", nil)

	a.do(t, 200, "POST", one+"/test", nil)
	if n := len(app.all()); n != 4 {
		t.Fatalf("%d requests", n)
	}
	a.do(t, 204, "DELETE", one, nil)
	must(t, 200, "POST", path, M{"message": "after"})
	eventually(t, "the others stopped", func() bool { return len(app.all()) == 6 })
	if len(a.forwards(t)) != 2 {
		t.Fatal("a removed app still gets messages")
	}

	a.destination(t, form, "webhook", app.URL)
	a.destination(t, form, "webhook", app.URL)
	a.destination(t, form, "webhook", app.URL)
	a.do(t, 400, "POST", "/api/v1/forms/"+form+"/destinations", M{"kind": "webhook", "address": app.URL})
	a.do(t, 204, "DELETE", "/api/v1/forms/"+form, nil)
	if count(t, "SELECT count(*) FROM form_destinations WHERE user_id=$1", a.id)+count(t, "SELECT count(*) FROM forwards WHERE user_id=$1", a.id) != 0 {
		t.Fatal("destinations outlived their form")
	}
}

func TestForwardingRetriesWithoutLosingAnything(t *testing.T) {
	app := newOtherApp(t, func(n int, w http.ResponseWriter) {
		switch n {
		case 1:
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
		case 2:
			w.WriteHeader(503)
		}
	})
	a := newAccount(t)
	a.service(t, good.port, nil)
	form, path := a.form(t, nil)
	a.destination(t, form, "webhook", app.URL)
	must(t, 200, "POST", path, M{"message": "one"})
	eventually(t, "it never arrived", func() bool { return a.forwards(t)[0].(M)["status"] == "sent" })
	got := app.all()
	if len(got) != 3 || got[0].header.Get("Idempotency-Key") != got[2].header.Get("Idempotency-Key") || got[0].raw != got[2].raw {
		t.Fatalf("%d requests", len(got))
	}
	// Being asked to slow down is not a failure.
	if n := a.forwards(t)[0].(M)["attempts"]; n != 2.0 {
		t.Fatalf("%v attempts", n)
	}
	if len(alerts(t, a)) != 0 {
		t.Fatal("alert for a problem that fixed itself")
	}
}

func TestForwardingAlertAndResend(t *testing.T) {
	app := newOtherApp(t, func(_ int, w http.ResponseWriter) { w.WriteHeader(404) })
	a := newAccount(t)
	a.service(t, good.port, nil)
	form, path := a.form(t, M{"name": "Contact"})
	id, _ := a.destination(t, form, "slack", app.URL+"/secret-part")
	if e := a.do(t, 400, "POST", "/api/v1/forms/"+form+"/destinations/"+id+"/test", nil)["error"].(string); !strings.Contains(e, "Slack doesn't know this webhook") {
		t.Fatal(e)
	}
	must(t, 200, "POST", path, M{"message": "one"})
	eventually(t, "no alert", func() bool { return len(alerts(t, a)) == 1 })
	alert := alerts(t, a)[0].(M)
	if alert["title"] != "Messages from Contact are not reaching Slack" || strings.Contains(alert["message"].(string), "secret-part") {
		t.Fatalf("%v", alert)
	}
	row := a.inbox(t, "")[0].(M)
	if f := row["forwards"].([]any)[0].(M); f["status"] != "failed" || f["attempts"] != 1.0 {
		t.Fatalf("%v", f)
	}
	app.set(nil)
	send := "/api/v1/submissions/" + row["id"].(string) + "/forward"
	a.do(t, 202, "POST", send, nil)
	eventually(t, "not sent again", func() bool { return a.forwards(t)[0].(M)["status"] == "sent" && len(alerts(t, a)) == 0 })
	a.do(t, 404, "POST", send, nil) // nothing left to send

	// A message deleted while it waits is not sent.
	app.set(func(_ int, w http.ResponseWriter) { w.Header().Set("Retry-After", "2"); w.WriteHeader(429) })
	n := len(app.all())
	must(t, 200, "POST", path, M{"message": "two"})
	eventually(t, "never tried", func() bool { return len(app.all()) == n+1 })
	a.do(t, 204, "PATCH", "/api/v1/submissions", M{"ids": []any{a.inbox(t, "")[0].(M)["id"]}, "action": "delete"})
	eventually(t, "still queued", func() bool {
		return count(t, "SELECT count(*) FROM forwards WHERE user_id=$1 AND run_at IS NOT NULL", a.id) == 0
	})
	if len(app.all()) != n+1 {
		t.Fatal("sent a deleted message")
	}
}
