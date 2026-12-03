package tmdb

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"os"
	"reflect"
	"testing"
)

func TestStage26RuneWinklerResearchPairs(t *testing.T) {
	raw, err := os.ReadFile("../../docs/reports/testdata/unicode-and-alternative-titles/results.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Pairs []struct {
			Label, Left, Right      string
			RuneRaw, RuneRawReverse float64
		}
	}
	if err := json.Unmarshal(raw, &fixture); err != nil || len(fixture.Pairs) == 0 {
		t.Fatalf("missing research pairs: %v", err)
	}
	for _, pair := range fixture.Pairs {
		a, b := runeJaroWinkler(pair.Left, pair.Right), runeJaroWinkler(pair.Right, pair.Left)
		if math.Abs(a-pair.RuneRaw) > 1e-12 || math.Abs(b-pair.RuneRawReverse) > 1e-12 {
			t.Errorf("%s: got %g/%g, want %g/%g", pair.Label, a, b, pair.RuneRaw, pair.RuneRawReverse)
		}
	}
}

func TestStage26RecordedMetadata(t *testing.T) {
	body, err := os.ReadFile("../../docs/reports/testdata/minimal-metadata-retrieval/attempts.json")
	if err != nil {
		t.Fatal(err)
	}
	type attempt struct {
		Key      string
		Status   int
		Bytes    int `json:"body_bytes"`
		Response json.RawMessage
	}
	var fixture struct {
		Attempts []attempt
	}
	if err := json.Unmarshal(body, &fixture); err != nil {
		t.Fatal(err)
	}
	recorded := make(map[string]attempt)
	for _, item := range fixture.Attempts {
		recorded[item.Key] = item
	}

	const appendTitles = "alternative_titles,translations"
	for _, tc := range []struct {
		id              int
		kind            MediaType
		title, evidence string
		year, runtime   int
	}{
		{157547, MediaTypeMovie, "Oculus", "", 2014, 105},
		{385938, MediaTypeMovie, "Oculus", "", 2013, 14},
		{60625, MediaTypeTV, "Rick and Morty", "", 2013, 0},
		{25405, MediaTypeMovie, "Забирая Чэнса", "basename:alias", 2009, 77},
		{1551025, MediaTypeMovie, "Охрана звёзд", "basename:alias", 2026, 90},
		{1561726, MediaTypeMovie, "Гениальный план", "basename:translation", 2026, 100},
	} {
		t.Run(fmt.Sprint(tc.id), func(t *testing.T) {
			client, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				q := req.URL.Query()
				q.Del("api_key")
				item, ok := recorded[req.URL.Path+"?"+q.Encode()]
				if !ok {
					t.Fatalf("missing recorded request %s", req.URL.Path)
				}
				return r2Response(item.Status, string(item.Response))
			})
			r := fileRecognition{client: client, ctx: t.Context(), queries: []titleQuery{{tc.title, "basename"}}}
			p := recognitionCandidate{key: recognitionID{tc.kind, tc.id}, ctx: t.Context()}
			if err := r.verify(&p, appendTitles); err != nil {
				t.Fatal(err)
			}
			proof := r.candidateProof(&p)
			if proof.class != titleExact || (tc.evidence != "" && proof.source != tc.evidence) ||
				p.year != tc.year || (tc.id == 157547 || tc.id == 385938 || tc.id == 25405) && p.runtime != tc.runtime ||
				p.aliases.state != titleSectionValid || p.translations.state != titleSectionValid || len(*calls) != 1 {
				t.Fatalf("proof=%+v year=%d runtime=%d alias=%s translation=%s requests=%v", proof, p.year, p.runtime, p.aliases.state, p.translations.state, *calls)
			}
		})
	}
	for _, id := range []string{"/3/movie/1561726", "/3/tv/60625"} {
		plain, credits := recorded[id+"?language=uk-UA"], recorded[id+"/credits?language=uk-UA"]
		bundled := recorded[id+"?append_to_response=credits&language=uk-UA"]
		var root, joined, cast map[string]any
		for _, sample := range []struct {
			in  attempt
			out *map[string]any
		}{{plain, &root}, {bundled, &joined}, {credits, &cast}} {
			if sample.in.Status != 200 {
				t.Fatalf("missing recorded pair: %s", id)
			}
			if err := json.Unmarshal(sample.in.Response, sample.out); err != nil {
				t.Fatal(err)
			}
		}
		delete(cast, "id")
		if !reflect.DeepEqual(joined["credits"], cast) {
			t.Fatalf("credits mismatch: %s", id)
		}
		delete(joined, "credits")
		if !reflect.DeepEqual(root, joined) {
			t.Fatalf("root mismatch: %s", id)
		}
		t.Logf("%s: plain + credits=%d B, combined=%d B", id, plain.Bytes+credits.Bytes, bundled.Bytes)
	}
}
