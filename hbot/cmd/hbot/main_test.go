package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIPrintsUsageOnlyForArgAndFlagErrors(t *testing.T) {
	missingClient := filepath.Join(t.TempDir(), "missing-client.yaml")
	home := t.TempDir()

	usageCases := []struct {
		name string
		args []string
		want string
	}{
		{name: "unknown flag", args: []string{"chat", "tail", "--nope"}, want: "unknown flag: --nope"},
		{name: "missing send text", args: []string{"chat", "send", "--user", "alice"}, want: "accepts 1 arg(s), received 0"},
		{name: "extra send args", args: []string{"chat", "send", "--user", "alice", "hello", "extra"}, want: "accepts 1 arg(s), received 2"},
		{name: "extra tail args", args: []string{"chat", "tail", "extra"}, want: `unknown command "extra" for "hbot chat tail"`},
		{name: "missing bot id", args: []string{"ops", "bot", "start"}, want: "accepts 1 arg(s), received 0"},
		{name: "unknown server flag", args: []string{"server", "start", "--nope"}, want: "unknown flag: --nope"},
	}
	for _, tc := range usageCases {
		t.Run(tc.name, func(t *testing.T) {
			code, out := runCLI(t, tc.args)
			if code == 0 {
				t.Fatalf("expected non-zero exit, output=%q", out)
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("missing error %q in %q", tc.want, out)
			}
			if !strings.Contains(out, "Usage:") {
				t.Fatalf("usage error should print usage, output=%q", out)
			}
			if strings.Count(out, tc.want) != 1 {
				t.Fatalf("error printed more than once: %q", out)
			}
		})
	}

	runtimeCases := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "chat tail connect failure",
			args: []string{"chat", "tail", "--user", "alice", "--addr", "127.0.0.1:1", "--client-config", missingClient},
			want: "chat: connect:",
		},
		{
			name: "invalid wait duration",
			args: []string{"chat", "send", "--user", "alice", "--wait", "notaduration", "--client-config", missingClient, "hello"},
			want: "invalid --wait:",
		},
		{
			name: "ops status without remote url",
			args: []string{"ops", "status", "--client-config", missingClient},
			want: "remote ops URL not configured",
		},
		{
			name: "ops pair missing url",
			args: []string{"ops", "pair", "--client-config", missingClient, "--code", "abc"},
			want: "--url is required for pairing",
		},
		{
			name: "server stop without daemon",
			args: []string{"--home", home, "server", "stop"},
			want: "localipc: socket not available",
		},
	}
	for _, tc := range runtimeCases {
		t.Run(tc.name, func(t *testing.T) {
			code, out := runCLI(t, tc.args)
			if code == 0 {
				t.Fatalf("expected non-zero exit, output=%q", out)
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("missing error %q in %q", tc.want, out)
			}
			if strings.Contains(out, "Usage:") {
				t.Fatalf("runtime error should not print usage, output=%q", out)
			}
			if strings.Count(out, tc.want) != 1 {
				t.Fatalf("error printed more than once: %q", out)
			}
		})
	}
}

func runCLI(t *testing.T, args []string) (int, string) {
	t.Helper()
	t.Setenv("HBOT_OPS_URL", "")
	t.Setenv("HBOT_OPS_TOKEN", "")

	cmd := newRootCmd()
	var stdout, stderr bytes.Buffer
	cmd.SetOut(&stdout)
	cmd.SetErr(&stderr)
	code := run(cmd, args)
	return code, stdout.String() + stderr.String()
}
