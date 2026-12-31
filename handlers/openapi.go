package handlers

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"sync"

	"github.com/gin-gonic/gin"
	"go.yaml.in/yaml/v3"
)

// openAPI describes the public part of the API. The documentation page and
// e2e/docs_test.go, which calls every example in it, are built on this file.
//
//go:embed openapi.yaml
var openAPI []byte

var openAPIJSON = sync.OnceValues(func() ([]byte, error) {
	var spec map[string]any
	if err := yaml.Unmarshal(openAPI, &spec); err != nil {
		return nil, err
	}
	return json.Marshal(spec)
})

// OpenAPIHandler serves the description for tools that read OpenAPI
func OpenAPIHandler(c *gin.Context) {
	spec, err := openAPIJSON()
	if err != nil {
		respondError(c, err)
		return
	}
	c.Header("Access-Control-Allow-Origin", "*")
	c.Header("Cache-Control", "public, max-age=3600")
	c.Data(http.StatusOK, "application/json; charset=utf-8", spec)
}
