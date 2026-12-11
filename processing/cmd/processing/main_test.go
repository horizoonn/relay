package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestDispatchModes(t *testing.T) {
	t.Setenv("PROCESSING_KAFKA_BROKERS", "")
	for _, args := range [][]string{
		nil,
		{"parser", "extra"},
		{"unknown"},
		{"resume"},
	} {
		var output, diagnostic bytes.Buffer
		if code := run(args, strings.NewReader(""), &output, &diagnostic); code != 2 {
			t.Fatalf("args=%v: exit code = %d", args, code)
		}
		if output.Len() != 0 {
			t.Fatal("diagnostic leaked into protocol stdout")
		}
	}
	t.Setenv("RELAY_PARSER_FINAL_URL", "invalid private url")
	var output, diagnostic bytes.Buffer
	if code := run([]string{"parser"}, strings.NewReader("invalid private HTML"), &output, &diagnostic); code != 1 {
		t.Fatal(code)
	}
	if strings.Contains(diagnostic.String(), "private") {
		t.Fatal("diagnostic exposed input")
	}
}
