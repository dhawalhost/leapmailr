package handlers

import (
	"errors"
	"net/http"
	"os"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/dhawalhost/leapmailr/config"
	"github.com/dhawalhost/leapmailr/models"
	"github.com/dhawalhost/leapmailr/service"
	"github.com/dhawalhost/leapmailr/utils"
)

const (
	googleCookie     = "google_trip"
	googleCookiePath = "/api/v1/auth/google/callback"
)

func setGoogleCookie(c *gin.Context, value string, age int) {
	// Lax, because the browser comes back from Google's site.
	utils.SetSecureCookie(c, utils.CookieConfig{Name: googleCookie, Value: value, MaxAge: age, Path: googleCookiePath,
		Secure: !config.GetConfig().IsDevelopment(), HttpOnly: true, SameSite: "Lax"})
}

func dashboard(c *gin.Context, path string) {
	base := strings.TrimSuffix(os.Getenv("APP_URL"), "/")
	if base == "" {
		base = "http://localhost:3000"
	}
	c.Header("Cache-Control", "no-store")
	c.Redirect(http.StatusSeeOther, base+path)
}

// AuthOptionsHandler tells the sign-in page what this server offers.
func AuthOptionsHandler(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"google": service.GoogleEnabled()})
}

// GoogleSignInHandler sends the browser to Google's sign-in page.
func GoogleSignInHandler(c *gin.Context) {
	address, cookie, err := service.StartGoogle(service.GoogleTrip{Purpose: service.GoogleSignIn})
	if err != nil {
		zap.S().Errorf("google sign-in: %v", err)
		dashboard(c, "/login/google?error=off")
		return
	}
	setGoogleCookie(c, cookie, 600)
	c.Header("Cache-Control", "no-store")
	c.Redirect(http.StatusSeeOther, address)
}

// startGoogle answers with the address of Google's page for the dashboard to open.
func startGoogle(c *gin.Context, trip service.GoogleTrip) {
	trip.UserID = currentUser(c).ID
	address, cookie, err := service.StartGoogle(trip)
	if errors.Is(err, service.ErrGoogleOff) {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "This server isn't set up to use Google. Ask its administrator to set GOOGLE_CLIENT_ID and GOOGLE_CLIENT_SECRET."})
		return
	}
	if err != nil {
		respondError(c, err)
		return
	}
	setGoogleCookie(c, cookie, 600)
	c.JSON(http.StatusOK, gin.H{"url": address})
}

// GoogleLinkHandler starts linking a Google account to the signed-in account.
func GoogleLinkHandler(c *gin.Context) {
	startGoogle(c, service.GoogleTrip{Purpose: service.GoogleLink})
}

// DriveConnectHandler starts connecting the customer's Google Drive.
func DriveConnectHandler(c *gin.Context) {
	startGoogle(c, service.GoogleTrip{Purpose: service.GoogleDrive})
}

