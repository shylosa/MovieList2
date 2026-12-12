package tmdb

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"movielist-app/internal/utils"
)

func TestStage675RegressionAIProposalVoteOrder(t *testing.T) {
	c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/movie":
			if req.URL.Query().Get("query") == "Discovery Title" {
				return r2Response(200, "{\"results\":["+
					searchRow(41, "Discovery Title", 2019, 0, "3")+","+
					searchRow(43, "Discovery Title", 2019, 0, "20")+","+
					searchRow(42, "Discovery Title", 2019, 0, "900")+"]}")
			}
		case "/3/movie/41", "/3/movie/42", "/3/movie/43":
			id, _ := strconv.Atoi(strings.TrimPrefix(req.URL.Path, "/3/movie/"))
			return r2Response(200, stage26Movie(id, "Discovery Title", 2019, 95, "[]", movieExtra("")))
		}
		return r2Response(200, r2Empty)
	})
	const file = "Independent.Name.2019.mkv"
	lookup := c.NewFileRecognition(t.Context(), ParseFilename(file), file)
	_, _, _, err := lookup.VerifyHypothesis(t.Context(), "", "Discovery Title", 2019)
	if err != nil {
		t.Fatal(err)
	}
	if got := typedDetailsOrder675(*calls); !slices.Equal(got, []int{42, 43, 41}) {
		t.Fatalf("Details should follow descending votes; got %v (all %v)", got, *calls)
	}
}

func TestStage675RegressionSearchOrderIndependent(t *testing.T) {
	for _, order := range permutations675([]int{42, 41, 43, 44}) {
		t.Run(fmt.Sprint(order), func(t *testing.T) {
			votes := map[int]string{41: "20", 42: "1000", 43: "15", 44: "5"}
			var rows []string
			for _, id := range order {
				rows = append(rows, searchRow(id, "Independent Name", 2019, 0, votes[id]))
			}
			c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/movie":
					return r2Response(200, "{\"results\":["+strings.Join(rows, ",")+"]}")
				case "/3/search/tv":
					return r2Response(200, r2Empty)
				}
				id, _ := strconv.Atoi(strings.TrimPrefix(req.URL.Path, "/3/movie/"))
				if id != 0 {
					return r2Response(200, stage26Movie(id, "Independent Name", 2019, 95, "[]", movieExtra(votes[id])))
				}
				return r2Response(200, r2Empty)
			})
			const file = "Independent.Name.2019.mkv"
			info, reason, err := c.RecognizeFromParsed(t.Context(), ParseFilename(file), file)
			if err != nil || info == nil || info.TMDBID != 42 || info.NeedsReview {
				t.Fatalf("expected ID 42 without review; got %+v reason=%q err=%v calls=%v", info, reason, err, *calls)
			}
			if got := typedDetailsOrder675(*calls); !slices.Equal(got, []int{42, 41, 43}) {
				t.Fatalf("Details order = %v, want [42 41 43]", got)
			}
		})
	}
}

func TestStage675RegressionAIProposalUnverifiedCompetitor(t *testing.T) {
	const file = "Independent.Name.2019.mkv"
	const aiTitle = "Discovery Title"
	votes := map[int]string{41: "10", 42: "11", 43: "12", 44: "20"}
	var rows []string
	for id := 41; id <= 44; id++ {
		rows = append(rows, searchRow(id, aiTitle, 2019, 0, votes[id]))
	}
	c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/movie":
			if req.URL.Query().Get("query") == aiTitle {
				return r2Response(200, "{\"results\":["+strings.Join(rows, ",")+"]}")
			}
			return r2Response(200, r2Empty)
		case "/3/search/tv":
			return r2Response(200, r2Empty)
		}
		id, _ := strconv.Atoi(strings.TrimPrefix(req.URL.Path, "/3/movie/"))
		runtime := 95
		extra := movieExtra(votes[id])
		if id == 41 || id == 44 {
			extra = strings.Replace(extra, "\"titles\":[]", "\"titles\":[{\"title\":\"Independent Name\"}]", 1)
		}
		return r2Response(200, stage26Movie(id, aiTitle, 2019, runtime, "[]", extra))
	})
	lookup := c.NewFileRecognition(t.Context(), ParseFilename(file), file)
	info, _, reason, err := lookup.VerifyHypothesis(t.Context(), "", aiTitle, 2019)
	if err != nil {
		t.Fatal(err)
	}
	if info != nil && !info.NeedsReview {
		t.Fatalf("auto-accepted movie:%d with near-equal competition, including oracle movie:44 that also has an independent exact alias; reason=%q calls=%v", info.TMDBID, reason, *calls)
	}
	if got := typedDetailsOrder675(*calls); !slices.Equal(got, []int{44, 43, 42}) {
		t.Fatalf("Details order = %v, want [44 43 42]", got)
	}
}

