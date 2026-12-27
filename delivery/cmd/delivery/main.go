package main

import (
	"context"
	"log"
	"os"
	"os/signal"
	"syscall"

	"github.com/horizoonn/relay/platform/pkg/httpprobe"
	"github.com/horizoonn/relay/platform/pkg/logger"

	"github.com/horizoonn/relay/delivery/internal/app"
	"github.com/horizoonn/relay/delivery/internal/config"
)

func main() {
	os.Exit(run())
}

func run() (exitCode int) {
	if len(os.Args) == 2 && os.Args[1] == "health" {
		return httpprobe.RunEnvCheck("DELIVERY_HTTP_ADDR", ":8080")
	}
	cfg, err := config.Load()
	if err != nil {
		log.Printf("load Delivery config: %v", err)
		return 1
	}
	output, err := logger.New(cfg.Log)
	if err != nil {
		log.Printf("initialize Delivery logger: %v", err)
		return 1
	}
	defer func() {
		if syncErr := logger.Sync(output); syncErr != nil {
			log.Printf("sync Delivery logger: %v", syncErr)
			exitCode = 1
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	application, err := app.New(ctx, cfg, output)
	if err != nil {
		output.Error("initialize Delivery application failed", logger.ErrorFields(err)...)
		return 1
	}
	if err := application.Run(ctx); err != nil {
		output.Error("run Delivery failed", logger.ErrorFields(err)...)
		return 1
	}
	return 0
}
