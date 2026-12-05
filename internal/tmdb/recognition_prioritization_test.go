package tmdb

import (
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
)

func TestPrioritizationVoteMergeSemantics(t *testing.T) {
	p := &recognitionCandidate{key: recognitionID{MediaTypeMovie, 1}}
	p.mergeVote(voteCount{n: 50, state: "known"}, "search", t.Context())
	if p.votes.n != 50 || p.voteSource != "search" {
		t.Fatalf("known search vote not stored: %+v", p.votes)
	}
	// missing / null / invalid never erase a known value.
	for _, v := range []voteCount{{state: "missing"}, {state: "null"}, {state: "invalid"}} {
		p.mergeVote(v, "search", t.Context())
		if p.votes.n != 50 || p.votes.state != "known" {
			t.Fatalf("state %q overwrote known value: %+v", v.state, p.votes)
		}
	}
	// A known Search value refreshes an earlier known Search value.
	p.mergeVote(voteCount{n: 80, state: "known"}, "search", t.Context())
	if p.votes.n != 80 || p.voteSource != "search" {
		t.Fatalf("known search vote not refreshed: %+v", p.votes)
	}
	// Details are the priority source once they arrive.
	p.mergeVote(voteCount{n: 120, state: "known"}, "details", t.Context())
	if p.votes.n != 120 || p.voteSource != "details" {
		t.Fatalf("details vote must win: %+v", p.votes)
	}
	// A later Search row must not downgrade a Details value.
	p.mergeVote(voteCount{n: 5, state: "known"}, "search", t.Context())
	if p.votes.n != 120 || p.voteSource != "details" {
		t.Fatalf("search vote overwrote details: %+v", p.votes)
	}
	// Known zero is a real value, distinct from null.
	q := &recognitionCandidate{key: recognitionID{MediaTypeMovie, 2}}
	q.mergeVote(voteCount{n: 0, state: "known"}, "search", t.Context())
	if q.votes.state != "known" || q.votes.n != 0 {
		t.Fatalf("known zero lost: %+v", q.votes)
	}
	q.mergeVote(voteCount{state: "null"}, "search", t.Context())
	if q.votes.state != "known" || q.votes.n != 0 {
		t.Fatalf("null overwrote known zero: %+v", q.votes)
	}
	for _, state := range []string{"", "null", "invalid"} {
		q := &recognitionCandidate{}
		q.mergeVote(voteCount{state: state}, "details", t.Context())
		q.mergeVote(voteCount{n: 5, state: "known"}, "search", t.Context())
		if q.votes.state != "known" || q.votes.n != 5 || q.voteSource != "search" {
			t.Fatalf("observed Details %q prevented known Search votes: %+v", state, q.votes)
		}
	}
}

func TestPrioritizationVoteCompareAndDominance(t *testing.T) {
	known := func(n int) voteCount { return voteCount{n: n, state: "known"} }
	if compareVotesDesc(known(10), known(20)) <= 0 || compareVotesDesc(known(20), known(10)) >= 0 {
		t.Fatal("higher known vote must sort first")
	}
	if compareVotesDesc(known(0), voteCount{state: "null"}) >= 0 {
		t.Fatal("known zero outranks unknown")
	}
	if compareVotesDesc(voteCount{state: "null"}, voteCount{state: "missing"}) != 0 {
		t.Fatal("unknown states are equivalent")
	}
	if !voteDominates(known(100), known(10)) || voteDominates(known(100), known(11)) ||
		!voteDominates(known(1761), known(0)) || voteDominates(known(99), known(1)) ||
		voteDominates(known(1000), voteCount{state: "null"}) ||
		!voteDominates(known(math.MaxInt), known(math.MaxInt/10)) ||
		materialVoteConflict(math.MaxInt, math.MaxInt-1) {
		t.Fatal("voteDominates boundaries are wrong")
	}
}

// searchRow builds one typed Search result with an explicit vote_count.
func searchRow(id int, title string, year, votes int, voteRaw string) string {
	row := fmt.Sprintf(`{"id":%d,"title":%q,"original_title":%q,"release_date":"%d-01-01"`, id, title, title, year)
	if voteRaw != "" {
		row += `,"vote_count":` + voteRaw
	}
	return row + "}"
}

func movieExtra(votes string) string {
	extra := `,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}`
	if votes != "" {
		extra += `,"vote_count":` + votes
	}
	return extra
}

