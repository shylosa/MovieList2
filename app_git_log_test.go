package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
)

func TestGitFailureLogsCauseWithoutCredentials(t *testing.T) {
	for _, command := range []string{"clone", "add", "commit", "push"} {
		t.Run(command, func(t *testing.T) {
			a, _ := newTestAppDB(t, nil)
			var output bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
			defer slog.SetDefault(previous)
			var ui string
			a.eventEmitter = func(_ context.Context, name string, args ...interface{}) {
				if name == "log-message" {
					ui += args[0].(string)
				}
			}
			a.gitRunner = func(_ context.Context, _, _ string, args ...string) ([]byte, error) {
				if args[0] == "diff" {
					return nil, pagesTestExit(1)
				}
				if args[0] != command {
					return nil, nil
				}
				return []byte("To https://user:private-password@github.com/example/repo.git?token=private-query\n! [rejected] main -> main (non-fast-forward)\nAuthorization: Bearer private-header\npassword=private-value\nghp_privateToken\nC:\\private\\repo"), pagesTestExit(1)
			}
			_, err := a.publishPagesAttempt(a.ctx, *a.cfg, nil)
			if err == nil {
				t.Fatal("expected publication failure")
			}
			ui += err.Error()
			var event map[string]any
			if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &event); err != nil {
				t.Fatal(err)
			}
			if event["msg"] != "git_command_failed" || event["command"] != command || event["level"] != "ERROR" || !strings.Contains(event["output"].(string), "non-fast-forward") {
				t.Fatalf("missing Git failure cause: %v", event)
			}
			for _, secret := range []string{"private-password", "private-query", "private-header", "private-value", "ghp_privateToken", `C:\private\repo`} {
				if strings.Contains(output.String(), secret) || strings.Contains(ui, secret) {
					t.Fatalf("diagnostics exposed %q", secret)
				}
			}
		})
	}
}

func TestGitUnchangedCommitIsInformationalAndSkipsPush(t *testing.T) {
	a, _ := newTestAppDB(t, nil)
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	defer slog.SetDefault(previous)
	pushed := false
	a.gitRunner = func(_ context.Context, _, _ string, args ...string) ([]byte, error) {
		if args[0] == "diff" {
			return nil, pagesTestExit(1)
		}
		if args[0] == "commit" {
			return []byte("nothing to commit, working tree clean"), pagesTestExit(1)
		}
		if args[0] == "push" {
			pushed = true
		}
		return nil, nil
	}
	if _, err := a.publishPagesAttempt(a.ctx, *a.cfg, nil); err != nil {
		t.Fatal(err)
	}
	var event map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(output.Bytes()), &event); err != nil {
		t.Fatal(err)
	}
	if pushed || event["msg"] != "git_commit_no_changes" || event["level"] != "INFO" {
		t.Fatalf("unchanged commit handling: %v, pushed=%v", event, pushed)
	}
}

func TestSafeGitDiagnosticMasksUNCPaths(t *testing.T) {
	got := safeGitDiagnostic(`fatal: repository '\\server\share\repo' not found`)
	if strings.Contains(got, `\\server\share\repo`) {
		t.Fatalf("UNC path was not masked: %q", got)
	}
	if !strings.Contains(got, "[path]") {
		t.Fatalf("expected [path] placeholder, got %q", got)
	}
}
