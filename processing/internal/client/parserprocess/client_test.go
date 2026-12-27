package parserprocess

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/horizoonn/relay/processing/internal/client/htmlparser"
	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/resultproto"
)

func TestParserProcessHelper(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--parser-helper" {
		return
	}
	scenario := os.Args[len(os.Args)-1]
	directory := os.Args[len(os.Args)-3]
	if directory != "" {
		marker := filepath.Join(directory, strconv.Itoa(os.Getpid()))
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			os.Exit(1)
		}
	}
	switch scenario {
	case "hang":
		_, _ = io.Copy(io.Discard, os.Stdin)
		time.Sleep(time.Hour)
	case "no-input":
		time.Sleep(time.Hour)
	case "panic":
		panic("synthetic parser crash")
	case "stdout":
		_, _ = io.WriteString(os.Stdout, strings.Repeat("x", MaxOutputBytes+1))
		time.Sleep(time.Hour)
	case "stderr":
		_, _ = io.WriteString(os.Stderr, strings.Repeat("s", MaxStderrBytes+1))
		time.Sleep(time.Hour)
	case "malformed":
		_, _ = os.Stdout.Write([]byte{0xff, 0xff, 0xff})
	case "version", "extractor", "result", "nonzero":
		r := domain.Result{
			Outcome:          domain.OutcomeFailed,
			ErrorCode:        domain.ErrorNoUsefulContent,
			ExtractorVersion: htmlparser.Version,
		}
		wire := resultproto.ToProto(r)
		switch scenario {
		case "version":
			wire.SchemaVersion++
		case "extractor":
			wire.ExtractorVersion = "unknown-extractor"
		case "result":
			wire.Coverage.BodyAvailable = true
		}
		data, err := proto.Marshal(wire)
		if err != nil {
			os.Exit(1)
		}
		if _, err := os.Stdout.Write(data); err != nil {
			os.Exit(1)
		}
		if scenario == "nonzero" {
			os.Exit(1)
		}
	case "gated":
		for {
			if _, err := os.Stat(filepath.Join(directory, "release")); err == nil {
				break
			}
			time.Sleep(2 * time.Millisecond)
		}
		fallthrough
	case "environment", "success", "extra":
		if scenario == "environment" {
			expected := map[string]bool{"GOMAXPROCS": true, "GOMEMLIMIT": true, FinalURLEnv: true, "GORACE": true}
			for _, entry := range os.Environ() {
				key, _, _ := strings.Cut(entry, "=")
				if !expected[key] {
					os.Exit(1)
				}
			}
			if os.Getenv("GOMEMLIMIT") != parserMemLimit {
				os.Exit(1)
			}
		}
		if err := Serve(t.Context(), os.Getenv(FinalURLEnv), os.Stdin, os.Stdout); err != nil {
			os.Exit(1)
		}
		if scenario == "extra" {
			_, _ = os.Stdout.Write([]byte{0xb8, 0x3e, 0x01})
		}
	default:
		os.Exit(2)
	}
	os.Exit(0)
}

func helperClient(t *testing.T, scenario string) (*Client, *[]*exec.Cmd) {
	t.Helper()
	production, err := New()
	if err != nil {
		t.Fatal(err)
	}
	client, err := New()
	if err != nil {
		t.Fatal(err)
	}
	commands := new([]*exec.Cmd)
	client.command = func(ctx context.Context, finalURL string) *exec.Cmd {
		command := production.newCommand(ctx, finalURL)
		command.Args = []string{
			command.Path,
			"-test.run=^TestParserProcessHelper$",
			"--",
			"",
			"--parser-helper",
			scenario,
		}
		command.Env = append(command.Env, "GORACE=atexit_sleep_ms=0")
		*commands = append(*commands, command)
		return command
	}
	return client, commands
}

