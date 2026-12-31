package handlers

import (
	"errors"
	"net/http"
	"strings"

	"github.com/dhawalhost/leapmailr/files"
	"github.com/dhawalhost/leapmailr/middleware"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/service"
	"github.com/gin-gonic/gin"
)

// ListFormsHandler lists the user's forms
func ListFormsHandler(c *gin.Context) {
	forms, err := service.NewFormService().List(currentUser(c).ID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"forms": forms})
}

// CreateFormHandler creates a form
func CreateFormHandler(c *gin.Context) {
	var req models.FormRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	form, err := service.NewFormService().Create(req, currentUser(c).ID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusCreated, form)
}

// GetFormHandler returns one form
func GetFormHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	form, err := service.NewFormService().Get(id, currentUser(c).ID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, form)
}

// UpdateFormHandler replaces a form's settings
func UpdateFormHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	var req models.FormRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	form, err := service.NewFormService().Update(id, req, currentUser(c).ID)
	if err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, form)
}

// DeleteFormHandler deletes a form
func DeleteFormHandler(c *gin.Context) {
	id, ok := pathID(c, "id")
	if !ok {
		return
	}
	if err := service.NewFormService().Delete(id, currentUser(c).ID); err != nil {
		respondError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func submitForm(c *gin.Context, key string, fields map[string]interface{}, uploads []service.Upload) bool {
	if !middleware.Allow("form-ip:"+key+":"+c.ClientIP(), 5) || !middleware.Allow("form:"+key, 60) {
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "Too many submissions. Please try again in a minute."})
		return false
	}
	err := service.NewFormService().Submit(key, c.GetHeader("Origin"), fields, uploads)
	if service.IsNotFound(err) {
		c.JSON(http.StatusNotFound, gin.H{"error": "This form doesn't exist or is turned off"})
		return false
	}
	if err != nil {
		respondError(c, err)
		return false
	}
	return true
}

// SubmitFormHandler accepts a public submission as JSON or a plain HTML form
func SubmitFormHandler(c *gin.Context) {
	isJSON := strings.HasPrefix(c.ContentType(), "application/json")
	fields := map[string]interface{}{}
	var uploads []service.Upload
	if isJSON {
		if err := c.ShouldBindJSON(&fields); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid form data"})
			return
		}
	} else {
		if err := c.Request.ParseMultipartForm(files.MaxBytes + 1<<20); err != nil && !errors.Is(err, http.ErrNotMultipart) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid form data"})
			return
		}
		for k, v := range c.Request.PostForm {
			fields[k] = strings.Join(v, ", ")
		}
		var err error
		if uploads, err = readUploads(c.Request.MultipartForm); err != nil {
			respondError(c, err)
			return
		}
	}
	if !submitForm(c, c.Param("key"), fields, uploads) {
		return
	}
	if !isJSON && strings.Contains(c.GetHeader("Accept"), "text/html") {
		c.Data(http.StatusOK, "text/html; charset=utf-8", []byte(`<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Thank you</title><body style="font:16px system-ui;max-width:28rem;margin:15vh auto;padding:0 1.5rem"><h1>Thank you</h1><p>Your message has been sent.</p></body>`))
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success"})
}

// SendFormHandler keeps EmailJS-style requests working. user_id is a form key;
// service_id and template_id are ignored because the form decides them.
func SendFormHandler(c *gin.Context) {
	var body struct {
		FormKey string                 `json:"user_id" binding:"required"`
		Params  map[string]interface{} `json:"template_params" binding:"required"`
		Captcha string                 `json:"captcha_token"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "user_id (your form key) and template_params are required"})
		return
	}
	if body.Captcha != "" {
		body.Params["captcha_token"] = body.Captcha
	}
	if submitForm(c, body.FormKey, body.Params, nil) {
		c.JSON(http.StatusOK, "OK")
	}
}
