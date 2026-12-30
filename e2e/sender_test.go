package e2e

import (
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// fakeDNS answers TXT questions. A name with no records doesn't exist, and one
// that maps to "servfail" gets an error.
type fakeDNS struct {
	addr string
	mu   sync.Mutex
	txt  map[string][]string
}

func newFakeDNS() *fakeDNS {
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	d := &fakeDNS{addr: c.LocalAddr().String(), txt: map[string][]string{}}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, from, err := c.ReadFrom(buf)
			if err != nil {
				return
			}
			var m dnsmessage.Message
			if m.Unpack(buf[:n]) != nil || len(m.Questions) == 0 {
				continue
			}
			q := m.Questions[0]
			d.mu.Lock()
			records := d.txt[strings.ToLower(strings.TrimSuffix(q.Name.String(), "."))]
			d.mu.Unlock()
			out := dnsmessage.Message{Header: dnsmessage.Header{ID: m.ID, Response: true, RecursionAvailable: true}, Questions: m.Questions[:1]}
			switch {
			case len(records) == 0:
				out.RCode = dnsmessage.RCodeNameError
			case records[0] == "servfail":
				out.RCode = dnsmessage.RCodeServerFailure
			default:
				for _, r := range records {
					out.Answers = append(out.Answers, dnsmessage.Resource{Header: dnsmessage.ResourceHeader{Name: q.Name, Type: dnsmessage.TypeTXT, Class: dnsmessage.ClassINET, TTL: 1},
						Body: &dnsmessage.TXTResource{TXT: []string{r}}})
				}
			}
			if raw, err := out.Pack(); err == nil {
				_, _ = c.WriteTo(raw, from)
			}
		}
	}()
	return d
}

func (d *fakeDNS) set(name string, records ...string) {
	d.mu.Lock()
	d.txt[name] = records
	d.mu.Unlock()
}

func (a account) addDomain(t *testing.T, domain string) M {
	t.Helper()
	return a.do(t, 201, "POST", "/api/v1/sender-domains", M{"domain": domain})["domain"].(M)
}

func (a account) checkDomain(t *testing.T, d M) M {
	t.Helper()
	return a.do(t, 200, "POST", "/api/v1/sender-domains/"+d["id"].(string)+"/check", nil)["domain"].(M)
}

func TestOnlyVerifiedDomainsCanSend(t *testing.T) {
	a, b := newAccount(t), newAccount(t)
	host := unique("shop") + ".example"
	svc := a.service(t, good.port, M{"from_email": "hello@news." + host})
	if why, _ := svc["sender_problem"].(string); !strings.Contains(why, "news."+host+" is not verified") {
		t.Fatalf("%v", svc)
	}
	tmpl := a.tmpl(t, "<p>x</p>", nil)
	refuse := func(what string, body M) {
		t.Helper()
		body["template_id"], body["service_id"] = tmpl, svc["id"]
		if e := a.do(t, 400, "POST", "/api/v1/email/send", body)["error"]; !strings.Contains(e.(string), "not v") && !strings.Contains(e.(string), "can only be used") {
			t.Fatalf("%s: %v", what, e)
		}
	}
	if set := a.do(t, 200, "GET", "/api/v1/analytics/overview", nil)["data"].(M)["setup"].(M); set["service"] != true || set["sender"] != false {
		t.Fatalf("%v", set)
	}
	refuse("unverified", M{"to_email": "v1@example.com"})
	a.do(t, 400, "POST", "/api/v1/email/send-bulk", M{"template_id": tmpl, "service_id": svc["id"], "recipients": []M{{"email": "v1@example.com"}}})
	if r := a.do(t, 200, "POST", "/api/v1/email-services/"+svc["id"].(string)+"/test", M{"to_email": "v1@example.com"}); r["success"] != false {
		t.Fatalf("%v", r)
	}

	// The list already knows the provider's domain. Its parent covers it too.
	var names []string
	for _, d := range a.do(t, 200, "GET", "/api/v1/sender-domains", nil)["domains"].([]any) {
		names = append(names, d.(M)["domain"].(string))
	}
	if !strings.Contains(strings.Join(names, " "), "news."+host) {
		t.Fatalf("%v", names)
	}
	d, other := a.addDomain(t, "Someone@"+strings.ToUpper(host)), b.addDomain(t, host)
	if d["domain"] != host || d["record_name"] != "_leapmailr."+host || d["record_value"] == other["record_value"] {
		t.Fatalf("%v %v", d, other)
	}
	if a.checkDomain(t, d)["verified_at"] != nil {
		t.Fatal("verified without a record")
	}
	dns.set("_leapmailr."+host, "unrelated", other["record_value"].(string))
	if a.checkDomain(t, d)["verified_at"] != nil {
		t.Fatal("verified with someone else's record")
	}
	dns.set("_leapmailr."+host, "unrelated", d["record_value"].(string))
	dns.set(host, "v=spf1 -all")
	if got := a.checkDomain(t, d); got["verified_at"] == nil || got["spf"] != true || got["dmarc"] != false {
		t.Fatalf("%v", got)
	}
	a.wait(t, a.send(t, M{"template_id": tmpl, "service_id": svc["id"], "to_email": "v2@example.com"}), "sent")
	if m := one(t, good, "v2@example.com"); !strings.Contains(m.from, "hello@news."+host) {
		t.Fatal(m.from)
	}

	// Every other way to name a sender is checked too.
	for _, from := range []string{"ceo@bank.example", "x@" + host + ".evil.example", "x@evil" + host, "someone@gmail.com"} {
		refuse(from, M{"to_email": "v3@example.com", "from_email": from})
	}
	fake := a.tmpl(t, "<p>x</p>", M{"from_email": "ceo@bank.example"})
	a.do(t, 400, "POST", "/api/v1/email/send", M{"template_id": fake, "service_id": svc["id"], "to_email": "v3@example.com"})
	if len(good.to("v1@example.com"))+len(good.to("v3@example.com")) != 0 {
		t.Fatal("an email went out from an unverified address")
	}

	// Nobody else can use, check or remove it.
	path := "/api/v1/sender-domains/" + d["id"].(string)
	b.do(t, 404, "POST", path+"/check", nil)
	b.do(t, 404, "DELETE", path, nil)
	bs := b.service(t, good.port, M{"from_email": "x@" + host})
	b.do(t, 400, "POST", "/api/v1/email/send", M{"template_id": b.tmpl(t, "<p>x</p>", nil), "service_id": bs["id"], "to_email": "v4@example.com"})

	for _, bad := range []string{"gmail.com", "co.uk", "github.io", "localhost", "127.0.0.1", "", "a b.com"} {
		a.do(t, 400, "POST", "/api/v1/sender-domains", M{"domain": bad})
	}

	// An email that waits is refused if the domain is gone by then.
	later := a.send(t, M{"template_id": tmpl, "service_id": svc["id"], "to_email": "v5@example.com", "schedule_at": time.Now().Add(time.Second).Format(time.RFC3339Nano)})
	a.do(t, 204, "DELETE", path, nil)
	if e := a.wait(t, later, "failed", "sent"); e["status"] != "failed" || !strings.Contains(e["error_message"].(string), "is not verified") {
		t.Fatalf("%v", e)
	}
}

