package ai

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"movielist-app/internal/tmdb"
)

func FileRecognitionContextFromPath(path string) FileRecognitionContext {
	var client tmdb.Client
	return FileRecognitionContext{RecognitionEvidence: client.NewFileRecognition(context.Background(), tmdb.ParseFilename(path), path).Evidence()}
}

func TestRecognitionContractCorrelation(t *testing.T) {
	inputs := []FileRecognitionContext{
		{RequestID: "a", RecognitionEvidence: tmdb.RecognitionEvidence{Candidates: []tmdb.RecognitionOption{{Identity: "movie:42"}}}},
		{RequestID: "b", RecognitionEvidence: tmdb.RecognitionEvidence{Candidates: []tmdb.RecognitionOption{{Identity: "tv:42"}}, StrictTV: true}},
		{RequestID: "c"}, {RequestID: "duplicate"}, {RequestID: "missing"}, {RequestID: "abstention"},
		{RequestID: "negative"}, {RequestID: "invalid_year"}, {RequestID: "numeric"}, {RequestID: "invalid_action"},
	}
	data := `[
        {"request_id":"c","action":"propose","search_title":"Enemy","media_type":"movie","year":2013},
        {"request_id":"a","action":"select","candidate":"movie:42"},
        {"request_id":"b","action":"select","candidate":"movie:42"},
        {"request_id":"duplicate","action":"propose","search_title":"Different","media_type":"movie"},
        {"request_id":"duplicate","action":"abstain"},
        {"request_id":"abstention","action":"abstain"},
        {"request_id":"negative","action":"reject_all"},
        {"request_id":"invalid_year","action":"propose","search_title":"Enemy","media_type":"movie","year":42},
        {"id":8,"action":"abstain"},
        {"request_id":"invalid_action","action":"guess","candidate":"movie:42"}
    ]`
	rows, err := parseRecognizeResponse(data)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]*RecognizedTitle, len(inputs))
	missing := correlateRecognition(t.Context(), recognitionAttempt{}, inputs, rows, got, make([]string, len(inputs)), nil)
	if !slices.Equal(missing, []int{1, 3, 4, 8, 9}) {
		t.Fatalf("missing = %v", missing)
	}
	for i, action := range []string{"select", "", "propose", "", "", "abstain", "reject_all", "propose", "", ""} {
		if action == "" {
			if got[i] != nil {
				t.Fatalf("slot %d accepted %+v", i, got[i])
			}
		} else if got[i] == nil || got[i].Action != action {
			t.Fatalf("slot %d = %+v, want %s", i, got[i], action)
		}
	}
}

