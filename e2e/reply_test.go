package e2e

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

func inbound(t *testing.T, secret, to, raw string) int {
	t.Helper()
	req, _ := http.NewRequest("POST", base+"/api/v1/inbound", strings.NewReader(strings.ReplaceAll(raw, "\n", "\r\n")))
	req.Header.Set("Authorization", "Bearer "+secret)
	req.Header.Set("X-Envelope-To", to)
	req.Header.Set("Content-Type", "message/rfc822")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

func TestConversation(t *testing.T) {
	withServer(t, "INBOUND_DOMAIN=in.example.org", "INBOUND_SECRET=letmein")
	a, b := newAccount(t), newAccount(t)
	a.service(t, good.port, nil)
	form, path := a.form(t, M{"to_email": "owner-" + a.id[:6] + "@example.com"})
	visitor := "asha-" + a.id[:6] + "@example.com"
	must(t, 200, "POST", path, M{"name": "Asha", "email": visitor, "message": "Do you ship <b>to</b> Goa?"})
	must(t, 200, "POST", path, M{"name": "Leo", "message": "no address"})
	get := func(name string) M {
		t.Helper()
		for _, m := range a.inbox(t, "") {
			if m.(M)["name"] == name {
				return m.(M)
			}
		}
		t.Fatal("no message from " + name)
		return nil
	}
	url := "/api/v1/submissions/" + get("Asha")["id"].(string) + "/replies"

	// Who may answer, and what.
	b.do(t, 404, "GET", url, nil)
	b.do(t, 404, "POST", url, M{"body": "x"})
	a.do(t, 400, "POST", url, M{"body": "  "})
	a.do(t, 400, "POST", url, M{"body": strings.Repeat("x", 20001)})
	a.do(t, 400, "POST", "/api/v1/submissions/"+get("Leo")["id"].(string)+"/replies", M{"body": "x"})

	a.do(t, 202, "POST", url, M{"body": "Yes, <every> Monday.\nMara"})
	replies := func() []any { return a.do(t, 200, "GET", url, nil)["replies"].([]any) }
	eventually(t, "the reply was not sent", func() bool { return replies()[0].(M)["email_status"] == "sent" })
	first := good.to(visitor)[0].data
	for _, want := range []string{"Subject: Re: Contact", "Yes, &lt;every&gt; Monday.<br>", "> Do you ship <b>to</b> Goa?", "Do you ship &lt;b&gt;to&lt;/b&gt; Goa?"} {
		if !strings.Contains(strings.ReplaceAll(first, "=\r\n", ""), want) {
			t.Errorf("%q is missing in %s", want, first)
		}
	}
	address := regexp.MustCompile(`Reply-To: <(reply\+[0-9a-f]{56}@in\.example\.org)>`).FindStringSubmatch(first)
	id := regexp.MustCompile(`(?m)^Message-ID: <([^>]+)>`).FindStringSubmatch(first)
	if address == nil || id == nil || get("Asha")["replied_at"] == nil || get("Asha")["read_at"] == nil {
		t.Fatal(first)
	}

	// Only our mail server may hand over emails, and only to a real conversation.
	answer := func(id, extra, text string) string {
		return fmt.Sprintf("From: Asha Rao <%s>\nMessage-ID: <%s>\n%s\n%s\n\nOn Wed, 30 Dec 2026, Shop wrote:\n> Yes\n", visitor, id, extra, text)
	}
	for _, x := range [][2]string{{"wrong", address[1]}, {"letmein", "reply@in.example.org"}, {"letmein", strings.Replace(address[1], address[1][60:62], "zz", 1)},
		{"letmein", address[1][:61] + map[bool]string{true: "1", false: "0"}[address[1][61] == '0'] + address[1][62:]}} {
		if code := inbound(t, x[0], x[1], answer("a", "", "hacked")); code != 404 {
			t.Errorf("%v was answered with %d", x, code)
		}
	}
	for _, x := range []string{answer("auto", "Auto-Submitted: auto-replied\n", "I am away"), answer("one", "", "Great, thanks!"), answer("one", "", "Great, thanks!")} {
		if code := inbound(t, "letmein", strings.ToUpper(address[1]), x); code != 204 {
			t.Fatal(code)
		}
	}
	list := replies()
	if len(list) != 2 || list[1].(M)["body"] != "Great, thanks!" || list[1].(M)["from_visitor"] != true {
		t.Fatalf("%v", list)
	}
	if m := a.inbox(t, "")[0].(M); m["name"] != "Asha" || m["read_at"] != nil || m["answered_at"] == nil {
		t.Fatalf("an answer doesn't come to the top: %v", m)
	}
	if len(a.inbox(t, "?search=thanks")) != 1 {
		t.Fatal("answers can't be searched")
	}
	eventually(t, "the owner was not told", func() bool {
		for _, m := range good.to("owner-" + a.id[:6]) {
			if strings.Contains(m.data, "Asha answered") && strings.Contains(m.data, "Great, thanks!") && strings.Contains(m.data, visitor) {
				return true
			}
		}
		return false
	})

	// The second answer stays in the thread of the first.
	a.do(t, 202, "POST", url, M{"body": "Welcome"})
	eventually(t, "no second reply", func() bool { return len(good.to(visitor)) == 2 })
	second := good.to(visitor)[1].data
	if !strings.Contains(second, "In-Reply-To: <one>") || !strings.Contains(second, "<"+id[1]+">") || !strings.Contains(second, "> Great, thanks!") {
		t.Fatal(second)
	}

	a.do(t, 201, "POST", "/api/v1/suppressions", M{"email": visitor, "reason": "manual"})
	a.do(t, 400, "POST", url, M{"body": "x"})

	// Deleting the message deletes the conversation.
	a.do(t, 204, "PATCH", "/api/v1/submissions", M{"ids": []any{get("Asha")["id"]}, "action": "delete"})
	if count(t, "SELECT count(*) FROM submission_replies WHERE user_id=$1", a.id) != 0 {
		t.Fatal("replies are still there")
	}
	if code := inbound(t, "letmein", address[1], answer("late", "", "hello?")); code != 404 {
		t.Fatal(code)
	}
	a.do(t, 204, "DELETE", "/api/v1/forms/"+form, nil)
}

func TestRepliesWithoutAMailServer(t *testing.T) {
	a := newAccount(t)
	a.service(t, good.port, nil)
	_, path := a.form(t, M{"to_email": "mybox@example.com"})
	visitor := "v-" + a.id[:6] + "@example.com"
	must(t, 200, "POST", path, M{"email": visitor, "message": "Hi"})
	a.do(t, 202, "POST", "/api/v1/submissions/"+a.inbox(t, "")[0].(M)["id"].(string)+"/replies", M{"body": "Hello"})
	eventually(t, "no reply", func() bool { return len(good.to(visitor)) == 1 })
	if !strings.Contains(good.to(visitor)[0].data, "Reply-To: <mybox@example.com>") {
		t.Fatal(good.to(visitor)[0].data)
	}
	if code := inbound(t, "", "reply@x", "x"); code != 404 {
		t.Fatal(code)
	}
}