// GmailConnectHandler starts connecting a Gmail account to send from.
func GmailConnectHandler(c *gin.Context) {
	if !service.GmailEnabled(currentUser(c)) {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "This server can't connect Gmail this way. Add it with an app password instead."})
		return
	}
	var req struct {
		ProjectID *uuid.UUID `json:"project_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if req.ProjectID != nil {
		if _, err := service.GetProjectByID(*req.ProjectID, currentUser(c).ID); err != nil {
			respondError(c, err)
			return
		}
	}
	startGoogle(c, service.GoogleTrip{Purpose: service.GoogleGmail, Project: req.ProjectID})
}

// GoogleUnlinkHandler stops signing in with Google.
func GoogleUnlinkHandler(c *gin.Context) {
	if err := service.NewAuthService().UnlinkGoogle(currentUser(c).ID); err != nil {
		respondError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success"})
}

// GoogleStatusHandler reports whether a Google account is linked.
func GoogleStatusHandler(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"enabled": service.GoogleEnabled(), "linked": currentUser(c).GoogleSub != nil, "gmail": service.GmailEnabled(currentUser(c))})
}

// googleProblem turns an error into a short code that the dashboard explains.
func googleProblem(err error) string {
	switch {
	case errors.Is(err, service.ErrGoogleExists):
		return "exists"
	case errors.Is(err, service.ErrGoogleUnverified):
		return "unverified"
	case errors.Is(err, service.ErrGoogleTaken):
		return "taken"
	case errors.Is(err, service.ErrGoogleOther):
		return "other"
	case service.IsInvalid(err):
		return "refused"
	}
	zap.S().Errorf("google: %v", err)
	return "failed"
}

// GoogleCallbackHandler is where Google sends the browser back to.
func GoogleCallbackHandler(c *gin.Context) {
	cookie, _ := c.Cookie(googleCookie)
	setGoogleCookie(c, "", -1)
	trip, err := service.ReadTrip(cookie, c.Query("state"))
	page := "/login/google"
	if trip != nil {
		page = map[string]string{service.GoogleSignIn: page, service.GoogleLink: "/dashboard/settings/security", service.GoogleConfirm: "/dashboard/settings/security", service.GoogleDrive: "/dashboard/settings/backups", service.GoogleGmail: "/dashboard/services"}[trip.Purpose]
	}
	if err != nil {
		dashboard(c, page+"?error=expired")
		return
	}
	if c.Query("code") == "" { // the person pressed Cancel
		dashboard(c, page+"?error=cancelled")
		return
	}

	switch trip.Purpose {
	case service.GoogleConfirm:
		var ticket string
		if ticket, err = service.NewAuthService().ConfirmWithGoogle(c.Request.Context(), trip, c.Query("code")); err == nil {
			dashboard(c, page+"#delete="+ticket)
			return
		}
	case service.GoogleLink:
		err = service.NewAuthService().LinkGoogle(c.Request.Context(), trip, c.Query("code"))
	case service.GoogleGmail:
		err = service.NewEmailServiceManager().ConnectGmail(c.Request.Context(), trip, c.Query("code"))
	case service.GoogleDrive:
		err = service.NewDriveService().Connect(c.Request.Context(), trip, c.Query("code"))
	default:
		var res *models.AuthResponse
		var ticket string
		res, ticket, err = service.NewAuthService().LoginWithGoogle(c.Request.Context(), trip, c.Query("code"), c.ClientIP(), c.Request.UserAgent())
		if err == nil && ticket != "" {
			dashboard(c, page+"#code="+ticket) // the fragment is never sent to a server
			return
		}
		if err == nil {
			var csrf string
			if csrf, err = utils.GetCSRFService().GenerateToken(res.User.ID); err == nil {
				utils.SetAuthCookies(c, res.AccessToken, res.RefreshToken, csrf, config.GetConfig().EnvMode)
			}
		}
	}
	if err != nil {
		dashboard(c, page+"?error="+googleProblem(err))
		return
	}
	dashboard(c, page+"?done=1")
}

// GoogleMFAHandler finishes a Google sign-in for people with two-step sign-in.
func GoogleMFAHandler(c *gin.Context) {
	var req struct {
		Ticket string `json:"ticket" binding:"required"`
		Code   string `json:"code" binding:"required"`
		Backup bool   `json:"backup"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "ticket and code are required"})
		return
	}
	res, err := service.NewAuthService().LoginWithGoogleMFA(req.Ticket, req.Code, req.Backup, c.ClientIP(), c.Request.UserAgent())
	if err != nil {
		respondError(c, err)
		return
	}
	startSession(c, http.StatusOK, res)
}

func driveProblem(c *gin.Context, err error) {
	switch {
	case errors.Is(err, service.ErrDriveOff):
		c.JSON(http.StatusConflict, gin.H{"error": "Connect your Google Drive first"})
	case service.IsNotFound(err), service.IsInvalid(err):
		respondError(c, err)
	default:
		zap.S().Errorf("drive: %v", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": "Google Drive could not be reached. Please try again, or connect it again."})
	}
}

// BackupStatusHandler shows the connection and the backups in the customer's Drive.
func BackupStatusHandler(c *gin.Context) {
	conn, files, err := service.NewDriveService().Status(c.Request.Context(), currentUser(c).ID)
	if errors.Is(err, service.ErrDriveOff) {
		c.JSON(http.StatusOK, gin.H{"enabled": service.GoogleEnabled(), "connection": nil, "files": []any{}})
		return
	}
	if err != nil && conn == nil {
		respondError(c, err)
		return
	}
	if err != nil {
		zap.S().Errorf("drive: %v", err)
	}
	if files == nil {
		files = []service.DriveFile{}
	}
	c.JSON(http.StatusOK, gin.H{"enabled": service.GoogleEnabled(), "connection": conn, "files": files, "unreachable": err != nil})
}

// BackupNowHandler saves a backup straight away.
func BackupNowHandler(c *gin.Context) {
	if err := service.NewDriveService().Backup(c.Request.Context(), currentUser(c).ID); err != nil {
		driveProblem(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success"})
}

// BackupRestoreHandler brings back deleted items from a backup.
func BackupRestoreHandler(c *gin.Context) {
	restored, err := service.NewDriveService().Restore(c.Request.Context(), currentUser(c).ID, c.Param("id"))
	if err != nil {
		driveProblem(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"restored": restored})
}

// DriveDisconnectHandler stops backups. Files in Drive stay there.
func DriveDisconnectHandler(c *gin.Context) {
	if err := service.NewDriveService().Disconnect(c.Request.Context(), currentUser(c).ID); err != nil {
		driveProblem(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"status": "success"})
}
