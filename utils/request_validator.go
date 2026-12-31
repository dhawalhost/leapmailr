package utils

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"github.com/go-playground/validator/v10"
)

// RequestValidator checks the `binding` rules of request bodies for Gin and
// explains what is wrong in words, with the field names that callers use.
type RequestValidator struct{ rules *validator.Validate }

// NewRequestValidator creates a request validator
func NewRequestValidator() *RequestValidator {
	v := validator.New(validator.WithRequiredStructEnabled())
	v.SetTagName("binding")
	v.RegisterTagNameFunc(func(f reflect.StructField) string {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		return name
	})
	return &RequestValidator{v}
}

// Engine implements binding.StructValidator
func (v *RequestValidator) Engine() any { return v.rules }

// ValidateStruct implements binding.StructValidator
func (v *RequestValidator) ValidateStruct(obj any) error {
	t := reflect.TypeOf(obj)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return nil // maps and lists have no rules
	}
	var broken validator.ValidationErrors
	if err := v.rules.Struct(obj); !errors.As(err, &broken) {
		return err
	}
	said := make([]string, len(broken))
	for i, b := range broken {
		said[i] = explain(b)
	}
	return errors.New(strings.Join(said, ", "))
}

func explain(b validator.FieldError) string {
	unit := ""
	switch b.Kind() {
	case reflect.String:
		unit = " characters"
	case reflect.Slice:
		unit = " items"
		if b.Type().Elem().Kind() == reflect.Uint8 {
			unit = " bytes"
		}
	}
	switch b.Tag() {
	case "required":
		return b.Field() + " is required"
	case "email":
		return b.Field() + " must be an email address"
	case "max":
		return fmt.Sprintf("%s must be at most %s%s", b.Field(), b.Param(), unit)
	case "min":
		return fmt.Sprintf("%s must be at least %s%s", b.Field(), b.Param(), unit)
	case "len":
		return fmt.Sprintf("%s must have %s%s", b.Field(), b.Param(), unit)
	case "oneof":
		return b.Field() + " must be one of: " + strings.ReplaceAll(b.Param(), " ", ", ")
	}
	return b.Field() + " is not valid"
}

// ValidateContentType checks if content type is in allowed list
func ValidateContentType(contentType string, allowedTypes []string) bool {
	contentType = strings.ToLower(strings.TrimSpace(contentType))

	// Extract the main type (before semicolon)
	if idx := strings.Index(contentType, ";"); idx != -1 {
		contentType = strings.TrimSpace(contentType[:idx])
	}

	for _, allowed := range allowedTypes {
		if contentType == strings.ToLower(allowed) {
			return true
		}
	}

	return false
}

// Common content type lists
var (
	JSONContentTypes = []string{
		"application/json",
		"application/json; charset=utf-8",
	}

	MultipartContentTypes = []string{
		"multipart/form-data",
	}

	ImageContentTypes = []string{
		"image/jpeg",
		"image/jpg",
		"image/png",
		"image/gif",
		"image/webp",
		"image/svg+xml",
	}

	DocumentContentTypes = []string{
		"application/pdf",
		"application/msword",
		"application/vnd.openxmlformats-officedocument.wordprocessingml.document",
		"application/vnd.ms-excel",
		"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
		"text/plain",
		"text/csv",
	}

	AllowedAttachmentTypes = append(append([]string{}, ImageContentTypes...), DocumentContentTypes...)
)
