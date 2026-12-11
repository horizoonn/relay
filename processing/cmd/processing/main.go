package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/horizoonn/relay/platform/pkg/httpprobe"
	"github.com/horizoonn/relay/platform/pkg/logger"

	"github.com/horizoonn/relay/processing/internal/app"
	"github.com/horizoonn/relay/processing/internal/client/parserprocess"
	"github.com/horizoonn/relay/processing/internal/config"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, input io.Reader, output, diagnostic io.Writer) int {
	if len(args) == 1 && args[0] == "health" {
		return runHealth()
	}
	if len(args) == 1 && args[0] == parserprocess.Mode {
		if err := parserprocess.Serve(context.Background(), os.Getenv(parserprocess.FinalURLEnv), input, output); err != nil {
			_, _ = io.WriteString(diagnostic, "parser failed\n")
			return 1
		}
		return 0
	}
	if len(args) == 0 {
		return runService(diagnostic)
	}
	_, _ = io.WriteString(diagnostic, "expected service mode, parser or health\n")
	return 2
}

func runHealth() int {
	address := os.Getenv("PROCESSING_HTTP_ADDR")
	if address == "" {
		address = ":8081"
	}
	if httpprobe.ProbeReady(address) {
		return 0
	}
	return 1
}

func runService(diagnostic io.Writer) int {
	cfg, err := config.Load()
	if err != nil {
		_, _ = io.WriteString(diagnostic, "invalid Processing service configuration\n")
		return 2
	}
	output, err := logger.New(cfg.Log)
	if err != nil {
		_, _ = io.WriteString(diagnostic, "failed to initialize logger\n")
		return 1
	}
	defer func() { _ = logger.Sync(output) }()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	application, err := app.New(ctx, cfg, output)
	if err != nil {
		output.Error("initialize Processing", logger.ErrorFields(err)...)
		return 1
	}
	if err := application.Run(ctx); err != nil {
		output.Error("run Processing", logger.ErrorFields(err)...)
		return 1
	}
	return 0
}