func TestStage675RegressionInitialUnknownStates(t *testing.T) {
	var rows []string
	for i, raw := range []string{"", "null", "\"bad\"", "0", "9"} {
		rows = append(rows, searchRow(i+1, "Independent Name", 2019, 0, raw))
	}
	c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
		return r2Response(200, "{\"results\":["+strings.Join(rows, ",")+"]}")
	})
	const file = "Independent.Name.2019.mkv"
	r := c.NewFileRecognition(t.Context(), ParseFilename(file), file)
	if err := r.readSearch(searchKey{kind: MediaTypeMovie, query: "Independent Name", locale: "en-US", year: 2019}); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range r.order {
		got = append(got, p.votes.state)
	}
	if !slices.Equal(got, []string{"", "null", "invalid", "known", "known"}) || r.order[3].votes.n != 0 || r.order[4].votes.n != 9 {
		t.Fatalf("candidate vote states/values were not preserved: %q", got)
	}
}

func TestStage675RegressionOCRYearTypedOriginal(t *testing.T) {
	c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/movie":
			if strings.EqualFold(req.URL.Query().Get("query"), "Из Тьмы") {
				return r2Response(200, "{\"results\":[{\"id\":42,\"title\":\"Из Тьмы\",\"original_title\":\"Iz Tmy\",\"release_date\":\"2010-01-01\"}]}")
			}
		case "/3/movie/42":
			return r2Response(200, stage26Movie(42, "Opaque Typed Title", 2010, 96, "[]", movieExtra("100")))
		}
		return r2Response(200, r2Empty)
	})
	const file = "Iz.Tmy.2O16.D.mkv"
	info, reason, err := c.RecognizeFromParsed(t.Context(), ParseFilename(file), file)
	if err != nil {
		t.Fatal(err)
	}
	if info != nil && !info.NeedsReview {
		t.Fatalf("Search-only cleaned basename selected despite opaque typed title and distant Details year: id=%d reason=%q calls=%v", info.TMDBID, reason, *calls)
	}
}

func permutations675(ids []int) [][]int {
	if len(ids) == 0 {
		return [][]int{{}}
	}
	var permutations [][]int
	for i, id := range ids {
		for _, tail := range permutations675(slices.Delete(slices.Clone(ids), i, i+1)) {
			permutations = append(permutations, append([]int{id}, tail...))
		}
	}
	return permutations
}

func typedDetailsOrder675(calls []string) []int {
	var order []int
	for _, call := range calls {
		if path, _, _ := strings.Cut(call, "?"); strings.HasPrefix(path, "/movie/") {
			if id, err := strconv.Atoi(strings.TrimPrefix(path, "/movie/")); err == nil {
				order = append(order, id)
			}
		}
	}
	return order
}

func TestStage675RegressionHypothesisBudget(t *testing.T) {
	const file = "Independent.Name.2019.mkv"
	const hypothesis = "Dom kontsa vremyon"
	for _, postAI := range []bool{false, true} {
		for _, tc := range []struct {
			name, leaderVotes, otherVotes, outsideVotes string
			want                                        int
		}{
			{"dominant", "900", "20", "3", 42},
			{"unknown", "900", "20", "", 0},
			{"near", "29", "20", "18", 0},
			{"equal", "20", "20", "20", 0},
		} {
			t.Run(fmt.Sprintf("post_ai=%t/%s", postAI, tc.name), func(t *testing.T) {
				searchTitle := hypothesis
				if postAI {
					searchTitle = "Дом конца времён"
				}
				c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
					switch req.URL.Path {
					case "/3/search/movie":
						if req.URL.Query().Get("query") == searchTitle {
							rows := []string{
								searchRow(43, searchTitle, 2019, 0, tc.otherVotes),
								searchRow(41, searchTitle, 2019, 0, tc.otherVotes),
								searchRow(44, searchTitle, 2019, 0, tc.outsideVotes),
								searchRow(42, searchTitle, 2019, 0, tc.leaderVotes),
							}
							return r2Response(200, `{"results":[`+strings.Join(rows, ",")+`]}`)
						}
					case "/3/movie/41", "/3/movie/42", "/3/movie/43":
						id := mustAtoi(filepath.Base(req.URL.Path))
						votes := tc.otherVotes
						if id == 42 {
							votes = tc.leaderVotes
						}
						extra := strings.Replace(movieExtra(votes), `"titles":[]`, `"titles":[{"title":"Independent Name"}]`, 1)
						return r2Response(200, stage26Movie(id, searchTitle, 2019, 95, "[]", extra))
					}
					return r2Response(200, r2Empty)
				})
				lookup := c.NewFileRecognition(t.Context(), ParseFilename(file), file)
				info, _, reason, err := lookup.VerifyHypothesis(t.Context(), "", hypothesis, 2019)
				if err != nil || tc.want == 0 && info != nil ||
					tc.want != 0 && (info == nil || info.TMDBID != tc.want || info.NeedsReview) {
					t.Fatalf("result=%+v reason=%q err=%v calls=%v", info, reason, err, *calls)
				}
				wantOrder := []int{42, 41, 43}
				if tc.name == "equal" {
					wantOrder = []int{41, 42, 43}
				}
				if got := typedDetailsOrder675(*calls); !slices.Equal(got, wantOrder) {
					t.Fatalf("Details order = %v, want %v", got, wantOrder)
				}
			})
		}
	}
}

