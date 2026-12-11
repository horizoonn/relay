package main

import (
	"os"

	"github.com/horizoonn/relay/platform/pkg/httpprobe"
)

func runHealth() int {
	address := os.Getenv("IDENTITY_HTTP_ADDR")
	if address == "" {
		address = ":8080"
	}
	if httpprobe.ProbeReady(address) {
		return 0
	}
	return 1
}