func TestRecognitionResponseNormalization(t *testing.T) {
	input := FileRecognitionContext{RequestID: "r", RecognitionEvidence: tmdb.RecognitionEvidence{
		Candidates: []tmdb.RecognitionOption{{Identity: "movie:42"}},
	}}
	for _, tc := range []struct {
		name, fields, action, reason string
	}{
		{"select neutral", `"action":"select","candidate":"movie:42","year":null,"search_title":"","media_type":null`, "select", ""},
		{"select metadata", `"action":"select","candidate":"movie:42","year":2024,"media_type":"movie","extra":{"hint":null}`, "select", ""},
		{"propose null", `"action":"propose","search_title":" Signal ","media_type":"movie","year":null,"candidate":""`, "propose", ""},
		{"propose title only", `"action":"propose","search_title":"Signal"`, "propose", ""},
		{"propose legacy null type", `"action":"propose","search_title":"Signal","media_type":null`, "propose", ""},
		{"propose ignores legacy type", `"action":"propose","search_title":"Signal","media_type":"other"`, "propose", ""},
		{"abstain neutral", `"action":"abstain","candidate":"","search_title":null`, "abstain", ""},
		{"reject all neutral", `"action":"reject_all","candidate":null,"year":null`, "reject_all", ""},
		{"unlisted", `"action":"select","candidate":"movie:9"`, "", "candidate_not_in_whitelist"},
		{"select conflict", `"action":"select","candidate":"movie:42","search_title":"Other"`, "", "contradictory_action_fields"},
		{"type conflict", `"action":"select","candidate":"movie:42","media_type":"tv"`, "", "contradictory_action_fields"},
		{"abstain conflict", `"action":"abstain","candidate":"movie:42"`, "", "contradictory_action_fields"},
		{"unknown action", `"action":"maybe"`, "", "invalid_action"},
		{"discard invalid year", `"action":"propose","search_title":"Signal","media_type":"movie","year":1`, "propose", ""},
		{"discard malformed year", `"action":"propose","search_title":"Signal","year":"unknown"`, "propose", ""},
		{"propose contradictory candidate", `"action":"propose","search_title":"Signal","candidate":"movie:42"`, "", "contradictory_action_fields"},
		{"invalid type", `"action":"select","candidate":42`, "", "invalid_field_type"},
		{"missing required field", `"action":"select","candidate":null`, "", "missing_required_field"},
		{"duplicate key", `"action":"select","candidate":"movie:42","candidate":"movie:43"`, "", "conflicting_response"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := parseRecognizeResponse(`[{"request_id":"r",` + tc.fields + `}]`)
			if err != nil || len(rows) != 1 {
				t.Fatalf("parse: %v %v", rows, err)
			}
			got := make([]*RecognizedTitle, 1)
			correlateRecognition(t.Context(), recognitionAttempt{}, []FileRecognitionContext{input}, rows, got, make([]string, 1), nil)
			if tc.reason != "" {
				if got[0] != nil || !slices.Contains(rows[0].diagnostic.reasons, tc.reason) {
					t.Fatalf("accepted=%+v reasons=%v, want %s", got[0], rows[0].diagnostic.reasons, tc.reason)
				}
			} else if got[0] == nil || got[0].Action != tc.action || got[0].Year != nil ||
				(tc.action == "select" && (got[0].MediaType != "" || got[0].SearchTitle != "")) ||
				(tc.action == "propose" && (got[0].Candidate != "" || got[0].SearchTitle != "Signal" || got[0].MediaType != "")) {
				t.Fatalf("normalized: %+v", got[0])
			}
		})
	}
	for _, tc := range []struct{ data, code string }{
		{`[{"request_id":]`, "invalid_json"},
		{`{"rows":[{"request_id":"r"}]}`, "invalid_root_type"},
		{`null`, "invalid_root_type"},
	} {
		_, err := parseRecognizeResponse(tc.data)
		var payload *recognitionPayloadError
		if !errors.As(err, &payload) || payload.code != tc.code ||
			(tc.code == "invalid_json" && (payload.offset == 0 || !strings.Contains(payload.kind, "syntax"))) {
			t.Errorf("%s: %+v", tc.data, err)
		}
	}
}

