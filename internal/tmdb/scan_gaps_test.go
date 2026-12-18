package tmdb

import (
	"fmt"
	"net/http"
	"testing"
)

func TestBilingualRUENTitlesVerificationAndRecognition(t *testing.T) {
	splitCases := []struct {
		title     string
		wantFirst string
		wantSec   string
	}{
		{"Бладшот - Bloodshot", "Бладшот", "Bloodshot"},
		{"Бладшот / Bloodshot", "Бладшот", "Bloodshot"},
		{"Бладшот | Bloodshot", "Бладшот", "Bloodshot"},
		{"Грань будущего Edge of Tomorrow", "Грань будущего", "Edge of Tomorrow"},
		{"Тайлер Рейк-Операция по спасению Extraction", "Тайлер Рейк-Операция по спасению", "Extraction"},
		{"SuperАлиби Alibi com", "SuperАлиби", "Alibi com"},
		// Non-split surgical guards:
		{"Prorvatsya v NBA", "", ""},
		{"SuperАлиби", "", ""},
		{"Прорваться в NBA", "", ""},
		{"Форсаж X", "", ""},
		{"Рокки IV", "", ""},
		{"Пила 3D", "", ""},
		{"Сталинград IMAX", "", ""},
	}
	for _, tc := range splitCases {
		first, second := bilingualTitleParts(tc.title)
		if first != tc.wantFirst || second != tc.wantSec {
			t.Errorf("bilingualTitleParts(%q) = (%q, %q); want (%q, %q)", tc.title, first, second, tc.wantFirst, tc.wantSec)
		}
	}

	verifyPairs := []struct {
		query     string
		tmdbTitle string
	}{
		{"Бладшот - Bloodshot", "Bloodshot"},
		{"Бладшот - Bloodshot", "Бладшот"},
		{"Грань будущего Edge of Tomorrow", "Edge of Tomorrow"},
		{"Грань будущего Edge of Tomorrow", "Грань будущего"},
		{"Тайлер Рейк-Операция по спасению Extraction", "Extraction"},
		{"Тайлер Рейк-Операция по спасению Extraction", "Тайлер Рейк: Операция по спасению"},
		{"SuperАлиби Alibi com", "Alibi.com"},
	}
	for _, pair := range verifyPairs {
		if proof := matchTitle(pair.query, pair.tmdbTitle); proof.class != titleExact {
			t.Errorf("matchTitle(%q, %q) = %+v; want titleExact", pair.query, pair.tmdbTitle, proof)
		}
		if sim := TitleSimilarity(pair.query, pair.tmdbTitle); sim != 1 {
			t.Errorf("TitleSimilarity(%q, %q) = %v; want 1", pair.query, pair.tmdbTitle, sim)
		}
	}

	// End-to-end auto-recognition for all 4 scan bilingual examples (including
	// files without technical tags and stylized mixed-script "SuperАлиби").
	e2eCases := []struct {
		filename      string
		tmdbID        int
		year          int
		ukTitle       string
		originalTitle string
	}{
		{"Бладшот - Bloodshot (2020).mkv", 338762, 2020, "Бладшот", "Bloodshot"},
		{"Грань будущего Edge of Tomorrow (2014).mkv", 137113, 2014, "На межі майбутнього", "Edge of Tomorrow"},
		{"Тайлер.Рейк-Операция.по.спасению.Extraction.2020.WEB-DL.mkv", 545609, 2020, "Евакуація", "Extraction"},
		{"SuperАлиби Alibi com (2017).mkv", 413998, 2017, "СуперАлібі", "Alibi.com"},
	}
	for _, tc := range e2eCases {
		t.Run(tc.filename, func(t *testing.T) {
			c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/movie":
					q := req.URL.Query().Get("query")
					if matchTitle(q, tc.originalTitle).class == titleExact || matchTitle(q, tc.ukTitle).class == titleExact {
						return r2Response(200, fmt.Sprintf(
							`{"results":[{"id":%d,"title":%q,"original_title":%q,"release_date":"%d-03-01","vote_count":2500}]}`,
							tc.tmdbID, tc.ukTitle, tc.originalTitle, tc.year))
					}
					return r2Response(200, r2Empty)
				case fmt.Sprintf("/3/movie/%d", tc.tmdbID):
					return r2Response(200, fmt.Sprintf(
						`{"id":%d,"title":%q,"original_title":%q,"release_date":"%d-03-01","runtime":110,"overview":"Український опис фільму про події у місті.","production_countries":[{"iso_3166_1":"US"}],"vote_count":2500,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}}`,
						tc.tmdbID, tc.ukTitle, tc.originalTitle, tc.year))
				case fmt.Sprintf("/3/movie/%d/credits", tc.tmdbID):
					return r2Response(200, fmt.Sprintf(`{"id":%d,"cast":[]}`, tc.tmdbID))
				default:
					return r2Response(200, r2Empty)
				}
			})
			parsed := ParseFilename(tc.filename)
			info, unresolved, err := c.RecognizeFromParsed(t.Context(), parsed, tc.filename)
			if err != nil || info == nil || info.TMDBID != tc.tmdbID || info.NeedsReview || unresolved != "" {
				t.Fatalf("RecognizeFromParsed(%q) = (%+v, %q, %v); want ID=%d NeedsReview=false",
					tc.filename, info, unresolved, err, tc.tmdbID)
			}
		})
	}
}

