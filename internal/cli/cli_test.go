package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/AbrahamCete/movilidad-cli/internal/mitma"
	"github.com/AbrahamCete/movilidad-cli/internal/mitmatest"
)

type harness struct {
	app            *App
	srv            *mitmatest.Server
	stdout, stderr bytes.Buffer
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	h := &harness{srv: mitmatest.New(t)}
	h.app = &App{
		Version: "0.1.0",
		Client:  mitma.NewClient(mitma.WithBaseURL(h.srv.URL), mitma.WithRetryDelay(0)),
		Stdin:   strings.NewReader(""),
		Stdout:  &h.stdout,
		Stderr:  &h.stderr,
	}
	return h
}

func (h *harness) run(args ...string) int {
	h.stdout.Reset()
	h.stderr.Reset()
	return h.app.Run(context.Background(), args)
}

var dataCommands = [][]string{
	{"dates", "--dataset", "overnight"},
	{"monthly", "--from", "2025-08"},
	{"zones", "--query", "madrid"},
	{"overnight", "--date", "2025-12-08", "--zone=28079"},
	{"people", "--date", "2024-12-31", "--trips", "2+"},
}

func TestDataCommandsJSONAndHuman(t *testing.T) {
	h := newHarness(t)
	for _, args := range dataCommands {
		t.Run(args[0], func(t *testing.T) {
			if code := h.run(args...); code != ExitOK || h.stderr.Len() != 0 {
				t.Fatalf("exit=%d stderr=%s", code, h.stderr.String())
			}
			var out struct {
				Warnings []mitma.Warning `json:"warnings"`
				Source   mitma.Source    `json:"source"`
			}
			if err := json.Unmarshal(h.stdout.Bytes(), &out); err != nil || out.Source.Attribution != mitma.AttributionText || out.Warnings == nil {
				t.Fatalf("output = %s, %v", h.stdout.String(), err)
			}
			if code := h.run(append(args, "--human")...); code != ExitOK {
				t.Fatalf("human exit=%d stderr=%s", code, h.stderr.String())
			}
			human := h.stdout.String()
			if !strings.Contains(human, "Source: "+mitma.AttributionText+" ("+mitma.LicenseURL+")") || !strings.Contains(human, "loopback override active") {
				t.Fatalf("missing footer or notice:\n%s", human)
			}
		})
	}
}

func TestMissingValuesAreNullOrNotAvailable(t *testing.T) {
	h := newHarness(t)
	h.run("monthly", "--from", "2025-08")
	if out := h.stdout.String(); !strings.Contains(out, `"viajes_km": null`) || strings.Contains(out, `"viajes_km": 0`) {
		t.Errorf("JSON output = %s", out)
	}
	h.run("monthly", "--from", "2025-08", "--human")
	if out := h.stdout.String(); !strings.Contains(out, "viajes_km=N/A") {
		t.Errorf("human output = %s", out)
	}
}

func TestUpstreamTextIsMadeSafe(t *testing.T) {
	h := newHarness(t)
	h.srv.Bodies[mitmatest.MonthlyPath] = []byte("año|mes|tipo_movilidad|distancia|viajes|viajes_km\n2024|01|a\x1b[31m\u0085\u202eb|2-10|1|1\n")
	h.run("monthly")
	if out := h.stdout.String(); strings.ContainsAny(out, "\x1b\u0085\u202e") || !strings.Contains(out, `\u202e`) {
		t.Errorf("JSON output = %q", out)
	}
	h.run("monthly", "--human")
	if out := h.stdout.String(); strings.ContainsAny(out, "\x1b\u0085\u202e") || !strings.Contains(out, "| ab |") {
		t.Errorf("human output = %q", out)
	}
}