func TestFailoverSkipsUnverifiedBackup(t *testing.T) {
	a := newAccount(t)
	main := a.service(t, 1, nil) // nothing listens there
	a.service(t, backup.port, M{"from_email": "ceo@bank.example", "failover_priority": 1})
	a.service(t, good.port, M{"from_email": "third@example.net", "failover_priority": 2})
	to := unique("fo") + "@example.com"
	e := a.wait(t, a.send(t, M{"template_id": a.tmpl(t, "<p>x</p>", nil), "service_id": main["id"], "to_email": to}), "sent")
	if len(backup.to(to)) != 0 || !strings.Contains(one(t, good, to).from, "third@example.net") {
		t.Fatalf("%v", e["attempts"])
	}
}

func TestMissingRecordWarnsThenStops(t *testing.T) {
	a := newAccount(t)
	host := unique("gone") + ".example"
	d := a.addDomain(t, host)
	dns.set("_leapmailr."+host, d["record_value"].(string))
	a.checkDomain(t, d)
	state := func() (verified, missing bool) {
		if err := db.QueryRow("SELECT verified_at IS NOT NULL, missing_since IS NOT NULL FROM sender_domains WHERE id=$1", d["id"]).Scan(&verified, &missing); err != nil {
			t.Fatal(err)
		}
		return
	}
	daily := func(more string) {
		t.Helper()
		if _, err := db.Exec("UPDATE sender_domains SET checked_at = now() - interval '25 hours' "+more+" WHERE id=$1", d["id"]); err != nil {
			t.Fatal(err)
		}
		_ = proc.Process.Kill()
		_ = proc.Wait()
		start() // looks at due domains on start and then every hour
	}

	dns.set("_leapmailr."+host, "servfail")
	daily("")
	time.Sleep(time.Second)
	if v, m := state(); !v || m {
		t.Fatal("a DNS outage counted as a missing record")
	}
	dns.set("_leapmailr." + host)
	daily("")
	eventually(t, "no warning", func() bool { return len(alerts(t, a)) == 1 })
	if v, m := state(); !v || !m || !strings.Contains(alerts(t, a)[0].(M)["title"].(string), "is missing") {
		t.Fatal("stopped without a warning")
	}
	daily(", missing_since = now() - interval '6 days'")
	eventually(t, "still verified", func() bool { v, _ := state(); return !v })
	eventually(t, "no alert", func() bool {
		l := alerts(t, a)
		return len(l) == 1 && strings.Contains(l[0].(M)["title"].(string), "have stopped")
	})
	dns.set("_leapmailr."+host, d["record_value"].(string))
	a.checkDomain(t, d)
	if v, _ := state(); !v || len(alerts(t, a)) != 0 {
		t.Fatal("the record is back, but the domain is not")
	}
}

func TestProvidersThatCheckSendersNeedNoRecord(t *testing.T) {
	a := newAccount(t)
	host := unique("sg") + ".example"
	add := func(from string) string {
		t.Helper()
		why, _ := a.do(t, 201, "POST", "/api/v1/email-services", M{"name": "x", "provider": "sendgrid", "from_email": from, "configuration": M{"api_key": "SG.x"}})["sender_problem"].(string)
		return why
	}
	if why := add("hello@" + host); why != "" {
		t.Fatal(why)
	}
	if n := len(a.do(t, 200, "GET", "/api/v1/sender-domains", nil)["domains"].([]any)); n != 0 {
		t.Fatalf("asks for %d records nobody needs", n)
	}
	if why := add("someone@gmail.com"); !strings.Contains(why, "smtp.gmail.com") {
		t.Fatal(why)
	}
	// The same address through an ordinary server still needs our record.
	if why, _ := a.service(t, good.port, M{"from_email": "hello@" + host})["sender_problem"].(string); !strings.Contains(why, "not verified") {
		t.Fatal(why)
	}
}