func assertReaped(t *testing.T, commands []*exec.Cmd) {
	t.Helper()
	for _, command := range commands {
		if command.ProcessState == nil {
			t.Fatal("child was not waited")
		}
		if err := command.Process.Kill(); !errors.Is(err, os.ErrProcessDone) {
			t.Fatalf("child still live after Parse: %v", err)
		}
	}
}

func TestProcessFailuresAndRecovery(t *testing.T) {
	cases := []struct {
		scenario string
		want     error
	}{
		{scenario: "panic", want: ErrParserFailed},
		{scenario: "malformed", want: ErrParserProtocol},
		{scenario: "extra", want: ErrParserProtocol},
		{scenario: "version", want: ErrParserProtocol},
		{scenario: "extractor", want: ErrParserProtocol},
		{scenario: "nonzero", want: ErrParserFailed},
		{scenario: "result", want: ErrParserProtocol},
		{scenario: "stdout", want: ErrOutputTooLarge},
		{scenario: "stderr", want: ErrStderrTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.scenario, func(t *testing.T) {
			client, commands := helperClient(t, tc.scenario)
			result, err := client.Parse(t.Context(), "https://example.org/", []byte("<title>Saved page</title>"))
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v; want %v", err, tc.want)
			}
			if result.Outcome != "" {
				t.Fatal("untrusted output became a result")
			}
			assertReaped(t, *commands)
			successful, _ := helperClient(t, "success")
			client.command = successful.command
			result, err = client.Parse(t.Context(), "https://example.org/", []byte("<title>Saved page</title>"))
			if err != nil || result.Metadata.Title != "Saved page" {
				t.Fatalf("recovery: %+v, %v", result, err)
			}
		})
	}
}

func TestTimeoutKillsAndReaps(t *testing.T) {
	for _, scenario := range []string{"hang", "no-input"} {
		t.Run(scenario, func(t *testing.T) {
			client, commands := helperClient(t, scenario)
			client.timeout = time.Second
			started := time.Now()
			input := append([]byte(`<title>Useful metadata</title>`), bytes.Repeat([]byte("x"), 1<<20)...)
			result, err := client.Parse(t.Context(), "https://example.org/", input)
			if !errors.Is(err, ErrParserTimeout) {
				t.Fatalf("error = %v", err)
			}
			if !reflect.DeepEqual(result, domain.Result{}) {
				t.Fatalf("timeout returned an unconfirmed result: %+v", result)
			}
			if elapsed := time.Since(started); elapsed > 2*time.Second {
				t.Fatalf("deadline did not bound process: %s", elapsed)
			}
			for _, command := range *commands {
				if command.Process != nil {
					assertReaped(t, []*exec.Cmd{command})
				}
			}
		})
	}
}

func waitForChildren(t *testing.T, directory string, count int) {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for {
		entries, err := os.ReadDir(directory)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) == count {
			return
		}
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("child startup was not observed")
		}
	}
}

func TestCancellationKillsChild(t *testing.T) {
	client, commands := helperClient(t, "hang")
	directory := t.TempDir()
	makeCommand := client.command
	client.command = func(ctx context.Context, finalURL string) *exec.Cmd {
		cmd := makeCommand(ctx, finalURL)
		cmd.Args[len(cmd.Args)-3] = directory
		return cmd
	}
	operation, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := client.Parse(operation, "https://example.org/", []byte("<title>Page</title>"))
		done <- err
	}()
	waitForChildren(t, directory, 1)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v", err)
	}
	assertReaped(t, *commands)
}

func TestInvalidInputNeverStartsChild(t *testing.T) {
	client, commands := helperClient(t, "success")
	inputs := []struct {
		url  string
		html []byte
	}{
		{url: "file:///etc/passwd", html: nil},
		{url: "https://user:secret@example.org/", html: nil},
		{url: "https://example.org/", html: []byte{0xff}},
		{url: "https://example.org/", html: bytes.Repeat([]byte("x"), MaxHTMLBytes+1)},
	}
	for _, input := range inputs {
		_, err := client.Parse(t.Context(), input.url, input.html)
		if !errors.Is(err, ErrInvalidInput) {
			t.Fatalf("error = %v", err)
		}
	}
	if len(*commands) != 0 {
		t.Fatal("invalid input started a process")
	}
}