func TestApostropheDroppedSimilarityAndRecognition(t *testing.T) {
	exactPairs := [][2]string{
		{"Hitman s Wife s Bodyguard", "Hitman's Wife's Bodyguard"},
		{"Hitmans Wifes Bodyguard", "Hitman's Wife's Bodyguard"},
		{"Dont Look Up", "Don't Look Up"},
		{"Don t Look Up", "Don't Look Up"},
		{"The Dead Dont Die", "The Dead Don't Die"},
		{"What To Expect When Youre Expecting", "What to Expect When You're Expecting"},
		{"Cant Buy Me Love", "Can't Buy Me Love"},
		{"Wont You Be My Neighbor", "Won't You Be My Neighbor?"},
		{"Its a Wonderful Life", "It's a Wonderful Life"},
		{"It s a Wonderful Life", "It's a Wonderful Life"},
	}
	for _, pair := range exactPairs {
		if proof := matchTitle(pair[0], pair[1]); proof.class != titleExact || proof.score != 1 {
			t.Errorf("matchTitle(%q, %q) = %+v; want titleExact/1.0", pair[0], pair[1], proof)
		}
		if sim := TitleSimilarity(pair[0], pair[1]); sim != 1 {
			t.Errorf("TitleSimilarity(%q, %q) = %v; want 1.0", pair[0], pair[1], sim)
		}
	}

	// Short-title and initialism collision guards must remain intact.
	distinctPairs := [][2]string{
		{"U.S.", "Us"},
		{"We'll", "Well"},
		{"She'll", "Shell"},
		{"He'll", "Hell"},
		{"I'll", "Ill"},
		{"We're", "Were"},
		{"I.D.", "Id"},
		{"Up", "Ip"},
	}
	for _, pair := range distinctPairs {
		if proof := matchTitle(pair[0], pair[1]); proof.class == titleExact {
			t.Errorf("matchTitle(%q, %q) falsely matched as exact (%q vs %q)",
				pair[0], pair[1], normalizeForCompare(pair[0]), normalizeForCompare(pair[1]))
		}
	}
	if got := TitleSimilarity("Up", "Ip"); got != 0 {
		t.Errorf("short title fuzzy guard relaxed: TitleSimilarity(\"Up\", \"Ip\") = %v; want 0", got)
	}
	if normalizeForCompare("Agents of S.H.I.E.L.D.") != "agents of s h i e l d" {
		t.Errorf("Agents of S.H.I.E.L.D. corrupted: %q", normalizeForCompare("Agents of S.H.I.E.L.D."))
	}

	// End-to-end verification: clean auto-accept without low_verification_score or unresolved.
	e2e := []struct {
		filename      string
		tmdbID        int
		year          int
		originalTitle string
	}{
		{"Hitman.s.Wife.s.Bodyguard.2021.1080p.WEB-DL.mkv", 522931, 2021, "Hitman's Wife's Bodyguard"},
		{"Dont.Look.Up.2021.1080p.WEB-DL.mkv", 646380, 2021, "Don't Look Up"},
		{"The.Dead.Dont.Die.2019.BDRip.mkv", 535581, 2019, "The Dead Don't Die"},
		{"What.To.Expect.When.Youre.Expecting.2012.BDRip.mkv", 72358, 2012, "What to Expect When You're Expecting"},
	}
	for _, tc := range e2e {
		t.Run(tc.filename, func(t *testing.T) {
			c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
				switch req.URL.Path {
				case "/3/search/movie":
					return r2Response(200, fmt.Sprintf(
						`{"results":[{"id":%d,"title":%q,"original_title":%q,"release_date":"%d-06-10","vote_count":3000}]}`,
						tc.tmdbID, tc.originalTitle, tc.originalTitle, tc.year))
				case fmt.Sprintf("/3/movie/%d", tc.tmdbID):
					return r2Response(200, stage26Movie(tc.tmdbID, tc.originalTitle, tc.year, 115, `[{"iso_3166_1":"US"}]`,
						`,"vote_count":3000,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}`))
				case fmt.Sprintf("/3/movie/%d/credits", tc.tmdbID):
					return r2Response(200, fmt.Sprintf(`{"id":%d,"cast":[]}`, tc.tmdbID))
				default:
					return r2Response(200, r2Empty)
				}
			})
			parsed := ParseFilename(tc.filename)
			info, unresolved, err := c.RecognizeFromParsed(t.Context(), parsed, tc.filename)
			if err != nil || info == nil || info.TMDBID != tc.tmdbID || info.NeedsReview || info.ReviewReason != "" || unresolved != "" {
				t.Fatalf("RecognizeFromParsed(%q) = (%+v, %q, %v); want clean exact auto-accept",
					tc.filename, info, unresolved, err)
			}
		})
	}
}