func TestInvalidInputExitsTwoWithoutIO(t *testing.T) {
	h := newHarness(t)
	for name, args := range map[string][]string{
		"unknown command":      {"trips"},
		"unknown flag":         {"dates", "--dataset", "people", "--all"},
		"missing dataset":      {"dates"},
		"positional":           {"zones", "madrid"},
		"positional after --":  {"zones", "--", "madrid"},
		"repeated value flag":  {"dates", "--dataset", "people", "--dataset", "people"},
		"repeated alias":       {"dates", "--dataset", "people", "-dataset=people"},
		"repeated bool flag":   {"version", "--human", "--human=false"},
		"bad bool":             {"version", "--human=maybe"},
		"flag without value":   {"zones", "--query"},
		"flag eats flag":       {"zones", "--query", "--human"},
		"empty value":          {"zones", "--query", ""},
		"invisible value":      {"zones", "--query", "\u200b"},
		"empty-folding value":  {"zones", "--query", "\u0301"},
		"BiDi value":           {"zones", "--query", "a\u202eb"},
		"control value":        {"zones", "--query", "a\x07b"},
		"invalid UTF-8":        {"zones", "--query", "a\xff"},
		"zero limit":           {"zones", "--limit", "0"},
		"padded limit":         {"zones", "--limit", "010"},
		"overflowing limit":    {"zones", "--limit", "99999999999999999999"},
		"negative offset":      {"zones", "--offset=-1"},
		"limit on dates":       {"dates", "--dataset", "people", "--limit", "5"},
		"zero timeout":         {"zones", "--timeout", "0s"},
		"bad timeout":          {"zones", "--timeout", "soon"},
		"missing date":         {"overnight", "--zone", "28079"},
		"missing people date":  {"people"},
		"impossible date":      {"overnight", "--date", "2025-02-30"},
		"bad zone":             {"people", "--date", "2024-12-31", "--zone", "../x"},
		"mcp arguments":        {"mcp", "--human"},
		"help topic":           {"help", "trips"},
		"help with two topics": {"help", "dates", "zones"},
		"version argument":     {"version", "x"},
		"subcommand --help":    {"dates", "--help"},
	} {
		if code := h.run(args...); code != ExitUsage || h.stdout.Len() != 0 || !strings.Contains(h.stderr.String(), "rror") {
			t.Errorf("%s: exit=%d stdout=%q stderr=%q", name, code, h.stdout.String(), h.stderr.String())
		}
	}
	if n := h.srv.Hits.Load(); n != 0 {
		t.Fatalf("invalid input made %d requests", n)
	}
}

func TestExitCodes(t *testing.T) {
	tests := []struct {
		name   string
		status int
		header string
		exit   int
		code   string
	}{
		{"unpublished", 404, "", ExitNotFound, "not_found"},
		{"rate limited", 429, "3", ExitUpstream, "rate_limited"},
		{"blocked", 403, "", ExitUpstream, "rate_limited"},
		{"server error", 500, "", ExitUpstream, "upstream_error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t)
			h.srv.Before = func(w http.ResponseWriter, _ *http.Request) bool {
				if tt.header != "" {
					w.Header().Set("Retry-After", tt.header)
				}
				w.WriteHeader(tt.status)
				return true
			}
			if code := h.run("overnight", "--date", "2025-12-08"); code != tt.exit {
				t.Fatalf("exit = %d", code)
			}
			var env cliErrorEnvelope
			if err := json.Unmarshal(h.stderr.Bytes(), &env); err != nil || env.Error.Code != tt.code || env.Error.RetryAfter != tt.header {
				t.Fatalf("stderr = %s", h.stderr.String())
			}
			h.run("overnight", "--date", "2025-12-08", "--human")
			if !strings.HasPrefix(h.stderr.String(), "Error: ") {
				t.Fatalf("human stderr = %s", h.stderr.String())
			}
		})
	}
}

func TestTimeoutFlag(t *testing.T) {
	h := newHarness(t)
	h.srv.Before = func(_ http.ResponseWriter, r *http.Request) bool { <-r.Context().Done(); return true }
	if code := h.run("monthly", "--timeout", "50ms"); code != ExitUpstream || !strings.Contains(h.stderr.String(), `"timeout"`) {
		t.Fatalf("exit=%d stderr=%s", code, h.stderr.String())
	}
}

func TestSecretsInArgumentsAreNotEchoed(t *testing.T) {
	h := newHarness(t)
	const secret = "Bear\u202eer secret123"
	for _, args := range [][]string{{secret}, {"help", secret}, {"dates", "--" + secret}, {"dates", "--" + secret + "=x"}, {"zones", "--timeout", "Bearer secret123"}} {
		if code := h.run(args...); code != ExitUsage || strings.Contains(h.stderr.String(), "secret123") {
			t.Errorf("%q: exit=%d stderr=%s", args, code, h.stderr.String())
		}
	}
}

