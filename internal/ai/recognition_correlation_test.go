package ai

import (
	"context"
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
	missing := correlateRecognition(t.Context(), inputs, rows, got)
	if len(missing) != 2 || missing[0] != 4 || missing[1] != 8 {
		t.Fatalf("missing = %v", missing)
	}
	for i, action := range []string{"select", "", "propose", "", "", "abstain", "reject_all", "", "", ""} {
		if action == "" {
			if got[i] != nil {
				t.Fatalf("slot %d accepted %+v", i, got[i])
			}
		} else if got[i] == nil || got[i].Action != action {
			t.Fatalf("slot %d = %+v, want %s", i, got[i], action)
		}
	}
}