func TestRecognitionDriftedGroqNormalization(t *testing.T) {
	movieInput := FileRecognitionContext{RequestID: "r", RecognitionEvidence: tmdb.RecognitionEvidence{
		Candidates: []tmdb.RecognitionOption{{Identity: "movie:42"}},
	}}
	strictTVInput := FileRecognitionContext{RequestID: "r", RecognitionEvidence: tmdb.RecognitionEvidence{
		Candidates: []tmdb.RecognitionOption{{Identity: "tv:42"}},
		StrictTV:   true,
	}}

	for _, tc := range []struct {
		name      string
		input     FileRecognitionContext
		fields    string
		wantAct   string
		wantCand  string
		wantTitle string
		wantYear  int
		wantErr   string
		wantNorm  string
	}{
		{
			name:     "select identity alias",
			input:    movieInput,
			fields:   `"action":"select","identity":"movie:42"`,
			wantAct:  "select",
			wantCand: "movie:42",
			wantNorm: "alias_identity_to_candidate",
		},
		{
			name:     "select identity alias with null candidate",
			input:    movieInput,
			fields:   `"action":"select","candidate":null,"identity":"movie:42"`,
			wantAct:  "select",
			wantCand: "movie:42",
			wantNorm: "alias_identity_to_candidate",
		},
		{
			name:    "select identity alias rejects unlisted candidate",
			input:   movieInput,
			fields:  `"action":"select","identity":"movie:9"`,
			wantErr: "candidate_not_in_whitelist",
		},
		{
			name:    "select identity alias enforces strict_tv",
			input:   strictTVInput,
			fields:  `"action":"select","identity":"movie:42"`,
			wantErr: "strict_media_type_mismatch",
		},
		{
			name:    "select candidate and identity conflict rejected",
			input:   movieInput,
			fields:  `"action":"select","candidate":"movie:42","identity":"movie:99"`,
			wantErr: "conflicting_response",
		},
		{
			name:    "select identity wrong type rejected",
			input:   movieInput,
			fields:  `"action":"select","identity":42`,
			wantErr: "invalid_field_type",
		},
		{
			name:     "top-level select string shorthand",
			input:    movieInput,
			fields:   `"select":"movie:42"`,
			wantAct:  "select",
			wantCand: "movie:42",
			wantNorm: "shorthand_select",
		},
		{
			name:     "top-level select object with identity",
			input:    movieInput,
			fields:   `"select":{"identity":"movie:42"}`,
			wantAct:  "select",
			wantCand: "movie:42",
			wantNorm: "shorthand_select",
		},
		{
			name:     "top-level select object with candidate",
			input:    movieInput,
			fields:   `"select":{"candidate":"movie:42"}`,
			wantAct:  "select",
			wantCand: "movie:42",
			wantNorm: "shorthand_select",
		},
		{
			name:     "top-level select bool with identity",
			input:    movieInput,
			fields:   `"select":true,"identity":"movie:42"`,
			wantAct:  "select",
			wantCand: "movie:42",
			wantNorm: "shorthand_select",
		},
		{
			name:      "top-level propose object shorthand",
			input:     movieInput,
			fields:    `"propose":{"search_title":"Enemy","year":2013}`,
			wantAct:   "propose",
			wantTitle: "Enemy",
			wantYear:  2013,
			wantNorm:  "shorthand_propose",
		},
		{
			name:      "top-level propose string shorthand",
			input:     movieInput,
			fields:    `"propose":"Enemy"`,
			wantAct:   "propose",
			wantTitle: "Enemy",
			wantNorm:  "shorthand_propose",
		},
		{
			name:      "top-level propose bool shorthand",
			input:     movieInput,
			fields:    `"propose":true,"search_title":"Enemy","year":2013`,
			wantAct:   "propose",
			wantTitle: "Enemy",
			wantYear:  2013,
			wantNorm:  "shorthand_propose",
		},
		{
			name:     "top-level abstain shorthand",
			input:    movieInput,
			fields:   `"abstain":true`,
			wantAct:  "abstain",
			wantNorm: "shorthand_abstain",
		},
		{
			name:     "top-level reject_all shorthand",
			input:    movieInput,
			fields:   `"reject_all":true`,
			wantAct:  "reject_all",
			wantNorm: "shorthand_reject_all",
		},
		{
			name:    "ambiguous select and propose shorthand rejected",
			input:   movieInput,
			fields:  `"select":"movie:42","propose":{"search_title":"Enemy"}`,
			wantErr: "contradictory_action_fields",
		},
		{
			name:    "select shorthand unlisted candidate rejected",
			input:   movieInput,
			fields:  `"select":"movie:9"`,
			wantErr: "candidate_not_in_whitelist",
		},
		{
			name:    "propose shorthand with contradictory candidate rejected",
			input:   movieInput,
			fields:  `"propose":{"search_title":"Enemy","candidate":"movie:42"}`,
			wantErr: "contradictory_action_fields",
		},
		{
			name:    "select shorthand invalid type rejected",
			input:   movieInput,
			fields:  `"select":42`,
			wantErr: "invalid_field_type",
		},
		{
			name:    "select shorthand false rejected",
			input:   movieInput,
			fields:  `"select":false`,
			wantErr: "invalid_action",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := parseRecognizeResponse(`[{"request_id":"r",` + tc.fields + `}]`)
			if err != nil || len(rows) != 1 {
				t.Fatalf("parse failed: rows=%+v err=%v", rows, err)
			}
			got := make([]*RecognizedTitle, 1)
			correlateRecognition(t.Context(), recognitionAttempt{}, []FileRecognitionContext{tc.input}, rows, got, make([]string, 1), nil)
			if tc.wantErr != "" {
				if got[0] != nil || !slices.Contains(rows[0].diagnostic.reasons, tc.wantErr) {
					t.Fatalf("accepted=%+v reasons=%v, want %s", got[0], rows[0].diagnostic.reasons, tc.wantErr)
				}
				return
			}
			if got[0] == nil || got[0].Action != tc.wantAct {
				t.Fatalf("got=%+v reasons=%v, want action=%s", got[0], rows[0].diagnostic.reasons, tc.wantAct)
			}
			if tc.wantCand != "" && got[0].Candidate != tc.wantCand {
				t.Fatalf("candidate=%q, want %q", got[0].Candidate, tc.wantCand)
			}
			if tc.wantTitle != "" && got[0].SearchTitle != tc.wantTitle {
				t.Fatalf("search_title=%q, want %q", got[0].SearchTitle, tc.wantTitle)
			}
			if tc.wantYear != 0 && (got[0].Year == nil || *got[0].Year != tc.wantYear) {
				t.Fatalf("year=%v, want %d", got[0].Year, tc.wantYear)
			}
			if tc.wantNorm != "" && !slices.Contains(rows[0].diagnostic.normalized, tc.wantNorm) {
				t.Fatalf("normalized=%v, want %q", rows[0].diagnostic.normalized, tc.wantNorm)
			}
		})
	}
}
