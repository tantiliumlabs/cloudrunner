package main

import (
	"bytes"
	"log"
	"log/slog"
	"strings"
	"testing"
)

// Logging works again after the evals' silence, with the built-in default
// logger, as at start-up.
func TestSilenceLogsRestoresOutput(t *testing.T) {
	var buf bytes.Buffer
	out, flags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	defer func() { log.SetOutput(out); log.SetFlags(flags) }()

	restore := silenceLogs()
	slog.Info("hidden")
	restore()
	slog.Info("shown")
	if s := buf.String(); strings.Contains(s, "hidden") || !strings.Contains(s, "shown") {
		t.Fatalf("log output %q", s)
	}
}
