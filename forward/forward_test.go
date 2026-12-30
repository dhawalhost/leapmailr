package forward

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/dhawalhost/leapmailr/models"
	"github.com/google/uuid"
)

func TestCheck(t *testing.T) {
	for _, c := range []struct {
		kind, address string
		ok            bool
	}{
		{"slack", "https://hooks.slack.com/services/T/B/x", true},
		{"slack", "https://hooks.slack.com.evil.test/services/T/B/x", false},
		{"slack", "https://hooks.slack.com/", false},
		{"slack", "http://hooks.slack.com/services/T/B/x", false},
		{"discord", "https://discord.com/api/webhooks/1/x", true},
		{"discord", "https://discord.com@evil.test/api/webhooks/1/x", false},
		{"webhook", "https://example.com:8443/in?key=1", true},
		{"webhook", "https://user:pass@example.com/", false},
		{"webhook", "ftp://example.com/", false},
		{"webhook", "example.com", false},
		{"webhook", "", false},
		{"carrier-pigeon", "https://example.com/", false},
	} {
		if err := Check(c.kind, c.address); (err == nil) != c.ok {
			t.Errorf("%s %q: %v", c.kind, c.address, err)
		}
	}
}

func TestPrivateNetworkIsRefused(t *testing.T) {
	hit := false
	s := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hit = true }))
	defer s.Close()
	for _, address := range []string{s.URL + "/token-123", strings.Replace(s.URL, "127.0.0.1", "localhost", 1) + "/token-123", "https://169.254.169.254/token-123", "https://[::ffff:10.0.0.1]/token-123"} {
		err := Target{Kind: models.DestinationWebhook, Address: address}.Send(context.Background(), uuid.New(), Message{})
		if err == nil || hit || !strings.Contains(err.Error(), "private network") {
			t.Errorf("%s: %v", address, err)
		} else if strings.Contains(err.Error(), "token-123") {
			t.Errorf("the reason shows the secret address: %v", err)
		}
	}
}

func TestAnswers(t *testing.T) {
	t.Setenv("ALLOW_PRIVATE_SMTP", "true")
	code, after, followed := 200, "", false
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/elsewhere" {
			followed = true
		}
		w.Header().Set("Retry-After", after)
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(code)
	}))
	defer s.Close()
	for _, c := range []struct {
		kind        string
		code        int
		after       string
		fails, last bool
		wait        time.Duration
	}{
		{"slack", 200, "", false, false, 0},
		{"discord", 204, "", false, false, 0},
		{"slack", 404, "", true, true, 0},
		{"slack", 400, "", true, true, 0},
		{"slack", 408, "", true, false, 0},
		{"slack", 500, "", true, false, 0},
		{"webhook", 404, "", true, false, 0},
		{"webhook", 401, "", true, false, 0},
		{"webhook", 410, "", true, true, 0},
		{"webhook", 302, "", true, true, 0},
		{"slack", 429, "30", true, false, 30 * time.Second},
		{"discord", 429, "0.35", true, false, time.Second},
		{"webhook", 429, "", true, false, time.Second},
		{"webhook", 429, "9e99", true, false, time.Hour},
		{"webhook", 429, "NaN", true, false, time.Second},
		{"webhook", 429, "-5", true, false, time.Second},
	} {
		code, after = c.code, c.after
		err := Target{Kind: c.kind, Address: s.URL}.Send(context.Background(), uuid.New(), Message{})
		var e *Error
		if errors.As(err, &e) != c.fails || c.fails && (e.Final != c.last || e.Wait != c.wait) {
			t.Errorf("%s %d %q: %+v", c.kind, c.code, c.after, e)
		}
	}
	if followed {
		t.Error("followed a redirect")
	}
}

func asText(t *testing.T, v any) string {
	t.Helper()
	var b strings.Builder
	e := json.NewEncoder(&b)
	e.SetEscapeHTML(false)
	if err := e.Encode(v); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestVisitorsCannotCommandTheChat(t *testing.T) {
	m := Message{FormName: "Contact", Name: "<!channel>", Fields: map[string]any{"message": "<!here> <https://evil.test|your bank> [your bank](https://evil.test) @everyone", "ok": true, "count": 3.0}}
	slack, discord := asText(t, slackBody(m)), asText(t, discordBody(m))
	if strings.Contains(slack, `"<!`) || strings.Contains(slack, "\\n<!here>") || strings.Contains(slack, "<https://evil") || !strings.Contains(slack, "&lt;!here&gt;") {
		t.Error(slack)
	}
	if strings.Contains(discord, "](") && !strings.Contains(discord, `\\](`) || !strings.Contains(discord, `"allowed_mentions":{"parse":[]}`) {
		t.Error(discord)
	}
	if !strings.Contains(slack, "*Ok*\\nYes") || !strings.Contains(slack, "*Count*\\n3") {
		t.Error(slack)
	}
}

func TestLongMessagesFit(t *testing.T) {
	m := Message{FormName: strings.Repeat("f", 300), Name: strings.Repeat("n", 255), Fields: map[string]any{}}
	for i := range 50 {
		m.Fields[strings.Repeat("k", 90)+string(rune('A'+i))] = strings.Repeat("<😀", 1000)
	}
	blocks := slackBody(m).(map[string]any)["blocks"].([]any)
	if len(blocks) != maxAnswers+2 {
		t.Errorf("%d blocks", len(blocks))
	}
	for i, b := range blocks {
		text, ok := b.(map[string]any)["text"].(map[string]any)
		limit := 3000
		if i == 0 {
			limit = 150
		}
		if ok && length(text["text"].(string)) > limit {
			t.Errorf("block %d has %d characters", i, length(text["text"].(string)))
		}
	}
	e := discordBody(m).(map[string]any)["embeds"].([]any)[0].(map[string]any)
	if n := length(e["description"].(string)); n > 4096 || !strings.HasSuffix(e["description"].(string), "48 more in LeapMailr.") {
		t.Errorf("%d characters: %s", n, e["description"].(string)[len(e["description"].(string))-40:])
	}
	if length(e["title"].(string)) > 256 {
		t.Error("title too long")
	}
	if got := fit("abc", 4, nil); got != "abc" {
		t.Error(got)
	}
}
