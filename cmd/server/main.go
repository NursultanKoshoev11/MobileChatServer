package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/NursultanKoshoev11/MobileChatServer/internal/config"
	"github.com/NursultanKoshoev11/MobileChatServer/internal/httpapi"
	"github.com/NursultanKoshoev11/MobileChatServer/internal/jsonlog"
	"github.com/NursultanKoshoev11/MobileChatServer/internal/moderation"
	"github.com/NursultanKoshoev11/MobileChatServer/internal/push"
	"github.com/NursultanKoshoev11/MobileChatServer/internal/service"
	"github.com/NursultanKoshoev11/MobileChatServer/internal/storage"
)

const (
	webSocketDrainTimeout         = 5 * time.Second
	httpShutdownTimeout           = 20 * time.Second
	backgroundJobsShutdownTimeout = 15 * time.Second
)

func main() {
	logger := log.New(jsonlog.New(os.Stdout), "", 0)

	cfg, err := config.Load()
	if err != nil {
		logger.Fatalf("config error: %v", err)
	}
	smsSender, err := newSMSSender(cfg, logger)
	if err != nil {
		logger.Fatalf("sms configuration error: %v", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	db, err := storage.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Fatalf("database error: %v", err)
	}
	defer db.Close()

	if cfg.RunMigrationsOnStart {
		if err := db.RunMigrations(ctx, "migrations"); err != nil {
			logger.Fatalf("migration error: %v", err)
		}
	} else {
		logger.Println("startup migrations disabled; run the migration job before starting/updating production")
	}

	repo := storage.NewRepository(db.Pool)
	if err := repo.EnsureContentModerationSchema(ctx); err != nil {
		logger.Fatalf("content moderation schema error: %v", err)
	}
	if err := repo.SyncAdminPhoneAllowlist(ctx, cfg.SuperAdminPhones, cfg.PlatformAdminPhones); err != nil {
		logger.Fatalf("admin allowlist sync error: %v", err)
	}
	if len(cfg.SuperAdminPhones) > 0 || len(cfg.PlatformAdminPhones) > 0 {
		logger.Printf("admin allowlist synced: super_admin=%d platform_admin=%d", len(cfg.SuperAdminPhones), len(cfg.PlatformAdminPhones))
	}

	notifier := &push.FCMNotifier{
		ProjectID:   cfg.FCMProjectID,
		ClientEmail: cfg.FCMClientEmail,
		PrivateKey:  cfg.FCMPrivateKey,
		HTTPClient:  &http.Client{Timeout: 10 * time.Second},
	}
	if !notifier.Enabled() {
		logger.Println("push notifications disabled: FCM env vars are not configured")
	}
	svc := service.New(repo, service.Config{
		JWTSecret:      cfg.JWTSecret,
		AccessTokenTTL: cfg.AccessTokenTTL,
		BCryptCost:     cfg.BCryptCost,
	}, notifier)
	baseModerator := moderation.NewCompositeModerator(moderation.Config{
		Enabled:    cfg.ContentModerationEnabled,
		Provider:   cfg.ContentModerationProvider,
		FailClosed: cfg.ModerationFailClosed,
		Timeout:    5 * time.Second,
		HuggingFace: moderation.HuggingFaceConfig{
			Token:     cfg.HuggingFaceModerationToken,
			Model:     cfg.HuggingFaceModerationModel,
			Endpoint:  cfg.HuggingFaceModerationEndpoint,
			Threshold: cfg.HuggingFaceModerationThreshold,
		},
		OpenAI: moderation.OpenAIConfig{
			APIKey:   cfg.OpenAIModerationAPIKey,
			Model:    cfg.OpenAIModerationModel,
			Endpoint: cfg.OpenAIModerationEndpoint,
		},
	})
	svc.SetContentModerator(moderation.NewMediaAwareModerator(baseModerator))
	logModerationConfig(logger, cfg)

	phoneAuth := service.NewPhoneAuth(repo, service.PhoneAuthConfig{
		JWTSecret:                 cfg.JWTSecret,
		AccessTokenTTL:            cfg.AccessTokenTTL,
		Environment:               cfg.Environment,
		TestAuthEnabled:           cfg.TestAuthEnabled,
		TestAuthPhone:             cfg.TestAuthPhone,
		TestAuthCode:              cfg.TestAuthCode,
		TestAuthDisplayName:       cfg.TestAuthDisplayName,
		AppReviewPhone:            cfg.AppReviewPhone,
		AppReviewCode:             cfg.AppReviewCode,
		SMSAllowedCountryPrefixes: cfg.SMSAllowedCountryPrefixes,
		SMSGlobalHourlyMax:        cfg.SMSGlobalHourlyMax,
	}, smsSender)

	svc.SetUploadQuota(cfg.UploadDailyQuotaBytes)

	handler := httpapi.New(svc, phoneAuth, logger, cfg.AllowedOrigins, cfg.TrustedProxyCIDRs)
	// Tight server-wide deadlines protect against slow clients; the file upload
	// and download handlers extend their own deadlines (see httpapi), and
	// WebSocket connections clear them after the upgrade.
	server := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	// Hijacked WebSocket connections are not tracked by http.Server.Shutdown;
	// close them with a close frame once the listeners have stopped.
	webSocketsClosed := make(chan struct{})
	server.RegisterOnShutdown(func() {
		defer close(webSocketsClosed)
		if drainable, ok := handler.(interface{ DrainWebSockets(time.Duration) }); ok {
			drainable.DrainWebSockets(webSocketDrainTimeout)
		}
	})

	maintenanceCtx, stopMaintenance := context.WithCancel(context.Background())
	defer stopMaintenance()
	go phoneAuth.RunPhoneCodeRetention(maintenanceCtx, logger)
	go svc.RunRefreshTokenRetention(maintenanceCtx, logger)
	go svc.RunModerationReviewDeadline(maintenanceCtx, logger)
	if reaper, ok := handler.(interface {
		RunUploadRetention(context.Context, *log.Logger)
	}); ok {
		go reaper.RunUploadRetention(maintenanceCtx, logger)
	}

	go func() {
		logger.Printf("listening on %s", server.Addr)
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Fatalf("server failed: %v", err)
		}
	}()

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGINT, syscall.SIGTERM)
	<-stop

	// Shutdown order (bounded to fit docker's stop_grace_period of 45s):
	// stop accepting and close WebSockets with a close frame, let in-flight
	// HTTP requests finish, then wait for background jobs such as push fan-out.
	logger.Println("shutdown started")
	stopMaintenance()
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), httpShutdownTimeout)
	defer shutdownCancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Printf("graceful shutdown failed: %v", err)
		if closeErr := server.Close(); closeErr != nil {
			logger.Printf("forced close failed: %v", closeErr)
		}
	}
	select {
	case <-webSocketsClosed:
	case <-time.After(webSocketDrainTimeout):
		logger.Println("websocket drain did not finish in time")
	}
	if !svc.WaitBackground(backgroundJobsShutdownTimeout) {
		logger.Println("background jobs still running at shutdown deadline; exiting anyway")
	}
	logger.Println("shutdown completed")
}

func logModerationConfig(logger *log.Logger, cfg config.Config) {
	if !cfg.ContentModerationEnabled {
		logger.Println("content moderation disabled")
		return
	}
	switch cfg.ContentModerationProvider {
	case moderation.ProviderOpenAI:
		if cfg.OpenAIModerationAPIKey != "" {
			logger.Printf("content moderation enabled with OpenAI model %s", cfg.OpenAIModerationModel)
			return
		}
		logger.Println("content moderation provider is openai, but OPENAI_API_KEY is not configured; local rules remain active")
	case moderation.ProviderLocal:
		logger.Println("content moderation enabled with free local Kyrgyz/Russian/English rules")
	default:
		if cfg.HuggingFaceModerationToken != "" {
			logger.Printf("content moderation enabled with Hugging Face model %s", cfg.HuggingFaceModerationModel)
			return
		}
		logger.Println("content moderation provider is huggingface, but HF_TOKEN is not configured; free local Kyrgyz/Russian/English rules remain active")
	}
}
