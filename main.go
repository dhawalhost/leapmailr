package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/dhawalhost/leapmailr/config"
	"github.com/dhawalhost/leapmailr/database"
	"github.com/dhawalhost/leapmailr/handlers"
	"github.com/dhawalhost/leapmailr/logging"
	"github.com/dhawalhost/leapmailr/monitoring"
	"github.com/dhawalhost/leapmailr/service"
	"github.com/dhawalhost/leapmailr/utils"
	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"go.uber.org/zap"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

// run connects the parts of the server and works until it is told to stop.
func run() error {
	conf := config.LoadConfig()
	if err := conf.Validate(); err != nil {
		return fmt.Errorf("Configuration error: %w", err) //nolint:staticcheck // this is the first thing an operator reads
	}
	if conf.EnvMode == "release" {
		gin.SetMode(gin.ReleaseMode)
	}
	binding.Validator = &validatorAdapter{validator: utils.NewCustomValidator().Validator}

	logger := logging.InitLogger()
	defer func() { _ = logger.Sync() }() // fails on a terminal, which is harmless
	logger.Info("starting LeapMailr", zap.String("version", handlers.Version), zap.String("environment", conf.EnvMode))
	monitoring.InitMetrics(handlers.Version, conf.EnvMode)
	nrApp := logging.InitNewRelic(logger)

	if err := database.InitDatabase(); err != nil {
		return fmt.Errorf("database: %w", err)
	}
	defer func() {
		if err := database.CloseDB(); err != nil {
			logger.Error("could not close the database", zap.Error(err))
		}
	}()
	if err := database.SeedDefaultTemplates(); err != nil {
		logger.Error("could not save the starter templates", zap.Error(err))
	}
	encryption, err := utils.NewEncryptionService()
	if err != nil {
		return fmt.Errorf("encryption: %w", err)
	}
	handlers.InitializeHealthChecks()
	handlers.InitMFAService(encryption)
	router, err := newRouter(conf, nrApp)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go countUptime(ctx)
	go service.RunHousekeeping(ctx)
	if service.GoogleEnabled() {
		go service.NewDriveService().RunScheduled(ctx)
	}
	runQueues := service.NewQueues()
	queueDone := make(chan struct{})
	go func() {
		defer close(queueDone)
		runQueues(ctx)
	}()

	server := &http.Server{Addr: ":" + conf.Port, Handler: router, ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout: 60 * time.Second, WriteTimeout: 120 * time.Second, IdleTimeout: 120 * time.Second}
	serverErr := make(chan error, 1)
	go func() {
		logger.Info("listening", zap.String("port", conf.Port))
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serverErr <- fmt.Errorf("server: %w", err)
		}
	}()
	select {
	case <-ctx.Done():
	case err = <-serverErr:
		stop()
	}

	logger.Info("shutting down: finishing requests and deliveries in progress")
	shutdown, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := server.Shutdown(shutdown); err != nil {
		logger.Error("some requests were cut off", zap.Error(err))
	}
	<-queueDone
	return err
}

func countUptime(ctx context.Context) {
	started := time.Now()
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			monitoring.AppUptimeSeconds.Set(time.Since(started).Seconds())
		}
	}
}
