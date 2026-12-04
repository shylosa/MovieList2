package main

import (
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"testing"

	"movielist-app/internal/ai"
)

func TestRecognitionBatchesOfTenAndNoSemanticRetry(t *testing.T) {
	var inputs []int
	a, dir := newRecognitionFixture(t, func(w http.ResponseWriter, r *http.Request) {
		batch := readRecognitionInput(t, r)
		inputs = append(inputs, len(batch))
		response := make([]ai.RecognizedTitle, len(batch))
		for i, slot := range batch {
			response[i] = ai.RecognizedTitle{RequestID: slot.RequestID, Action: "abstain"}
		}
		fakeInference(w, response)
	})
	a.tmdbClient.SetTransport(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return fixtureResponse(`{"results":[]}`)
	}))
	var files []string
	for i := range 11 {
		files = append(files, filepath.Join(dir, fmt.Sprintf("Fixture%02d.2024.mkv", i)))
	}
	result := a.recognizeAutomaticScan(t.Context(), files)
	if !slices.Equal(inputs, []int{10, 1}) || result.unresolved != 11 || result.aiAccepted != 0 {
		t.Fatalf("inputs=%v result=%+v", inputs, result)
	}
}
