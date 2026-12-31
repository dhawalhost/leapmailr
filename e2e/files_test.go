package e2e

import (
	"bytes"
	bin "encoding/binary"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeScanner speaks enough of ClamAV's protocol, and finds "EICAR".
func fakeScanner(t *testing.T, broken *atomic.Bool) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = c.Close() }()
				if broken.Load() {
					return
				}
				head := make([]byte, 10)
				if _, err := io.ReadFull(c, head); err != nil || string(head) != "zINSTREAM\x00" {
					return
				}
				var data []byte
				for size := make([]byte, 4); ; {
					if _, err := io.ReadFull(c, size); err != nil {
						return
					}
					n := bin.BigEndian.Uint32(size)
					if n == 0 {
						break
					}
					part := make([]byte, n)
					if _, err := io.ReadFull(c, part); err != nil {
						return
					}
					data = append(data, part...)
				}
				if bytes.Contains(data, []byte("EICAR")) {
					_, _ = io.WriteString(c, "stream: Eicar-Test FOUND\x00")
				} else {
					_, _ = io.WriteString(c, "stream: OK\x00")
				}
			}()
		}
	}()
	return l.Addr().String()
}

type upload struct{ field, name, data string }

func submit(t *testing.T, path string, fields map[string]string, files ...upload) (int, string) {
	t.Helper()
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	for k, v := range fields {
		_ = w.WriteField(k, v)
	}
	for _, f := range files {
		p, _ := w.CreateFormFile(f.field, f.name)
		_, _ = io.WriteString(p, f.data)
	}
	_ = w.Close()
	req, _ := http.NewRequest("POST", base+path, &b)
	req.Header.Set("Content-Type", w.FormDataContentType())
	seq++
	req.Header.Set("X-Forwarded-For", fmt.Sprintf("203.1.%d.%d", seq/250, seq%250+1))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

func download(t *testing.T, a account, path string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest("GET", base+path, nil)
	req.Header.Set("Authorization", a.auth())
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header
}

func TestFilesInForms(t *testing.T) {
	var broken atomic.Bool
	broken.Store(true)
	withServer(t, "CLAMAV_ADDRESS="+fakeScanner(t, &broken))
	a, b := newAccount(t), newAccount(t)
	a.service(t, good.port, nil)
	owner := "files-" + a.id[:6] + "@example.com"
	_, closed := a.form(t, nil)
	pdf := "%PDF-1.7 " + strings.Repeat("x", 200)

	// An empty file field is not a file. A form has to allow files.
	if code, _ := submit(t, closed, map[string]string{"message": "hi"}, upload{"cv", "", ""}); code != 200 {
		t.Fatal(code)
	}
	if code, body := submit(t, closed, map[string]string{"message": "hi"}, upload{"cv", "cv.pdf", pdf}); code != 400 || !strings.Contains(body, "doesn't accept files") {
		t.Fatal(code, body)
	}

	form, path := a.form(t, M{"accept_files": true, "to_email": owner})
	for want, files := range map[string][]upload{
		"can't be sent":      {{"cv", "run.exe", "MZ"}},
		"what its name says": {{"cv", "cv.pdf", "MZ"}},
		"at most 5 files":    {{"a", "1.txt", "x"}, {"a", "2.txt", "x"}, {"a", "3.txt", "x"}, {"a", "4.txt", "x"}, {"a", "5.txt", "x"}, {"a", "6.txt", "x"}},
		"larger than 10 MB":  {{"cv", "a.txt", strings.Repeat("x", 6<<20)}, {"cv", "b.txt", strings.Repeat("x", 5<<20)}},
	} {
		if code, body := submit(t, path, nil, files...); code != 400 || !strings.Contains(body, want) {
			t.Errorf("want %q, got %d %s", want, code, body)
		}
	}
	if n := count(t, "SELECT count(*) FROM form_submissions WHERE form_id=$1", form); n != 0 {
		t.Fatal("a refused message was saved")
	}

	// Files wait for the scanner, even if it is down.
	if code, body := submit(t, path, map[string]string{"name": "Asha", "message": "See file"}, upload{"cv", `C:\me\my "cv".pdf`, pdf}, upload{"photo", "bad.txt", "EICAR"}); code != 200 {
		t.Fatal(code, body)
	}
	message := a.inbox(t, "?form_id="+form)[0].(M)
	find := func(name string) M {
		t.Helper()
		for _, f := range a.inbox(t, "?form_id="+form)[0].(M)["files"].([]any) {
			if strings.HasPrefix(f.(M)["name"].(string), name) {
				return f.(M)
			}
		}
		t.Fatal("no file " + name)
		return nil
	}
	at := func(name string) string {
		return "/api/v1/submissions/" + message["id"].(string) + "/files/" + find(name)["id"].(string)
	}
	if code, body, _ := download(t, a, at("my")); code != 400 || !strings.Contains(body, "being checked") {
		t.Fatal(code, body)
	}
	eventually(t, "no email", func() bool { return len(good.to(owner)) == 1 })
	_, p := parts(t, good.to(owner)[0].data)
	if m := p["text/plain"]; !strings.Contains(m, "my cv.pdf (in your inbox)") || strings.Contains(m, "%PDF") {
		t.Fatal(m)
	}

	broken.Store(false)
	submit(t, path, map[string]string{"message": "wakes the scanner"}, upload{"x", "x.txt", "fine"})
	eventually(t, "not scanned", func() bool {
		return count(t, "SELECT count(*) FROM submission_files WHERE user_id=$1 AND status='waiting'", a.id) == 0
	})
	message = a.inbox(t, "?form_id="+form)[1].(M)
	files := message["files"].([]any)
	got := map[string]M{}
	for _, f := range files {
		got[f.(M)["name"].(string)] = f.(M)
	}
	if got["my cv.pdf"]["status"] != "clean" || got["bad.txt"]["status"] != "blocked" || got["bad.txt"]["virus"] != "Eicar-Test" {
		t.Fatalf("%v", got)
	}
	here := "/api/v1/submissions/" + message["id"].(string) + "/files/"
	code, body, h := download(t, a, here+got["my cv.pdf"]["id"].(string))
	if code != 200 || body != pdf || h.Get("Content-Disposition") != `attachment; filename="my cv.pdf"` || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Type") != "application/pdf" {
		t.Fatal(code, h)
	}
	if code, _, _ := download(t, a, here+got["bad.txt"]["id"].(string)); code != 400 {
		t.Fatal(code)
	}
	if code, _, _ := download(t, b, here+got["my cv.pdf"]["id"].(string)); code != 404 {
		t.Fatal("someone else can read it", code)
	}
	if n := count(t, "SELECT count(*) FROM file_contents c JOIN submission_files f ON f.id=c.file_id WHERE f.status='blocked'"); n != 0 {
		t.Fatal("a virus was kept")
	}

	// A full account refuses files, not messages.
	exec1(t, "UPDATE submission_files SET size = 100 * 1024 * 1024 WHERE user_id=$1", a.id)
	if code, body := submit(t, path, map[string]string{"message": "m"}, upload{"x", "x.txt", "fine"}); code != 400 || !strings.Contains(body, "without them") {
		t.Fatal(code, body)
	}
	if code, _ := submit(t, path, map[string]string{"message": "m"}); code != 200 {
		t.Fatal(code)
	}

	a.do(t, 204, "DELETE", "/api/v1/forms/"+form, nil)
	if n := count(t, "SELECT count(*) FROM file_contents WHERE file_id NOT IN (SELECT id FROM submission_files)") + count(t, "SELECT count(*) FROM submission_files WHERE user_id=$1", a.id); n != 0 {
		t.Fatal("files outlived their form")
	}
}
