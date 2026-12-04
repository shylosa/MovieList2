package tmdb

import (
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestFinalizationVoteCountAgainstEquivalentMovies(t *testing.T) {
	for _, tc := range []struct {
		name   string
		counts []string
		want   int
		other  string
	}{
		{"dominant", []string{"5000", "5"}, 524251, ""},
		{"known zero", []string{"1000", "0"}, 524251, ""},
		{"three dominant", []string{"1000", "30", "100"}, 524251, ""},
		{"third too close", []string{"1000", "30", "101"}, 0, ""},
		{"ratio too small", []string{"500", "200"}, 0, ""},
		{"absolute count too small", []string{"10", "1"}, 0, ""},
		{"all zero", []string{"0", "0"}, 0, ""},
		{"missing", []string{"1000", ""}, 0, ""},
		{"both missing", []string{"", ""}, 0, ""},
		{"null", []string{"1000", "null"}, 0, ""},
		{"outside details budget", []string{"1000", "30", "15", "10"}, 0, ""},
		{"wrong title with more votes", []string{"5", "5000"}, 524251, "title"},
		{"search-only title with more votes", []string{"5", "5000"}, 0, "search-only title"},
		{"wrong year with more votes", []string{"5", "5000"}, 524251, "year"},
		{"wrong type with more votes", []string{"5", "5000"}, 524251, "type"},
		{"short with more votes", []string{"5", "5000"}, 524251, "short"},
		{"blocked title outside statistics", []string{"5000", "5"}, 0, "blocked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, reverse := range []bool{false, true} {
				ids := []int{524251, 583584, 424243, 424244}[:len(tc.counts)]
				var rows []string
				details := make(map[int]string)
				for i, id := range ids {
					title, mediaType, year, runtime, countries := "I See You", "movie", 2019, 96, "[]"
					if i == 1 {
						runtime = 78
						switch tc.other {
						case "title", "search-only title":
							title = "Another Work"
						case "type":
							mediaType = "tv"
						case "year":
							year = 2004
						case "short":
							runtime = 15
						case "blocked":
							countries = `[{"iso_3166_1":"RU"}]`
						}
					}
					searchTitle := title
					if tc.other == "search-only title" {
						searchTitle = "I See You"
					}
					// Search rows carry no vote_count here: the Details value is
					// the only vote source, so a missing/null Details value stays
					// unknown and blocks the statistical selection.
					rows = append(rows, fmt.Sprintf(`{"id":%d,"media_type":%q,"title":%q,"release_date":"%d-01-01"}`, id, mediaType, searchTitle, year))
					extra := `,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}`
					if tc.counts[i] != "" {
						extra += `,"vote_count":` + tc.counts[i]
					}
					details[id] = stage26Movie(id, title, year, runtime, countries, extra)
				}
				if reverse {
					slices.Reverse(rows)
				}
				c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
					switch req.URL.Path {
					case "/3/search/movie":
						return r2Response(200, `{"results":[`+strings.Join(rows, ",")+`]}`)
					case "/3/search/tv":
						return r2Response(200, r2Empty)
					}
					id, _ := strconv.Atoi(filepath.Base(req.URL.Path))
					if body, ok := details[id]; ok {
						return r2Response(200, body)
					}
					t.Fatalf("vote_count added an unexpected request: %s", req.URL.Path)
					return nil, nil
				})
				const file = "I.See.You.2019.mkv"
				info, reason, err := c.RecognizeFromParsed(t.Context(), ParseFilename(file), file)
				got := 0
				if info != nil {
					got = info.TMDBID
				}
				if err != nil || got != tc.want || info != nil && info.NeedsReview ||
					(tc.other == "blocked") != (reason == AutomaticCountryRejection) ||
					c.RequestMetrics().DetailsCalls > recognitionCandidateLimit {
					t.Fatalf("reversed=%v result=%+v reason=%q err=%v calls=%v", reverse, info, reason, err, *calls)
				}
			}
		})
	}
}

func TestFinalizationVoteFieldAndManualRanking(t *testing.T) {
	for _, tc := range []struct{ body, state string }{
		{`{}`, ""}, {`{"vote_count":null}`, "null"}, {`{"vote_count":0}`, "known"},
		{`{"vote_count":92233720368547758070}`, "invalid"},
	} {
		var row tmdbSearchResult
		var details tmdbMovieDetails
		if err := json.Unmarshal([]byte(tc.body), &row); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(tc.body), &details); err != nil {
			t.Fatal(err)
		}
		if row.VoteCount.state != tc.state || details.VoteCount.state != tc.state {
			t.Fatalf("wrong vote_count state for %s", tc.body)
		}
	}
	movie := func(i, n int, exact bool) TMDBCandidate {
		return TMDBCandidate{TMDBID: i, MediaType: MediaTypeMovie, Exact: exact, Year: 2019,
			votes: voteCount{n: n, state: "known"}, Popularity: float64(10 - i)}
	}
	ranked := RankManualCandidates([]TMDBCandidate{movie(1, 5, true), movie(2, 500, true), movie(3, 9000, false)}, 2019)
	if ranked[0].TMDBID != 2 || ranked[1].TMDBID != 1 || ranked[2].TMDBID != 3 {
		t.Fatalf("incorrect manual order: %+v", ranked)
	}
}

func TestFinalizationAISelectDoesNotOverrideVerifiedVoteDominance(t *testing.T) {
	c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/movie":
			return r2Response(200, `{"results":[{"id":583584,"title":"I See You","release_date":"2019-01-01"},{"id":524251,"title":"I See You","release_date":"2019-01-01"}]}`)
		case "/3/movie/524251":
			return r2Response(200, stage26Movie(524251, "I See You", 2019, 96, "[]",
				`,"vote_count":5000,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}`))
		case "/3/movie/583584":
			return r2Response(200, stage26Movie(583584, "Different Regional Title", 2019, 78, "[]",
				`,"vote_count":5,"translations":{"translations":[]},"credits":{"cast":[]}`))
		case "/3/movie/583584/alternative_titles":
			return r2Response(200, `{"id":583584,"titles":[{"title":"I See You"}]}`)
		default:
			t.Fatalf("unexpected request: %s", req.URL.Path)
			return nil, nil
		}
	})
	const file = "I.See.You.2019.mkv"
	lookup := c.NewFileRecognition(t.Context(), ParseFilename(file), file)
	if info, reason, err := lookup.Lookup(); info != nil || reason != "" || err != nil {
		t.Fatalf("expected initial ambiguity: %+v, %q, %v", info, reason, err)
	}
	initialDetails := c.RequestMetrics().DetailsCalls
	info, hint, reason, err := lookup.VerifyHypothesis(t.Context(), "movie:583584", "", 0)
	if info == nil || info.TMDBID != 524251 || info.NeedsReview || hint.TMDBID != 0 || reason != "" || err != nil ||
		initialDetails != c.RequestMetrics().DetailsCalls {
		t.Fatalf("result=%+v hint=%+v reason=%q error=%v calls=%v", info, hint, reason, err, *calls)
	}
}