func TestStage675RegressionOCRTranslation(t *testing.T) {
	const file = "Iz.Tmy.2O16.D.mkv"
	c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/movie":
			if strings.EqualFold(req.URL.Query().Get("query"), "Из Тьмы") {
				return r2Response(200, `{"results":[{"id":312831,"title":"Из Тьмы","original_title":"From the Dark","release_date":"2015-01-01","vote_count":717}]}`)
			}
		case "/3/movie/312831":
			extra := strings.Replace(movieExtra("717"), `"translations":[]`, `"translations":[{"iso_639_1":"ru","iso_3166_1":"RU","data":{"title":"Из Тьмы"}}]`, 1)
			return r2Response(200, stage26Movie(312831, "From the Dark", 2015, 91, "[]", extra))
		}
		return r2Response(200, r2Empty)
	})
	lookup := c.NewFileRecognition(t.Context(), ParseFilename(file), file)
	info, _, err := lookup.Lookup()
	p := lookup.candidates[recognitionID{MediaTypeMovie, 312831}]
	if err != nil || info == nil || info.TMDBID != 312831 || p.proof.source != "reverse_transliteration:translation" ||
		p.proof.class != titleExact || !p.proof.transformed || p.proof.score != 1 ||
		!slices.Equal(typedDetailsOrder675(*calls), []int{312831}) {
		t.Fatalf("translation did not independently verify the movie: info=%+v candidate=%+v err=%v calls=%v", info, p, err, *calls)
	}
}

func TestStage675RegressionPriorityJSONL(t *testing.T) {
	dir := t.TempDir()
	previous := slog.Default()
	utils.InitLogger(dir, utils.BuildMetadata{Mode: "offline_test"})
	utils.SetLogLevel("DEBUG")
	t.Cleanup(func() {
		utils.CloseLogger()
		utils.SetLogLevel("INFO")
		slog.SetDefault(previous)
	})
	c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/movie":
			return r2Response(200, `{"results":[
				{"id":41,"title":"Independent Name","original_title":"C:/Private/title","release_date":"2019-01-01","vote_count":3},
				{"id":42,"title":"Independent Name","original_title":"Actual Original Title","release_date":"2019-01-01","vote_count":900},
				{"id":43,"title":"Independent Name","original_title":"Third Original","release_date":"2019-01-01","vote_count":3}]}`)
		case "/3/movie/41", "/3/movie/42", "/3/movie/43":
			return r2Response(200, stage26Movie(mustAtoi(filepath.Base(req.URL.Path)), "Independent Name", 2019, 95, "[]", movieExtra("900")))
		}
		return r2Response(200, r2Empty)
	})
	const file = "Independent.Name.2019.mkv"
	info, _, err := c.RecognizeFromParsed(t.Context(), ParseFilename(file), file)
	if err != nil || info != nil {
		t.Fatalf("equal typed Details should stay unresolved: %+v, %v", info, err)
	}
	utils.CloseLogger()
	log, err := os.ReadFile(filepath.Join(dir, "app.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(log, []byte("C:/Private/title")) {
		t.Fatal("original title leaked before redaction")
	}
	var checkedPriority, checkedOriginal, checkedRedaction bool
	for _, line := range bytes.Split(bytes.TrimSpace(log), []byte("\n")) {
		dec := json.NewDecoder(bytes.NewReader(line))
		assertUniqueKeys675(t, dec)
		if _, err := dec.Token(); err != io.EOF {
			t.Fatalf("unexpected trailing JSON: %v", err)
		}
		var event struct {
			Message    string              `json:"msg"`
			ID         int                 `json:"tmdb_id"`
			Original   string              `json:"original_title"`
			Candidates []candidatePriority `json:"candidates"`
		}
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		switch event.Message {
		case "recognition_search_candidate":
			checkedOriginal = checkedOriginal || event.ID == 42 && event.Original == "Actual Original Title"
			checkedRedaction = checkedRedaction || event.ID == 41 && event.Original == "[redacted]"
		case "recognition_candidate_priority":
			if len(event.Candidates) != 3 {
				continue
			}
			for i, want := range []struct {
				identity string
				votes    int
				reason   string
			}{{"movie:42", 900, "first_in_order"}, {"movie:41", 3, "vote_count_priority"}, {"movie:43", 3, "equal_evidence"}} {
				p := event.Candidates[i]
				if p.Identity != want.identity || p.Votes == nil || *p.Votes != want.votes ||
					p.VoteSource != "search" || p.Priority != want.reason || p.DetailsOrder != i+1 {
					t.Fatalf("priority row %d has wrong snapshot: %+v", i, p)
				}
			}
			checkedPriority = true
		}
	}
	if !checkedPriority || !checkedOriginal || !checkedRedaction {
		t.Fatalf("diagnostic coverage: priority=%v original=%v redaction=%v", checkedPriority, checkedOriginal, checkedRedaction)
	}
}

