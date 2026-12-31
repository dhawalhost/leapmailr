package handlers

import (
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"slices"

	"github.com/dhawalhost/leapmailr/files"
	"github.com/dhawalhost/leapmailr/service"
	"github.com/gin-gonic/gin"
)

// readUploads reads the files of a form. A file field that was left empty still
// arrives, without a name.
func readUploads(form *multipart.Form) (out []service.Upload, err error) {
	if form == nil {
		return nil, nil
	}
	fields := make([]string, 0, len(form.File))
	for f := range form.File {
		fields = append(fields, f)
	}
	slices.Sort(fields)
	for _, field := range fields {
		for _, h := range form.File[field] {
			if h.Filename == "" || h.Size == 0 {
				continue
			}
			if len(out) > files.MaxFiles {
				return out, nil // refused later
			}
			f, err := h.Open()
			if err != nil {
				return nil, err
			}
			data, err := io.ReadAll(f)
			_ = f.Close()
			if err != nil {
				return nil, err
			}
			out = append(out, service.Upload{Field: field, Name: h.Filename, Data: data})
		}
	}
	return out, nil
}

// DownloadFileHandler returns a file that came with a form message. It is only
// ever saved, never shown by the browser on this address.
func DownloadFileHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	file, ok := pathID(c, "file")
	if !ok {
		return
	}
	f, data, err := service.NewFormService().File(file, id, currentUser(c).ID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.Header("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": f.Name}))
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "sandbox; default-src 'none'")
	c.Header("Cache-Control", "private, no-store")
	c.Data(http.StatusOK, f.Type, data)
}