// TestPrioritizationUnverifiedCompetitorPolicy replays the I See You shape:
// a typed-verified dominant leader, one verified weak competitor and one
// unverified exact competitor whose Search vote_count is controlled.
func TestPrioritizationUnverifiedCompetitorPolicy(t *testing.T) {
	for _, tc := range []struct {
		name        string
		unverified  string // raw vote_count of movie:881118 in Search
		wantID      int
		wantDetails int
	}{
		{"known low vote does not block", "5", 524251, 3},
		{"known zero does not block", "0", 524251, 3},
		{"missing vote blocks", "", 0, 3},
		{"null vote blocks", "null", 0, 3},
		{"competitive vote blocks", "500", 0, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []string{
				searchRow(524251, "I See You", 2019, 0, "1761"),
				searchRow(583584, "I See You", 2019, 0, "17"),
				searchRow(849284, "I See You", 2019, 0, "100"),
				searchRow(881118, "I See You", 2019, 0, tc.unverified),
			}
			details := map[int]string{
				524251: stage26Movie(524251, "I See You", 2019, 96, "[]", movieExtra("1761")),
				583584: stage26Movie(583584, "I See You", 2019, 78, "[]", movieExtra("17")),
				849284: stage26Movie(849284, "I See You", 2019, 9, "[]", movieExtra("100")),
				881118: stage26Movie(881118, "I See You", 2019, 90, "[]", movieExtra(tc.unverified)),
			}
			c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/movie":
					return r2Response(200, `{"results":[`+strings.Join(rows, ",")+`]}`)
				case "/3/search/tv":
					return r2Response(200, r2Empty)
				}
				id, _ := strconv.Atoi(strings.TrimPrefix(req.URL.Path, "/3/movie/"))
				if body, ok := details[id]; ok && strings.HasPrefix(req.URL.Path, "/3/movie/") {
					return r2Response(200, body)
				}
				t.Fatalf("unexpected request: %s", req.URL.Path)
				return nil, nil
			})
			const file = "I.See.You.2019.mkv"
			info, reason, err := c.RecognizeFromParsed(t.Context(), ParseFilename(file), file)
			got := 0
			if info != nil {
				got = info.TMDBID
			}
			if err != nil || got != tc.wantID || info != nil && info.NeedsReview || reason != "" {
				t.Fatalf("result=%+v reason=%q err=%v calls=%v", info, reason, err, *calls)
			}
			if c.RequestMetrics().DetailsCalls > recognitionCandidateLimit {
				t.Fatalf("details budget exceeded: %d", c.RequestMetrics().DetailsCalls)
			}
			if tc.wantID != 0 && c.RequestMetrics().DetailsCalls != int64(tc.wantDetails) {
				t.Fatalf("details calls = %d, want %d", c.RequestMetrics().DetailsCalls, tc.wantDetails)
			}
			// The dominant leader must receive its Details before the weak ones.
			if tc.wantID != 0 {
				first := -1
				for i, call := range *calls {
					if strings.Contains(call, "/movie/524251?") {
						first = i
						break
					}
				}
				for _, call := range *calls {
					if strings.Contains(call, "/movie/583584?") && first >= 0 {
						for j, c2 := range *calls {
							if strings.Contains(c2, "/movie/583584?") && j < first {
								t.Fatalf("leader Details not prioritized: %v", *calls)
							}
						}
					}
				}
			}
		})
	}
}

// TestPrioritizationUnknownRuntimeCompetitor replays the Spaceman shape: a
// verified competitor with unknown runtime (0) and zero votes must not block
// the statistical leader.
func TestPrioritizationUnknownRuntimeCompetitor(t *testing.T) {
	rows := []string{
		searchRow(636706, "Spaceman", 2024, 0, "1150"),
		searchRow(1323140, "Spaceman", 2024, 0, "0"),
	}
	details := map[int]string{
		636706:  stage26Movie(636706, "Spaceman", 2024, 108, "[]", movieExtra("1150")),
		1323140: stage26Movie(1323140, "Spaceman", 2024, 0, "[]", movieExtra("0")),
	}
	c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/movie":
			return r2Response(200, `{"results":[`+strings.Join(rows, ",")+`]}`)
		case "/3/search/tv":
			return r2Response(200, r2Empty)
		}
		id, _ := strconv.Atoi(strings.TrimPrefix(req.URL.Path, "/3/movie/"))
		if body, ok := details[id]; ok && strings.HasPrefix(req.URL.Path, "/3/movie/") {
			return r2Response(200, body)
		}
		t.Fatalf("unexpected request: %s", req.URL.Path)
		return nil, nil
	})
	const file = "Spaceman.2024.mkv"
	info, reason, err := c.RecognizeFromParsed(t.Context(), ParseFilename(file), file)
	if err != nil || info == nil || info.TMDBID != 636706 || info.NeedsReview || reason != "" {
		t.Fatalf("result=%+v reason=%q err=%v calls=%v", info, reason, err, *calls)
	}
}

