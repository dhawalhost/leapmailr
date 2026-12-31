package main

import (
	"fmt"

	"github.com/dhawalhost/leapmailr/config"
	"github.com/dhawalhost/leapmailr/handlers"
	"github.com/dhawalhost/leapmailr/middleware"
	"github.com/gin-gonic/gin"
	"github.com/newrelic/go-agent/v3/newrelic"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// newRouter lists the middleware and every address the API answers on.
func newRouter(conf *config.AppConfig, nrApp *newrelic.Application) (*gin.Engine, error) {
	r := gin.New()
	// Only believe X-Forwarded-For from known proxies, or rate limits are easy to dodge.
	if err := r.SetTrustedProxies(conf.TrustedProxies); err != nil {
		return nil, fmt.Errorf("invalid TRUSTED_PROXIES: %w", err)
	}

	// New Relic middleware - first in chain for full transaction tracking
	r.Use(middleware.NewRelicMiddleware(nrApp))

	// Metrics middleware - early in chain to measure all requests
	r.Use(middleware.PrometheusMetrics())

	// Structured logging middleware - adds correlation IDs
	r.Use(middleware.StructuredLogger())

	// Security middlewares
	r.Use(middleware.RedirectToHTTPS(conf.EnvMode)) // Redirect HTTP to HTTPS
	r.Use(middleware.SecurityHeaders())             // Add security headers (HSTS, CSP, etc.)
	r.Use(middleware.CorsMiddleware(conf.AllowedOrigins))
	r.Use(gin.Recovery())
	r.Use(middleware.RateLimit(conf.RateLimit))
	r.Use(middleware.RequestSizeLimit(15 * 1024 * 1024)) // fits a 10 MB attachment in base64
	r.Use(middleware.ContentTypeValidator())
	r.Use(middleware.ValidateEmailAttachments())

	// CSRF protection middleware - after auth, validates X-CSRF-Token header
	r.Use(middleware.CSRFProtection())

	// Public health and metrics routes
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
			auth.POST("/login-mfa", handlers.LoginWithMFAHandler)                // MFA login
			auth.POST("/login-backup-code", handlers.LoginWithBackupCodeHandler) // Backup code login
			auth.POST("/refresh", handlers.RefreshTokenHandler)
			auth.POST("/forgot-password", handlers.ForgotPasswordHandler)
			auth.POST("/reset-password", handlers.ResetPasswordHandler)
			auth.POST("/verify-email", handlers.VerifyEmailHandler)
			auth.GET("/options", handlers.AuthOptionsHandler)
			auth.GET("/google", handlers.GoogleSignInHandler)
			auth.GET("/google/callback", handlers.GoogleCallbackHandler)
			auth.POST("/google/mfa", handlers.GoogleMFAHandler)
		}

		api.GET("/openapi.json", handlers.OpenAPIHandler)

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

		// Emails that people send back, handed over by the mail server
		api.POST("/inbound", handlers.InboundHandler)

		// Protected routes (require authentication)
		protected := api.Group("/", handlers.AuthMiddleware())
		{
			// User management
			protected.GET("/profile", handlers.ProfileHandler)
			protected.POST("/auth/logout", handlers.LogoutHandler)
			protected.POST("/auth/change-password", handlers.RequireSession(), handlers.ChangePasswordHandler)
			protected.POST("/auth/resend-verification", handlers.RequireSession(), handlers.ResendVerificationHandler)
			protected.DELETE("/account", handlers.RequireSession(), handlers.DeleteAccountHandler)

			// Google account
			google := protected.Group("/google", handlers.RequireSession())
			{
				google.GET("", handlers.GoogleStatusHandler)
				google.POST("/link", handlers.GoogleLinkHandler)
				google.POST("/gmail", handlers.GmailConnectHandler)
				google.POST("/confirm", handlers.GoogleConfirmHandler)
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
				forms.POST("/:id/destinations", handlers.AddDestinationHandler)
				forms.DELETE("/:id/destinations/:destination", handlers.RemoveDestinationHandler)
				forms.POST("/:id/destinations/:destination/test", handlers.TestDestinationHandler)
			}

			// Template management
			templates := protected.Group("/templates")
			{
				templates.GET("/defaults", handlers.GetDefaultTemplatesHandler)     // Get default templates
				templates.GET("/categories", handlers.GetTemplateCategoriesHandler) // Get categories
				templates.POST("", handlers.CreateTemplateHandler)
				templates.POST("/preview", handlers.PreviewTemplateHandler)
				templates.POST("/send-test", handlers.SendTestTemplateHandler)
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
				submissions.GET("/:id/files/:file", handlers.DownloadFileHandler)
				submissions.GET("/:id/replies", handlers.ListRepliesHandler)
				submissions.POST("/:id/replies", handlers.ReplyHandler)
				submissions.POST("/:id/forward", handlers.ResendForwardsHandler)
			}

			// For the people who run this server
			accounts := protected.Group("/accounts", handlers.RequireSession(), handlers.RequireAdmin())
			{
				accounts.GET("", handlers.ListAccountsHandler)
				accounts.POST("/:id/pause", handlers.PauseAccountHandler)
				accounts.POST("/:id/resume", handlers.ResumeAccountHandler)
				accounts.PUT("/:id/limit", handlers.SetAccountLimitHandler)
			}

			// Domains the account can send from
			domains := protected.Group("/sender-domains")
			{
				domains.GET("", handlers.ListSenderDomainsHandler)
				domains.POST("", handlers.AddSenderDomainHandler)
				domains.POST("/:id/check", handlers.CheckSenderDomainHandler)
				domains.DELETE("/:id", handlers.RemoveSenderDomainHandler)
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

			// Multi-Factor Authentication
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

	return r, nil
}
