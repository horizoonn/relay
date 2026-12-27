package parserprocess

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"

	contract "github.com/horizoonn/relay/shared/pkg/processing/v1"
	pb "github.com/horizoonn/relay/shared/pkg/proto/relay/content/processing/v1"

	"github.com/horizoonn/relay/processing/internal/client/htmlparser"
	"github.com/horizoonn/relay/processing/internal/domain"
	"github.com/horizoonn/relay/processing/internal/resultproto"
)

const (
	Mode           = "parser"
	FinalURLEnv    = "RELAY_PARSER_FINAL_URL"
	MaxHTMLBytes   = 4 << 20
	MaxOutputBytes = 2 << 20
	MaxStderrBytes = 32 << 10

	parserTimeout  = 3 * time.Second
	parserSlots    = 2
	pipeWaitDelay  = 100 * time.Millisecond
	parserMemLimit = "128MiB"
)

var (
	ErrInvalidInput   = errors.New("invalid parser input")
	ErrParserTimeout  = domain.ErrParserTimeout
	ErrParserFailed   = domain.ErrParserFailed
	ErrParserProtocol = errors.New("parser protocol failed")
	ErrOutputTooLarge = errors.New("parser output exceeds limit")
	ErrStderrTooLarge = errors.New("parser diagnostics exceed limit")
)

type Client struct {
	executable string
	slots      chan struct{}
	timeout    time.Duration
	command    func(context.Context, string) *exec.Cmd
}

func New() (*Client, error) {
	executable, err := os.Executable()
	if err != nil || !filepath.IsAbs(executable) {
		return nil, ErrParserFailed
	}
	return &Client{
		executable: executable,
		slots:      make(chan struct{}, parserSlots),
		timeout:    parserTimeout,
	}, nil
}

func Serve(ctx context.Context, finalURL string, input io.Reader, output io.Writer) error {
	html, err := io.ReadAll(io.LimitReader(input, MaxHTMLBytes+1))
	if err != nil {
		return ErrInvalidInput
	}
	if err = ValidateInput(finalURL, html); err != nil {
		return err
	}
	result, err := htmlparser.Parse(ctx, finalURL, html)
	if err != nil {
		return err
	}
	wire := resultproto.ToProto(result)
	if err = contract.ValidateResult(wire); err != nil {
		return ErrParserProtocol
	}
	data, err := proto.MarshalOptions{Deterministic: true}.Marshal(wire)
	if err != nil {
		return ErrParserProtocol
	}
	if len(data) > MaxOutputBytes {
		return ErrOutputTooLarge
	}
	n, err := output.Write(data)
	if err != nil {
		return err
	}
	if n != len(data) {
		return io.ErrShortWrite
	}
	return nil
}

func ValidateInput(finalURL string, html []byte) error {
	target, err := url.Parse(finalURL)
	if err != nil || len(finalURL) > domain.MaxFinalURLBytes || !utf8.ValidString(finalURL) ||
		strings.ContainsFunc(finalURL, unicode.IsControl) ||
		(target.Scheme != "http" && target.Scheme != "https") || target.Hostname() == "" ||
		target.User != nil || target.Opaque != "" || len(html) > MaxHTMLBytes || !utf8.Valid(html) {
		return ErrInvalidInput
	}
	return nil
}

func (c *Client) Parse(ctx context.Context, finalURL string, html []byte) (domain.Result, error) {
	operation, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	if err := ValidateInput(finalURL, html); err != nil {
		return domain.Result{}, ErrInvalidInput
	}
	select {
	case c.slots <- struct{}{}:
		defer func() { <-c.slots }()
	case <-operation.Done():
		return domain.Result{}, contextError(ctx, operation)
	}
	if operation.Err() != nil {
		return domain.Result{}, contextError(ctx, operation)
	}
	result, err := c.execute(operation, finalURL, html)
	if ctx.Err() != nil || operation.Err() != nil {
		return domain.Result{}, contextError(ctx, operation)
	}
	return result, err
}

func (c *Client) execute(ctx context.Context, finalURL string, html []byte) (domain.Result, error) {
	childContext, stop := context.WithCancel(ctx)
	defer stop()
	command := c.newCommand(childContext, finalURL)
	command.Stdin = bytes.NewReader(html)
	stdout := &limitedOutput{
		limit:  MaxOutputBytes,
		retain: true,
		stop:   stop,
	}
	stderr := &limitedOutput{
		limit: MaxStderrBytes,
		stop:  stop,
	}
	command.Stdout, command.Stderr = stdout, stderr
	command.WaitDelay = pipeWaitDelay
	runErr := command.Run()
	switch {
	case stdout.exceeded:
		return domain.Result{}, ErrOutputTooLarge
	case stderr.exceeded:
		return domain.Result{}, ErrStderrTooLarge
	case runErr != nil:
		return domain.Result{}, ErrParserFailed
	}
	data, err := io.ReadAll(io.LimitReader(&stdout.data, MaxOutputBytes+1))
	if err != nil || len(data) == 0 || len(data) > MaxOutputBytes {
		return domain.Result{}, ErrParserProtocol
	}
	return DecodeOutput(data)
}

func DecodeOutput(data []byte) (domain.Result, error) {
	var wire pb.ProcessingResult
	if err := (proto.UnmarshalOptions{RecursionLimit: 16}).Unmarshal(data, &wire); err != nil {
		return domain.Result{}, ErrParserProtocol
	}
	if len(wire.ProtoReflect().GetUnknown()) > 0 {
		return domain.Result{}, ErrParserProtocol
	}
	if err := contract.ValidateResult(&wire); err != nil {
		return domain.Result{}, ErrParserProtocol
	}
	result, err := resultproto.FromProto(&wire)
	if err != nil || result.ExtractorVersion != htmlparser.Version {
		return domain.Result{}, ErrParserProtocol
	}
	if result.Outcome == domain.OutcomeFailed &&
		result.ErrorCode != domain.ErrorParserError &&
		result.ErrorCode != domain.ErrorNoUsefulContent &&
		result.ErrorCode != domain.ErrorInternalError {
		return domain.Result{}, ErrParserProtocol
	}
	return result, nil
}

func (c *Client) newCommand(ctx context.Context, finalURL string) *exec.Cmd {
	if c.command != nil {
		return c.command(ctx, finalURL)
	}
	command := exec.CommandContext(ctx, c.executable, Mode) //nolint:gosec // Fixed own executable from os.Executable; no user-selected command or arguments.
	command.Env = []string{"GOMAXPROCS=1", "GOMEMLIMIT=" + parserMemLimit, FinalURLEnv + "=" + finalURL}
	return command
}

func contextError(caller, operation context.Context) error {
	if err := caller.Err(); err != nil {
		return err
	}
	if operation.Err() != nil {
		return ErrParserTimeout
	}
	return ErrParserFailed
}
