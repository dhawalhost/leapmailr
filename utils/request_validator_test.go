package utils

import (
	"strings"
	"testing"

	"github.com/gin-gonic/gin/binding"
)

func TestRequestRulesAreAppliedAndExplained(t *testing.T) {
	type person struct {
		Email string `json:"email" binding:"required,email"`
		Role  string `json:"role,omitempty" binding:"omitempty,oneof=a b"`
	}
	type request struct {
		Name  string   `json:"name" binding:"required,max=3"`
		Tags  []string `json:"tags" binding:"max=1"`
		Limit *int     `json:"limit" binding:"omitempty,min=0"`
		One   person   `json:"one"`
	}
	binding.Validator = NewRequestValidator()
	check := func(body string) string {
		var r request
		if err := binding.JSON.BindBody([]byte(body), &r); err != nil {
			return err.Error()
		}
		return ""
	}
	for body, want := range map[string]string{
		`{"name":"abc","limit":0,"one":{"email":"a@example.com"}}`:                     "",
		`{"one":{"email":"a@example.com"}}`:                                            "name is required",
		`{"name":"abcd","one":{"email":"x"}}`:                                          "name must be at most 3 characters, email must be an email address",
		`{"name":"a","tags":["1","2"],"limit":-1,"one":{"email":"a@b.co","role":"c"}}`: "tags must be at most 1 items, limit must be at least 0, role must be one of: a, b",
	} {
		if got := check(body); got != want {
			t.Errorf("%s: got %q, want %q", body, got, want)
		}
	}
	if got := check(`{"name":1}`); !strings.Contains(got, "name") {
		t.Error(got)
	}
}
