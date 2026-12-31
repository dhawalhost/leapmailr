// Package files decides which files a stranger may send through a form, and
// asks a virus scanner about them.
package files

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits for one message.
const (
	MaxFiles = 5
	MaxBytes = 10 << 20 // together
)

type kind struct {
	mime  string
	check func([]byte) bool
}

func starts(prefixes ...string) func([]byte) bool {
	return func(b []byte) bool {
		for _, p := range prefixes {
			if bytes.HasPrefix(b, []byte(p)) {
				return true
			}
		}
		return false
	}
}

// at checks for a name inside the header of a media file.
func at(offset int, names ...string) func([]byte) bool {
	return func(b []byte) bool {
		if len(b) < offset {
			return false
		}
		return starts(names...)(b[offset:])
	}
}

func text(b []byte) bool { return utf8.Valid(b) && !bytes.ContainsRune(b, 0) }

// office accepts documents that hold no macros.
func office(folder string) func([]byte) bool {
	return func(b []byte) bool {
		z, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
		if err != nil {
			return false
		}
		found := false
		for _, f := range z.File {
			name := strings.ToLower(f.Name)
			if strings.Contains(name, "vbaproject") || strings.HasPrefix(name, "basic/") || strings.HasPrefix(name, "scripts/") {
				return false
			}
			found = found || strings.HasPrefix(name, folder)
		}
		return found
	}
}

// Programs, scripts, web pages, archives and old Office files are left out on
// purpose. The content has to match the name, so nothing is in disguise.
var kinds = map[string]kind{
	"pdf":  {"application/pdf", starts("%PDF-")},
	"png":  {"image/png", starts("\x89PNG\r\n\x1a\n")},
	"jpg":  {"image/jpeg", starts("\xff\xd8\xff")},
	"jpeg": {"image/jpeg", starts("\xff\xd8\xff")},
	"gif":  {"image/gif", starts("GIF87a", "GIF89a")},
	"webp": {"image/webp", func(b []byte) bool { return starts("RIFF")(b) && at(8, "WEBP")(b) }},
	"heic": {"image/heic", at(4, "ftyphei", "ftyphev", "ftypmif1")},
	"txt":  {"text/plain", text},
	"csv":  {"text/csv", text},
	"docx": {"application/vnd.openxmlformats-officedocument.wordprocessingml.document", office("word/")},
	"xlsx": {"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", office("xl/")},
	"pptx": {"application/vnd.openxmlformats-officedocument.presentationml.presentation", office("ppt/")},
	"odt":  {"application/vnd.oasis.opendocument.text", office("content.xml")},
	"ods":  {"application/vnd.oasis.opendocument.spreadsheet", office("content.xml")},
	"mp4":  {"video/mp4", at(4, "ftyp")},
	"mov":  {"video/quicktime", at(4, "ftyp", "moov", "wide", "free")},
	"m4a":  {"audio/mp4", at(4, "ftyp")},
	"mp3":  {"audio/mpeg", starts("ID3", "\xff\xfb", "\xff\xf3", "\xff\xf2")},
	"wav":  {"audio/wav", func(b []byte) bool { return starts("RIFF")(b) && at(8, "WAVE")(b) }},
}

// ErrKind is shown to the person who sends the file.
var ErrKind = errors.New("can't be sent. Pictures, PDF, Word, Excel, PowerPoint, text, audio and video files are fine")

// Check returns the type of a file, or why it isn't accepted.
func Check(name string, data []byte) (mime string, err error) {
	k, ok := kinds[strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")]
	if !ok {
		return "", fmt.Errorf("%s %w", name, ErrKind)
	}
	if !k.check(data) {
		return "", fmt.Errorf("%s is damaged, contains macros or isn't what its name says", name)
	}
	return k.mime, nil
}

// CleanName returns a file name that is safe to show and to save. Characters
// that turn text around are removed, because they can hide the real ending.
func CleanName(name string) string {
	name = path.Base(strings.ReplaceAll(strings.ToValidUTF8(name, ""), `\`, "/"))
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) || strings.ContainsRune(`<>:"|?*/`, r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(strings.TrimLeft(name, "."))
	ext := path.Ext(name)
	base := []rune(strings.TrimSuffix(name, ext))
	if len(ext) > 10 || len(base) == 0 {
		return "file"
	}
	return string(base[:min(len(base), 100)]) + ext
}
