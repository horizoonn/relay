//go:build integration

package integration

import (
	"testing"

	"github.com/horizoonn/relay/processing/internal/domain"
)

func restoreRunForTest(t *testing.T, snapshot domain.RunSnapshot) domain.Run {
	t.Helper()
	run, err := domain.RestoreRun(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return run
}