// TestPrioritizationPartialAIHypothesis replays Dom konca vremjon: the AI
// title is only a partial discovery hypothesis, and the typed candidate with
// sufficient independent filename evidence must not be rejected for it.
func TestPrioritizationPartialAIHypothesis(t *testing.T) {
	const form = "Дом конца времён"
	c, calls := r2Fixture(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/movie":
			switch strings.ToLower(req.URL.Query().Get("query")) {
			case "the end of time":
				return r2Response(200, `{"results":[{"id":207686,"title":"The House at the End of Time","original_title":"The House at the End of Time","release_date":"2013-01-01","vote_count":900}]}`)
			default:
				return r2Response(200, r2Empty)
			}
		case "/3/search/tv":
			return r2Response(200, r2Empty)
		case "/3/movie/207686":
			return r2Response(200, stage26Movie(207686, "The House at the End of Time", 2013, 101, "[]",
				fmt.Sprintf(`,"vote_count":900,"alternative_titles":{"titles":[{"title":%q}]},"translations":{"translations":[]},"credits":{"cast":[]}`, form)))
		}
		t.Fatalf("unexpected request: %s", req.URL.Path)
		return nil, nil
	})
	const file = "Dom.konca.vremjon.2013.mkv"
	lookup := c.NewFileRecognition(t.Context(), ParseFilename(file), file)
	if info, reason, err := lookup.Lookup(); info != nil || err != nil {
		t.Fatalf("expected pre-AI miss: %+v %q %v", info, reason, err)
	}
	info, hint, reason, err := lookup.VerifyHypothesis(t.Context(), "", "The End of Time", 2013)
	if err != nil || info == nil || info.TMDBID != 207686 || info.NeedsReview || hint.TMDBID != 0 || reason != "" {
		t.Fatalf("result=%+v hint=%+v reason=%q err=%v calls=%v", info, hint, reason, err, *calls)
	}
}

// TestPrioritizationAIEvidenceIncludesVotes checks that the AI context carries
// the known vote_count as optional extra information.
func TestPrioritizationAIEvidenceIncludesVotes(t *testing.T) {
	rows := []string{
		searchRow(524251, "I See You", 2019, 0, "1761"),
		searchRow(583584, "I See You", 2019, 0, ""),
	}
	c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Path {
		case "/3/search/movie":
			return r2Response(200, `{"results":[`+strings.Join(rows, ",")+`]}`)
		case "/3/search/tv":
			return r2Response(200, r2Empty)
		case "/3/movie/524251":
			return r2Response(200, stage26Movie(524251, "I See You", 2019, 96, "[]", movieExtra("1761")))
		case "/3/movie/583584":
			return r2Response(200, stage26Movie(583584, "I See You", 2019, 78, "[]", movieExtra("")))
		}
		t.Fatalf("unexpected request: %s", req.URL.Path)
		return nil, nil
	})
	const file = "I.See.You.2019.mkv"
	lookup := c.NewFileRecognition(t.Context(), ParseFilename(file), file)
	if _, _, err := lookup.Lookup(); err != nil {
		t.Fatal(err)
	}
	evidence := lookup.Evidence()
	byID := make(map[string]RecognitionOption, len(evidence.Candidates))
	for _, option := range evidence.Candidates {
		byID[option.Identity] = option
	}
	if len(evidence.Candidates) > recognitionCandidateLimit {
		t.Fatalf("AI context exceeds the candidate limit: %d", len(evidence.Candidates))
	}
	leader, ok := byID["movie:524251"]
	if !ok || leader.VoteCount == nil || *leader.VoteCount != 1761 {
		t.Fatalf("leader vote_count missing from AI context: %+v", evidence.Candidates)
	}
	if other := byID["movie:583584"]; other.VoteCount != nil {
		t.Fatalf("unknown vote_count must stay absent: %+v", other)
	}
}
