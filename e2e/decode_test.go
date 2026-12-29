package e2e

import (
	"encoding/base64"
	"io"
	"mime/quotedprintable"
)

func decode(encoding string, r io.Reader) string {
	switch encoding {
	case "quoted-printable":
		r = quotedprintable.NewReader(r)
	case "base64":
		r = base64.NewDecoder(base64.StdEncoding, r)
	}
	b, _ := io.ReadAll(r)
	return string(b)
}