func assertUniqueKeys675(t *testing.T, dec *json.Decoder) {
	t.Helper()
	token, err := dec.Token()
	if err != nil {
		t.Fatal(err)
	}
	switch token {
	case json.Delim('{'):
		keys := make(map[any]bool)
		for dec.More() {
			key, err := dec.Token()
			if err != nil || keys[key] {
				t.Fatalf("duplicate or invalid JSON key %v: %v", key, err)
			}
			keys[key] = true
			assertUniqueKeys675(t, dec)
		}
	case json.Delim('['):
		for dec.More() {
			assertUniqueKeys675(t, dec)
		}
	default:
		return
	}
	if _, err := dec.Token(); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyProposalsStandaloneFallbackForNewProposeCandidate(t *testing.T) {
	const file = "Осінній.вітер.2022.mkv"
	var standaloneTranslations, standaloneAliases int
	c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/movie":
			if req.URL.Query().Get("query") == "Autumn Wind" {
				return r2Response(200, `{"results":[{"id":8801,"title":"Autumn Wind","original_title":"Autumn Wind","release_date":"2022-05-01","vote_count":500}]}`)
			}
			return r2Response(200, r2Empty)
		case "/3/movie/8801":
			// Valid embedded alternative_titles (empty), but invalid embedded translations ("corrupt").
			return r2Response(200, `{"id":8801,"title":"Autumn Wind","original_title":"Autumn Wind","original_language":"en","release_date":"2022-05-01","runtime":105,"overview":"Український опис фільму.","vote_count":500,"production_countries":[{"iso_3166_1":"US"}],"alternative_titles":{"id":8801,"titles":[]},"translations":"corrupt","credits":{"id":8801,"cast":[]}}`)
		case "/3/movie/8801/alternative_titles":
			standaloneAliases++
			return r2Response(200, `{"id":8801,"titles":[]}`)
		case "/3/movie/8801/translations":
			standaloneTranslations++
			return r2Response(200, `{"id":8801,"translations":[{"iso_639_1":"uk","iso_3166_1":"UA","data":{"title":"Осінній вітер","overview":"Український опис фільму."}}]}`)
		case "/3/movie/8801/credits":
			return r2Response(200, `{"id":8801,"cast":[]}`)
		default:
			return r2Response(200, r2Empty)
		}
	})

	lookup := c.NewFileRecognition(t.Context(), ParseFilename(file), file)
	if info, _, err := lookup.Lookup(); err != nil || info != nil {
		t.Fatalf("expected clean primary miss, got info=%+v err=%v", info, err)
	}
	info, _, reason, err := lookup.VerifyHypothesis(t.Context(), "", "Autumn Wind", 2022)
	if err != nil {
		t.Fatalf("VerifyHypothesis failed: %v", err)
	}
	if info == nil || info.TMDBID != 8801 || info.MediaType != MediaTypeMovie {
		t.Fatalf("expected verified movie:8801, got info=%+v reason=%q", info, reason)
	}
	if standaloneTranslations != 1 {
		t.Fatalf("standalone translations calls = %d, want 1", standaloneTranslations)
	}
	if standaloneAliases != 0 {
		t.Fatalf("valid embedded alternative_titles must not trigger standalone call, got %d", standaloneAliases)
	}
}