func TestBlockedCountryCompetitorSurgicalFixes(t *testing.T) {
	t.Run("Blondinka_2022_US_not_killed_by_2023_RU_namesake", func(t *testing.T) {
		const (
			usID = 301502  // Blonde (2022, US)
			ruID = 1108558 // Блондинка (2023, RU)
			file = "Blondinka.2022.WEB-DLRip.mkv"
		)
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				q := req.URL.Query()
				switch {
				case q.Get("query") == "Блондинка" && q.Get("language") == "uk-UA":
					// uk-UA search returns only the 2023 RU movie first.
					return r2Response(200, `{"results":[{"id":1108558,"title":"Блондинка","original_title":"Блондинка","release_date":"2023-06-01","vote_count":12}]}`)
				case q.Get("query") == "Блондинка" && q.Get("language") == "ru-RU":
					// ru-RU search returns both 2022 US and 2023 RU.
					return r2Response(200, `{"results":[
						{"id":1108558,"title":"Блондинка","original_title":"Блондинка","release_date":"2023-06-01","vote_count":12},
						{"id":301502,"title":"Блондинка","original_title":"Blonde","release_date":"2022-09-16","vote_count":1400}
					]}`)
				default:
					return r2Response(200, r2Empty)
				}
			case "/3/movie/1108558":
				return r2Response(200, stage26Movie(ruID, "Блондинка", 2023, 93, `[{"iso_3166_1":"RU"}]`,
					`,"vote_count":12,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}`))
			case "/3/movie/301502":
				return r2Response(200, `{"id":301502,"title":"Білявка","original_title":"Blonde","release_date":"2022-09-16","runtime":167,"overview":"Український опис біографічної драми.","production_countries":[{"iso_3166_1":"US"}],"vote_count":1400,"alternative_titles":{"titles":[]},"translations":{"translations":[{"iso_639_1":"ru","iso_3166_1":"RU","data":{"title":"Блондинка"}}]},"credits":{"cast":[]}}`)
			case "/3/movie/301502/credits":
				return r2Response(200, `{"id":301502,"cast":[]}`)
			default:
				return r2Response(200, r2Empty)
			}
		})

		info, unresolved, err := c.RecognizeFromParsed(t.Context(), ParseFilename(file), file)
		if err != nil || info == nil || info.TMDBID != usID || info.NeedsReview || unresolved != "" {
			t.Fatalf("Blondinka 2022 US was blocked by 2023 RU namesake: info=%+v unresolved=%q err=%v", info, unresolved, err)
		}
	})

	t.Run("different_year_RU_candidate_alone_does_not_block_AI_escalation", func(t *testing.T) {
		const file = "Blondinka.2022.WEB-DLRip.mkv"
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				if req.URL.Query().Get("query") == "Блондинка" {
					return r2Response(200, `{"results":[{"id":1108558,"title":"Блондинка","original_title":"Блондинка","release_date":"2023-06-01","vote_count":12}]}`)
				}
				if req.URL.Query().Get("query") == "Blonde" {
					return r2Response(200, `{"results":[{"id":301502,"title":"Білявка","original_title":"Blonde","release_date":"2022-09-16","vote_count":1400}]}`)
				}
				return r2Response(200, r2Empty)
			case "/3/movie/1108558":
				return r2Response(200, stage26Movie(1108558, "Блондинка", 2023, 93, `[{"iso_3166_1":"RU"}]`,
					`,"vote_count":12,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}`))
			case "/3/movie/301502":
				return r2Response(200, `{"id":301502,"title":"Білявка","original_title":"Blonde","release_date":"2022-09-16","runtime":167,"overview":"Український опис біографічної драми.","production_countries":[{"iso_3166_1":"US"}],"vote_count":1400,"alternative_titles":{"titles":[]},"translations":{"translations":[{"iso_639_1":"ru","iso_3166_1":"RU","data":{"title":"Блондинка"}}]},"credits":{"cast":[]}}`)
			case "/3/movie/301502/credits":
				return r2Response(200, `{"id":301502,"cast":[]}`)
			default:
				return r2Response(200, r2Empty)
			}
		})

		lookup := c.NewFileRecognition(t.Context(), ParseFilename(file), file)
		info, unresolved, err := lookup.Lookup()
		if err != nil || info != nil || unresolved != "" {
			t.Fatalf("expected clean AI-eligible miss (info=nil, unresolved=\"\"), got info=%+v unresolved=%q err=%v", info, unresolved, err)
		}
		aiInfo, _, reason, err := lookup.VerifyHypothesis(t.Context(), "", "Blonde", 2022)
		if err != nil || aiInfo == nil || aiInfo.TMDBID != 301502 {
			t.Fatalf("AI escalation failed to resolve Blonde 2022: info=%+v reason=%q err=%v", aiInfo, reason, err)
		}
	})

	t.Run("Zhenshchiny_year_zero_with_non_RU_and_RU_candidates_allows_AI_and_excludes_RU", func(t *testing.T) {
		const (
			su1966ID = 65101
			us2008ID = 13523
			ru2021ID = 910201
			file     = "Женщины.avi"
		)
		c, _ := r2Fixture(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Path {
			case "/3/search/movie":
				return r2Response(200, `{"results":[
					{"id":910201,"title":"Женщины","original_title":"Женщины","release_date":"2021-05-01","vote_count":4},
					{"id":65101,"title":"Женщины","original_title":"Женщины","release_date":"1966-03-07","vote_count":45},
					{"id":13523,"title":"Женщины","original_title":"The Women","release_date":"2008-09-12","vote_count":620}
				]}`)
			case "/3/movie/910201":
				return r2Response(200, stage26Movie(ru2021ID, "Женщины", 2021, 90, `[{"iso_3166_1":"RU"}]`,
					`,"vote_count":4,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}`))
			case "/3/movie/65101":
				return r2Response(200, stage26Movie(su1966ID, "Женщины", 1966, 98, `[{"iso_3166_1":"SU"}]`,
					`,"vote_count":45,"alternative_titles":{"titles":[]},"translations":{"translations":[]},"credits":{"cast":[]}`))
			case "/3/movie/13523":
				return r2Response(200, `{"id":13523,"title":"Жінки","original_title":"The Women","release_date":"2008-09-12","runtime":114,"overview":"Український опис фільму.","production_countries":[{"iso_3166_1":"US"}],"vote_count":620,"alternative_titles":{"titles":[]},"translations":{"translations":[{"iso_639_1":"ru","iso_3166_1":"RU","data":{"title":"Женщины"}}]},"credits":{"cast":[]}}`)
			case "/3/movie/65101/credits":
				return r2Response(200, `{"id":65101,"cast":[]}`)
			default:
				return r2Response(200, r2Empty)
			}
		})

		lookup := c.NewFileRecognition(t.Context(), ParseFilename(file), file)
		info, unresolved, err := lookup.Lookup()
		if err != nil {
			t.Fatalf("Lookup error: %v", err)
		}
		if info != nil && info.TMDBID == ru2021ID {
			t.Fatalf("RU film must never be auto-accepted: %+v", info)
		}
		if unresolved == AutomaticCountryRejection {
			t.Fatalf("year=0 with valid non-RU/pre-1992 candidates must not hard-terminate with %q", unresolved)
		}
		if info != nil || unresolved != "" {
			t.Fatalf("expected unresolved=\"\" for AI/ambiguity handling, got info=%+v unresolved=%q", info, unresolved)
		}

		// Evidence passed to AI must put the neutral US candidate ahead of SU and exclude the RU film.
		evidence := lookup.Evidence()
		var candidateIDs []string
		for _, opt := range evidence.Candidates {
			candidateIDs = append(candidateIDs, opt.Identity)
			if opt.Identity == "movie:910201" {
				t.Fatalf("blocked RU candidate leaked into AI evidence: %+v", evidence.Candidates)
			}
		}
		if len(candidateIDs) < 2 || candidateIDs[0] != "movie:13523" || candidateIDs[1] != "movie:65101" {
			t.Fatalf("expected US candidate before SU in AI evidence, got %v", candidateIDs)
		}

		// AI selecting the weaker 1966 SU candidate against the stronger 2008 US candidate must be rejected,
		// while selecting the 2008 US candidate succeeds with review and selecting the 2021 RU film stays blocked.
		rejectedSU, _, suReason, err := lookup.VerifyHypothesis(t.Context(), "movie:65101", "", 0)
		if err != nil || rejectedSU != nil || suReason != "b1_competitor_equal_or_stronger" {
			t.Fatalf("AI selection of weaker SU candidate must be rejected: info=%+v reason=%q err=%v", rejectedSU, suReason, err)
		}
		selectedUS, _, selReason, err := lookup.VerifyHypothesis(t.Context(), "movie:13523", "", 0)
		if err != nil || selectedUS == nil || selectedUS.TMDBID != us2008ID || !selectedUS.NeedsReview {
			t.Fatalf("AI selection of stronger US candidate failed: info=%+v reason=%q err=%v", selectedUS, selReason, err)
		}
		rejectedRU, _, ruReason, err := lookup.VerifyHypothesis(t.Context(), "movie:910201", "", 0)
		if err != nil || rejectedRU != nil || ruReason != AutomaticCountryRejection {
			t.Fatalf("RU film selection must still be rejected: info=%+v reason=%q err=%v", rejectedRU, ruReason, err)
		}
	})
}
