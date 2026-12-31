package files

import (
	"archive/zip"
	"bytes"
	"testing"
)

func zipped(names ...string) []byte {
	var b bytes.Buffer
	z := zip.NewWriter(&b)
	for _, n := range names {
		_, _ = z.Create(n)
	}
	_ = z.Close()
	return b.Bytes()
}

func TestCheck(t *testing.T) {
	for _, c := range []struct {
		name string
		data []byte
		ok   bool
	}{
		{"cv.PDF", []byte("%PDF-1.7"), true},
		{"photo.jpg", []byte("\xff\xd8\xff\xe0"), true},
		{"clip.mp4", []byte("\x00\x00\x00\x18ftypmp42"), true},
		{"notes.txt", []byte("héllo"), true},
		{"cv.docx", zipped("[Content_Types].xml", "word/document.xml"), true},
		{"cv.docx", zipped("word/document.xml", "word/vbaProject.bin"), false},
		{"cv.docx", zipped("xl/workbook.xml"), false},
		{"cv.docm", zipped("word/document.xml"), false},
		{"cv.pdf", []byte("MZ\x90\x00"), false},
		{"cv.pdf.exe", []byte("MZ"), false},
		{"page.html", []byte("<html>"), false},
		{"logo.svg", []byte("<svg>"), false},
		{"files.zip", zipped("a"), false},
		{"notes.txt", []byte("a\x00b"), false},
		{"x.webp", []byte("RIFF"), false},
		{"noending", []byte("x"), false},
	} {
		if _, err := Check(c.name, c.data); (err == nil) != c.ok {
			t.Errorf("%s: %v", c.name, err)
		}
	}
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		`C:\Users\me\cv.pdf`:     "cv.pdf",
		"../../etc/passwd.txt":   "passwd.txt",
		"cv\u202efdp.exe":        "cvfdp.exe",
		"a\r\nSet-Cookie: x.pdf": "aSet-Cookie x.pdf",
		"Lebenslauf Zoë.pdf":     "Lebenslauf Zoë.pdf",
		".htaccess":              "htaccess",
		"":                       "file",
	} {
		if got := CleanName(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}
