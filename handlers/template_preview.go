package handlers

import (
	"net/http"

	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/service"
	"github.com/gin-gonic/gin"
)

// PreviewTemplateHandler fills in a template that may not be saved yet
func PreviewTemplateHandler(c *gin.Context) {
	var req models.TemplatePreviewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	r, problem := service.NewTemplateService().Preview(req)
	if problem != nil {
		c.JSON(http.StatusOK, gin.H{"problem": problem})
		return
	}
	c.JSON(http.StatusOK, gin.H{"subject": r.Subject, "html": r.HTML, "text": r.Text})
}

// SendTestTemplateHandler sends a draft with sample values to one address
func SendTestTemplateHandler(c *gin.Context) {
	var req models.TemplatePreviewRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := service.NewTemplateService().SendTest(req, currentUser(c).ID); err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusAccepted, gin.H{"status": "queued"})
}