func TestHelpCoversEveryCommand(t *testing.T) {
	h := newHarness(t)
	if h.run() != ExitOK || h.run("--help") != ExitOK {
		t.Fatal("general help failed")
	}
	usage := h.stdout.String()
	for _, cmd := range []string{"dates", "monthly", "zones", "overnight", "people", "mcp", "version", "help"} {
		if !strings.Contains(usage, "\n  "+cmd) {
			t.Errorf("usage does not list %s", cmd)
		}
		if code := h.run("help", cmd); code != ExitOK || !strings.HasPrefix(h.stdout.String(), "Usage: movilidad "+cmd) {
			t.Errorf("help %s: exit=%d %s", cmd, code, h.stdout.String())
		}
	}
	if !strings.Contains(usage, mitma.LicenseURL) || !strings.Contains(usage, mitma.AttributionText) {
		t.Error("usage lacks the licence")
	}
}

func TestVersion(t *testing.T) {
	h := newHarness(t)
	h.run("version")
	var v map[string]string
	if err := json.Unmarshal(h.stdout.Bytes(), &v); err != nil || v["version"] != "0.1.0" || v["name"] != "movilidad-cli" {
		t.Fatalf("version = %s", h.stdout.String())
	}
	if h.run("--version", "--human"); h.stdout.String() != "movilidad-cli 0.1.0\n" {
		t.Fatalf("version = %q", h.stdout.String())
	}
}

func TestMCPWiring(t *testing.T) {
	h := newHarness(t)
	if code := h.run("mcp"); code != ExitUpstream {
		t.Fatalf("missing runner: exit=%d", code)
	}
	for _, tt := range []struct {
		err  error
		code int
	}{{nil, ExitOK}, {io.ErrClosedPipe, ExitUpstream}} {
		h.app.RunMCP = func(_ context.Context, c *mitma.Client, _ io.Reader, _ io.Writer) error {
			if c != h.app.Client {
				t.Error("wrong client")
			}
			return tt.err
		}
		if code := h.run("mcp"); code != tt.code {
			t.Errorf("runner error %v: exit=%d", tt.err, code)
		}
	}
}

func TestEffectiveHumanFlag(t *testing.T) {
	for args, want := range map[string]bool{"": false, "--human": true, "-human": true, "--human=false": false, "--human=1": true, "-- --human": false} {
		if got := EffectiveHumanFlag(strings.Fields(args)); got != want {
			t.Errorf("%q = %v", args, got)
		}
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestOutputFailureExitsOne(t *testing.T) {
	h := newHarness(t)
	h.app.Stdout = failingWriter{}
	for _, args := range append(dataCommands, []string{"version"}, []string{"help"}) {
		if code := h.run(args...); code != ExitUpstream || h.stderr.Len() == 0 {
			t.Errorf("%v: exit=%d", args, code)
		}
	}
}

func TestBlockedWritersRespectContext(t *testing.T) {
	r, w := io.Pipe() // nobody reads
	defer r.Close()
	h := newHarness(t)
	h.app.Stdout, h.app.Stderr = w, w
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(30*time.Millisecond, cancel)
	done := make(chan int, 1)
	go func() { done <- h.app.Run(ctx, []string{"help"}) }()
	select {
	case code := <-done:
		if code != ExitUpstream {
			t.Fatalf("exit = %d", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("blocked output ignores cancellation")
	}
}

func TestHugeNumbersAreUpstreamErrors(t *testing.T) {
	h := newHarness(t)
	for _, cell := range []string{"1e306", "1e308"} {
		h.srv.Bodies[mitmatest.OvernightPath] = mitmatest.Gzip("fecha|zona_residencia|zona_pernoctacion|personas\n" + strings.Repeat("20251208|28079|28079|"+cell+"\n", 3))
		code := h.run("overnight", "--date", "2025-12-08")
		if errOut := h.stderr.String(); code != ExitUpstream || h.stdout.Len() != 0 || !strings.Contains(errOut, "upstream_error") || strings.Contains(errOut, "unsupported value") {
			t.Errorf("%s: exit=%d stdout=%q stderr=%q", cell, code, h.stdout.String(), errOut)
		}
	}
}
