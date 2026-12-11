//go:build component

package component

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/horizoonn/relay/processing/internal/client/htmlparser"
	"github.com/horizoonn/relay/processing/internal/client/parserprocess"
	"github.com/horizoonn/relay/processing/internal/domain"
)

func TestParserBinary(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "processing")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "./cmd/processing")
	build.Dir = "../.."
	build.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build parser: %v\n%s", err, output)
	}
	fixture, err := os.ReadFile("../../internal/client/htmlparser/testdata/article-ru.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{
		"invalid",
		"valid",
		"extra-argument",
		"valid-after-error",
		"dense-html",
		"runtime",
	} {
		t.Run(scenario, func(t *testing.T) {
			args := []string{parserprocess.Mode}
			if scenario == "extra-argument" {
				args = append(args, "unexpected")
			}
			if scenario == "runtime" {
				args = nil
			}
			var input, stdout, stderr bytes.Buffer
			finalURL := "https://example.org/article"
			if scenario == "invalid" {
				finalURL = "file:///private/secret"
				input.WriteString("private HTML")
			} else {
				source := fixture
				if scenario == "dense-html" {
					source = []byte(`<title>Useful metadata</title>` + strings.Repeat(`<p>x`, ((4<<20)-100)/4))
				}
				input.Write(source)
			}
			command := exec.CommandContext(t.Context(), binary, args...)
			command.Env = []string{"GOMAXPROCS=1", parserprocess.FinalURLEnv + "=" + finalURL}
			command.Stdin, command.Stdout, command.Stderr = &input, &stdout, &stderr
			runErr := command.Run()
			if scenario == "invalid" || scenario == "extra-argument" || scenario == "runtime" {
				if runErr == nil || stdout.Len() != 0 {
					t.Fatalf("bad request accepted: %v", runErr)
				}
				if strings.Contains(stderr.String(), "private") {
					t.Fatal("input leaked in stderr")
				}
				return
			}
			if runErr != nil {
				t.Fatalf("parser exit: %v", runErr)
			}
			if stderr.Len() != 0 {
				t.Fatal("unexpected child diagnostics")
			}
			result, err := parserprocess.DecodeOutput(stdout.Bytes())
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "dense-html" {
				if result.ExtractorVersion != htmlparser.Version ||
					result.Outcome != domain.OutcomeFailed ||
					result.ErrorCode != domain.ErrorParserError ||
					result.Metadata.HasValues() ||
					result.Coverage != (domain.Coverage{}) {
					t.Fatalf("complex HTML was not rejected: %+v", result)
				}
				return
			}
			if result.ExtractorVersion != htmlparser.Version ||
				!result.Coverage.BodyAvailable ||
				!strings.Contains(result.PlainText, "func deliver()") {
				t.Fatalf("unexpected extraction: %+v", result)
			}
		})
	}
}