func TestEnvironmentDoesNotInheritSecrets(t *testing.T) {
	t.Setenv("DATABASE_URL", "synthetic-secret")
	t.Setenv("CONTENT_SERVICE_TOKEN", "synthetic-token")
	t.Setenv("HTTP_PROXY", "http://invalid.example:1234")
	t.Setenv("GODEBUG", "invalid-setting")
	client, commands := helperClient(t, "environment")
	_, err := client.Parse(t.Context(), "https://example.org/", []byte("<title>Page</title>"))
	if err != nil {
		t.Fatal(err)
	}
	assertReaped(t, *commands)
}

func TestSlotWaitHasDeadlineAndNoChild(t *testing.T) {
	client, commands := helperClient(t, "success")
	client.timeout = 40 * time.Millisecond
	client.slots <- struct{}{}
	client.slots <- struct{}{}
	_, err := client.Parse(t.Context(), "https://example.org/", []byte("<title>Page</title>"))
	if !errors.Is(err, ErrParserTimeout) {
		t.Fatalf("error = %v", err)
	}
	if len(*commands) != 0 {
		t.Fatal("slot waiter started a child")
	}
	<-client.slots
	<-client.slots
}

func TestParallelCallsRespectSlots(t *testing.T) {
	client, _ := helperClient(t, "gated")
	production, err := New()
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	var mu sync.Mutex
	var commands []*exec.Cmd
	client.command = func(ctx context.Context, finalURL string) *exec.Cmd {
		cmd := production.newCommand(ctx, finalURL)
		cmd.Args = []string{
			cmd.Path,
			"-test.run=^TestParserProcessHelper$",
			"--",
			directory,
			"--parser-helper",
			"gated",
		}
		cmd.Env = append(cmd.Env, "GORACE=atexit_sleep_ms=0")
		mu.Lock()
		commands = append(commands, cmd)
		mu.Unlock()
		return cmd
	}
	done := make(chan error, 2)
	for range parserSlots {
		go func() {
			_, parseErr := client.Parse(t.Context(), "https://example.org/", []byte("<title>Page</title>"))
			done <- parseErr
		}()
	}
	waitForChildren(t, directory, parserSlots)
	caller, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err = client.Parse(caller, "https://example.org/", []byte("<title>Page</title>"))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("third caller: %v", err)
	}
	mu.Lock()
	count := len(commands)
	mu.Unlock()
	if count != parserSlots {
		t.Fatalf("started %d children while both slots occupied", count)
	}
	if err := os.WriteFile(filepath.Join(directory, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for range parserSlots {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	assertReaped(t, commands)
}

func TestMaximumHTMLThroughChild(t *testing.T) {
	client, commands := helperClient(t, "success")
	if client.timeout != 3*time.Second {
		t.Fatal("production parser deadline changed", client.timeout)
	}
	client.timeout = 15 * time.Second
	html := []byte("<title>Large page</title><!--")
	html = append(html, bytes.Repeat([]byte("x"), MaxHTMLBytes-len(html)-3)...)
	html = append(html, []byte("-->")...)
	result, err := client.Parse(t.Context(), "https://example.org/", html)
	if err != nil || result.Metadata.Title != "Large page" {
		t.Fatalf("result: %+v, %v", result, err)
	}
	assertReaped(t, *commands)
}

func TestFailedStartReleasesSlot(t *testing.T) {
	client, _ := helperClient(t, "success")
	client.executable = filepath.Join(t.TempDir(), "absent")
	client.command = nil
	_, err := client.Parse(t.Context(), "https://example.org/", []byte("<title>Page</title>"))
	if !errors.Is(err, ErrParserFailed) {
		t.Fatalf("error = %v", err)
	}
	if len(client.slots) != 0 {
		t.Fatal("failed Start kept a slot")
	}
}
