package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"syscall"
	"time"

	"github.com/dhawalhost/leapmailr/config"
	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/handlers"
	"github.com/dhawalhost/leapmailr/logging"
	"github.com/dhawalhost/leapmailr/middleware"
	"github.com/dhawalhost/leapmailr/monitoring"
	"github.com/dhawalhost/leapmailr/service"
	"github.com/dhawalhost/leapmailr/utils"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/go-playground/validator/v10"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.uber.org/zap"
)

func main() {
	// Load configuration
	conf := config.LoadConfig()
	if err := conf.Validate(); err != nil {
		log.Fatalf("Configuration error: %v", err)
	}
	if conf.EnvMode == "release" {
		gin.SetMode(gin.ReleaseMode)
	}

	// Initialize custom validator with enhanced rules (GAP-SEC-013)
	customValidator := utils.NewCustomValidator()
	binding.Validator = &validatorAdapter{validator: customValidator.Validator}

	// Initialize monitoring metrics (GAP-AV-003)
	monitoring.InitMetrics("1.0.0", conf.EnvMode)

	// Update uptime metric every minute
	go func() {
		startTime := time.Now()
		ticker := time.NewTicker(1 * time.Minute)
		defer ticker.Stop()
		for range ticker.C {
			monitoring.AppUptimeSeconds.Set(time.Since(startTime).Seconds())
		}
	}()

	// Initialize logger (GAP-SEC-009: Centralized structured logging)
	logger := logging.InitLogger()
	defer func() {
		if err := logger.Sync(); err != nil {
			fmt.Println(err)
		}
	}()

	// Log startup information
	logger.Info("Starting LeapMailR API Server",
		zap.String("version", "1.0.0"),
		zap.String("environment", conf.EnvMode),
		zap.String("port", conf.Port),
	)

	if conf.EnvMode == "release" {
		logger.Info("release mode")
	}

	// Initialize New Relic APM (optional - runs without it if not configured)
	nrApp := logging.InitNewRelic(logger)
	if nrApp != nil {
		logger.Info("New Relic APM integration enabled")
	}

	// Initialize database
	if err := database.InitDatabase(); err != nil {
		log.Fatalf("Failed to initialize database: %v", err)
	}
	fmt.Println("Database initialized successfully")

	// Seed default templates
	if err := database.SeedDefaultTemplates(); err != nil {
		log.Printf("Warning: Failed to seed default templates: %v", err)
	} else {
		fmt.Println("Default templates seeded successfully")
	}

	// Initialize health checks (GAP-AV-003)
	handlers.InitializeHealthChecks()
	fmt.Println("Health checks initialized")

	// Initialize MFA service (GAP-SEC-001)
	encryption, err := utils.NewEncryptionService()
	if err != nil {
		log.Fatalf("Failed to initialize encryption service: %v", err)
	}
	handlers.InitMFAService(encryption)
	fmt.Println("MFA service initialized")

	defer func() {
		fmt.Println("Closing DB!!!")
		if err := database.CloseDB(); err != nil {
			log.Printf("Error closing database: %v", err)
		}
	}()

	// Setup Gin router
	r := gin.New()
	// Only believe X-Forwarded-For from known proxies, or rate limits are easy to dodge.
	if err := r.SetTrustedProxies(conf.TrustedProxies); err != nil {
		log.Fatalf("Invalid TRUSTED_PROXIES: %v", err)
	}

	// New Relic middleware (GAP-AV-003) - first in chain for full transaction tracking
	r.Use(middleware.NewRelicMiddleware(nrApp))

	// Metrics middleware (GAP-AV-003) - early in chain to measure all requests
	r.Use(middleware.PrometheusMetrics())

	// Structured logging middleware (GAP-SEC-009) - adds correlation IDs
	r.Use(middleware.StructuredLogger())

	// Security middlewares (GAP-SEC-011, GAP-SEC-012)
	r.Use(middleware.RedirectToHTTPS(conf.EnvMode)) // Redirect HTTP to HTTPS
	r.Use(middleware.SecurityHeaders())             // Add security headers (HSTS, CSP, etc.)
	r.Use(middleware.CorsMiddleware(conf.AllowedOrigins))
	r.Use(gin.Recovery())
	r.Use(middleware.RateLimit(conf.RateLimit))
	r.Use(middleware.RequestSizeLimit(15 * 1024 * 1024)) // fits a 10 MB attachment in base64
	r.Use(middleware.ContentTypeValidator())
	r.Use(middleware.ValidateEmailAttachments())

	// CSRF protection middleware (GAP-SEC-014) - after auth, validates X-CSRF-Token header
	r.Use(middleware.CSRFProtection())

	// Public health and metrics routes (GAP-AV-003)
	r.GET("/health", handlers.HandleHealthCheck)                                                                      // Detailed health check
	r.GET("/health/ready", handlers.HandleReadinessCheck)                                                             // Kubernetes readiness probe
	r.GET("/health/live", handlers.HandleLivenessCheck)                                                               // Kubernetes liveness probe
	r.GET("/metrics", middleware.MetricsAuth(conf.MetricsToken, conf.IsDevelopment()), gin.WrapH(promhttp.Handler())) // Prometheus metrics endpoint

	// Email tracking routes (public - no auth required for pixel and click tracking)
	r.GET("/api/v1/track/open/:pixel_id", handlers.TrackOpenHandler)
	r.GET("/api/v1/track/click/:pixel_id/:link_id", handlers.TrackClickHandler)

	// API v1 routes
	api := r.Group("/api/v1")
	{
		// Authentication routes (public)
		auth := api.Group("/auth")
		{
			auth.POST("/register", handlers.RegisterHandler)
			auth.POST("/login", handlers.LoginHandler)
			auth.POST("/login-mfa", handlers.LoginWithMFAHandler)                // MFA login (GAP-SEC-001)
			auth.POST("/login-backup-code", handlers.LoginWithBackupCodeHandler) // Backup code login (GAP-SEC-001)
			auth.POST("/refresh", handlers.RefreshTokenHandler)
			auth.POST("/forgot-password", handlers.ForgotPasswordHandler)
			auth.POST("/reset-password", handlers.ResetPasswordHandler)
			auth.POST("/verify-email", handlers.VerifyEmailHandler)
			auth.GET("/options", handlers.AuthOptionsHandler)
			auth.GET("/google", handlers.GoogleSignInHandler)
			auth.GET("/google/callback", handlers.GoogleCallbackHandler)
			auth.POST("/google/mfa", handlers.GoogleMFAHandler)
		}

		// EmailJS-compatible routes (with authentication)
		api.POST("/email/send", handlers.AuthMiddleware(), handlers.SendEmailHandler)
		api.POST("/email/send-form", handlers.SendFormHandler) // EmailJS compatibility - uses API key
		api.POST("/email/send-bulk", handlers.AuthMiddleware(), handlers.SendBulkEmailHandler)

		// Public form submissions and unsubscribe links
		api.POST("/f/:key", handlers.SubmitFormHandler)
		api.GET("/unsubscribe/:token", handlers.UnsubscribeHandler)
		api.POST("/unsubscribe/:token", handlers.UnsubscribeHandler)

		// Delivery events; the secret token identifies the email service
		api.POST("/webhooks/:provider/:token", handlers.WebhookHandler)

		// Protected routes (require authentication)
		protected := api.Group("/", handlers.AuthMiddleware())
		{
			// User management
			protected.GET("/profile", handlers.ProfileHandler)
			protected.POST("/auth/logout", handlers.LogoutHandler)
			protected.POST("/auth/change-password", handlers.RequireSession(), handlers.ChangePasswordHandler)
			protected.POST("/auth/resend-verification", handlers.RequireSession(), handlers.ResendVerificationHandler)

			// Google account
			google := protected.Group("/google", handlers.RequireSession())
			{
				google.GET("", handlers.GoogleStatusHandler)
				google.POST("/link", handlers.GoogleLinkHandler)
				google.DELETE("/link", handlers.GoogleUnlinkHandler)
			}

			// Backups in the customer's own Google Drive
			backups := protected.Group("/backups", handlers.RequireSession())
			{
				backups.GET("", handlers.BackupStatusHandler)
				backups.POST("", handlers.BackupNowHandler)
				backups.POST("/connect", handlers.DriveConnectHandler)
				backups.DELETE("/connect", handlers.DriveDisconnectHandler)
				backups.POST("/:id/restore", handlers.BackupRestoreHandler)
			}

			// Project management
			projects := protected.Group("/projects")
			{
				projects.GET("/default", handlers.GetDefaultProject) // Must come before /:id
				projects.POST("", handlers.CreateProject)
				projects.GET("", handlers.GetProjects)
				projects.GET("/:id", handlers.GetProject)
				projects.PUT("/:id", handlers.UpdateProject)
				projects.DELETE("/:id", handlers.DeleteProject)
				projects.POST("/:id/default", handlers.SetDefaultProject)
			}

			// Email management
			protected.GET("/emails", handlers.GetEmailHistoryHandler)
			protected.GET("/emails/:id", handlers.GetEmailStatusHandler)
			protected.POST("/emails/:id/cancel", handlers.CancelEmailHandler)

			// Public form endpoints
			forms := protected.Group("/forms")
			{
				forms.GET("", handlers.ListFormsHandler)
				forms.POST("", handlers.CreateFormHandler)
				forms.GET("/:id", handlers.GetFormHandler)
				forms.PUT("/:id", handlers.UpdateFormHandler)
				forms.DELETE("/:id", handlers.DeleteFormHandler)
			}

			// Template management
			templates := protected.Group("/templates")
			{
				templates.GET("/defaults", handlers.GetDefaultTemplatesHandler)     // Get default templates
				templates.GET("/categories", handlers.GetTemplateCategoriesHandler) // Get categories
				templates.POST("", handlers.CreateTemplateHandler)
				templates.GET("", handlers.ListTemplatesHandler)
				templates.GET("/:id", handlers.GetTemplateHandler)
				templates.PUT("/:id", handlers.UpdateTemplateHandler)
				templates.DELETE("/:id", handlers.DeleteTemplateHandler)
				templates.POST("/:id/test", handlers.TestTemplateHandler)
				templates.POST("/:id/clone", handlers.CloneTemplateHandler)
				templates.GET("/:id/versions", handlers.GetTemplateVersionsHandler)
				templates.POST("/:id/versions/:version/restore", handlers.RestoreTemplateVersionHandler)
			}

			// Email service management
			services := protected.Group("/email-services")
			{
				services.GET("/providers", handlers.GetSMTPProvidersHandler)                     // Get all SMTP providers
				services.GET("/providers/:id", handlers.GetSMTPProviderHandler)                  // Get specific provider
				services.GET("/providers-categories", handlers.GetSMTPProviderCategoriesHandler) // Get categories
				services.POST("", handlers.CreateEmailServiceHandler)
				services.GET("", handlers.ListEmailServicesHandler)
				services.GET("/:id", handlers.GetEmailServiceHandler)
				services.PUT("/:id", handlers.UpdateEmailServiceHandler)
				services.DELETE("/:id", handlers.DeleteEmailServiceHandler)
				services.POST("/:id/test", handlers.TestEmailServiceHandler)
				services.POST("/:id/default", handlers.SetDefaultServiceHandler)
			}

			// CAPTCHA configuration management
			captcha := protected.Group("/captcha")
			{
				captcha.POST("", handlers.CreateCaptchaConfigHandler)
				captcha.GET("", handlers.ListCaptchaConfigsHandler)
				captcha.GET("/:id", handlers.GetCaptchaConfigHandler)
				captcha.PUT("/:id", handlers.UpdateCaptchaConfigHandler)
				captcha.DELETE("/:id", handlers.DeleteCaptchaConfigHandler)
			}

			// Suppression list management
			suppressions := protected.Group("/suppressions")
			{
				suppressions.POST("", handlers.AddSuppressionHandler)
				suppressions.POST("/bulk", handlers.AddBulkSuppressionsHandler)
				suppressions.GET("", handlers.ListSuppressionsHandler)
				suppressions.GET("/check", handlers.CheckSuppressionHandler)
				suppressions.DELETE("/:id", handlers.DeleteSuppressionHandler)
			}

			// Auto-reply configuration management
			autoreplies := protected.Group("/autoreplies")
			{
				autoreplies.POST("", handlers.CreateAutoReplyHandler)
				autoreplies.GET("", handlers.ListAutoRepliesHandler)
				autoreplies.GET("/:id", handlers.GetAutoReplyHandler)
				autoreplies.PUT("/:id", handlers.UpdateAutoReplyHandler)
				autoreplies.DELETE("/:id", handlers.DeleteAutoReplyHandler)
				autoreplies.POST("/:id/test", handlers.TestAutoReplyHandler)
				autoreplies.GET("/logs", handlers.GetAutoReplyLogsHandler)
			}

			// Messages people sent through forms
			submissions := protected.Group("/submissions")
			{
				submissions.GET("", handlers.ListSubmissionsHandler)
				submissions.GET("/export", handlers.ExportSubmissionsHandler)
				submissions.PATCH("", handlers.ChangeSubmissionsHandler)
				submissions.POST("/:id/send", handlers.ResendSubmissionHandler)
			}

			// Providers and forms that stopped delivering
			alerts := protected.Group("/alerts")
			{
				alerts.GET("", handlers.ListAlertsHandler)
				alerts.PUT("/settings", handlers.AlertSettingsHandler)
				alerts.POST("/:id/dismiss", handlers.DismissAlertHandler)
			}

			// Email tracking and analytics
			tracking := protected.Group("/analytics")
			{
				tracking.GET("/overview", handlers.GetOverviewHandler)
				tracking.GET("/email/:email_id", handlers.GetEmailAnalyticsHandler)
				tracking.GET("/email/:email_id/events", handlers.GetEmailTrackingEventsHandler)
				tracking.GET("/campaign/:campaign_id", handlers.GetCampaignAnalyticsHandler)
			}

			// API Key Pair management (for SDK usage)
			apikeys := protected.Group("/api-keys", handlers.RequireSession())
			{
				apikeys.POST("", handlers.GenerateAPIKeyPairHandler)
				apikeys.GET("", handlers.ListAPIKeyPairsHandler)
				apikeys.GET("/:id", handlers.GetAPIKeyPairHandler)
				apikeys.PUT("/:id", handlers.UpdateAPIKeyPairHandler)
				apikeys.POST("/:id/revoke", handlers.RevokeAPIKeyPairHandler)
				apikeys.DELETE("/:id", handlers.DeleteAPIKeyPairHandler)
				apikeys.POST("/:id/rotate", handlers.RotateAPIKeyPairHandler)
				apikeys.GET("/:id/usage", handlers.GetAPIKeyUsageHandler)
			}

			// Contact management
			contacts := protected.Group("/contacts")
			{
				contacts.POST("", handlers.CreateContactHandler)
				contacts.GET("", handlers.ListContactsHandler)
				contacts.GET("/stats", handlers.GetContactStatsHandler)
				contacts.GET("/export", handlers.ExportContactsHandler)
				contacts.GET("/:id", handlers.GetContactHandler)
				contacts.PUT("/:id", handlers.UpdateContactHandler)
				contacts.DELETE("/:id", handlers.DeleteContactHandler)
				contacts.POST("/import", handlers.ImportContactsHandler)
			}

			// Multi-Factor Authentication (GAP-SEC-001)
			mfa := protected.Group("/mfa", handlers.RequireSession())
			{
				mfa.POST("/setup", handlers.SetupMFAHandler)                                // Start MFA setup
				mfa.POST("/verify-setup", handlers.VerifyMFASetupHandler)                   // Complete MFA setup
				mfa.POST("/disable", handlers.DisableMFAHandler)                            // Disable MFA
				mfa.POST("/regenerate-backup-codes", handlers.RegenerateBackupCodesHandler) // Regenerate backup codes
				mfa.GET("/status", handlers.GetMFAStatusHandler)                            // Get MFA status
			}

		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if service.GoogleEnabled() {
		go service.NewDriveService().RunScheduled(ctx)
	}
	queueDone := make(chan struct{})
	go func() {
		defer close(queueDone)
		service.NewQueue().Run(ctx)
	}()

	server := &http.Server{Addr: ":" + conf.Port, Handler: r, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 60 * time.Second, WriteTimeout: 120 * time.Second, IdleTimeout: 120 * time.Second}
	go func() {
		log.Printf("Server starting on port %s", conf.Port)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("Failed to start server: %v", err)
		}
	}()

	<-ctx.Done()
	log.Println("Shutting down: finishing requests and deliveries in progress")
	shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil {
		log.Printf("Shutdown: %v", err)
	}
	<-queueDone
}

// validatorAdapter adapts our custom validator to Gin's validator interface
type validatorAdapter struct {
	validator *validator.Validate
}

func (v *validatorAdapter) ValidateStruct(obj interface{}) error {
	t := reflect.TypeOf(obj)
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return nil // maps and lists have no validation tags
	}
	return v.validator.Struct(obj)
}

func (v *validatorAdapter) Engine() interface{} {
	return v.validator
}
