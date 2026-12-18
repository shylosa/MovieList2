package tmdb

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"movielist-app/internal/utils"
)

const recognitionCandidateLimit = 3

type recognitionID struct {
	kind MediaType
	id   int
}

type searchKey struct {
	kind          MediaType
	query, locale string
	year          int
}

type titleQuery struct {
	title  string
	source string
}

type titleEvidence struct {
	class                int
	score                float64
	title, source, query string
	transformed          bool
	match                string
}

const (
	titleNone = iota
	titleFuzzy
	titlePartial
	titleNear
	titleStrong
	titleTransliterated
	titleExact
	titleIMDb
)

var titleClasses = [...]string{"none", "fuzzy", "partial", "near", "strong", "transliterated_exact", "exact", "imdb"}

type recognitionCandidate struct {
	key               recognitionID
	ctx               context.Context
	display, original string
	observed          []observedTitle
	direct, proof     titleEvidence
	searchYear, year  int
	eligible          bool
	cyrillicPage      int

	movie                 *tmdbMovieDetails
	tv                    *tmdbTVDetails
	date                  string
	runtime, country      int
	aliases, translations titleSection
	appendResources       string
	rootUnavailable       bool
	checkedTitles         [2]bool
	votes                 voteCount
	voteSource            string
}

type observedTitle struct {
	title, source string
}

func (p recognitionCandidate) verified() bool { return p.movie != nil || p.tv != nil }

type fileRecognition struct {
	client              *Client
	ctx                 context.Context
	parsed              ParsedFile
	filename            string
	kind                MediaType
	targetYear          int
	queries             []titleQuery
	searched            map[searchKey][]*recognitionCandidate
	ukSearches          []searchKey
	candidates          map[recognitionID]*recognitionCandidate
	order               []*recognitionCandidate
	slots               int
	hadUnavailableRoot  bool
	dualTitle           bool
	yearRole            string
	preRecoveryObserved bool
	ruFallbackDone      bool
}

type recognitionDecision struct {
	winner             *recognitionCandidate
	review, unresolved string
	statistical        bool
}

// RecognizeFromParsed distinguishes a terminal unresolved result from a clean
// miss eligible for AI. All evidence belongs to this synchronous operation.
func (c *Client) RecognizeFromParsed(ctx context.Context, parsed ParsedFile, filename string) (*MovieInfo, string, error) {
	return c.NewFileRecognition(ctx, parsed, filename).Lookup()
}

type FileRecognition = fileRecognition

func (c *Client) NewFileRecognition(ctx context.Context, parsed ParsedFile, filename string) *FileRecognition {
	if parsed.ParentDir == "" {
		parsed.ParentDir = filepath.Base(filepath.Dir(filename))
	}
	parent := filepath.Dir(filename)
	if isSeasonFolder(filepath.Base(parent)) {
		parent = filepath.Dir(parent)
	}
	if reTMDB.MatchString(filepath.Base(parent)) &&
		isScanRootParent(filepath.Join(parent, filepath.Base(filename)), c.mediaRootForFile(filename)) {
		// A configured scan root describes a collection, even if its name has a marker.
		local := ParseFilename(filepath.Base(filename))
		parsed.TMDBID, parsed.TMDBType, parsed.ConflictingIDs = local.TMDBID, local.TMDBType, local.ConflictingIDs
		if local.IMDBID != "" {
			parsed.IMDBID = local.IMDBID
		}
	}
	parsed.StrictTV = parsed.StrictTV || isSeasonFolder(parsed.ParentDir)
	r := &fileRecognition{
		client: c, ctx: ctx, parsed: parsed, filename: filename,
		kind: parsed.MediaType, searched: make(map[searchKey][]*recognitionCandidate),
		candidates: make(map[recognitionID]*recognitionCandidate),
	}
	if r.kind != MediaTypeTV {
		r.kind = MediaTypeMovie
	}
	if parsed.StrictTV {
		r.kind = MediaTypeTV
	}
	if parsed.ExplicitType != "" {
		r.kind = parsed.ExplicitType
	}
	yearRole := "unknown"
	switch {
	case parsed.Year <= 0:
	case parsed.StrictTV:
		yearRole = "episode_or_file"
	case parsed.YearUncertain:
		yearRole = "uncertain"
	default:
		r.targetYear = parsed.Year
		yearRole = "release"
	}
	r.yearRole = yearRole
	return r
}

func (r *fileRecognition) Lookup() (*MovieInfo, string, error) {
	ctx, parsed := r.ctx, r.parsed
	if err := ctx.Err(); err != nil {
		logRecoverySkipped(ctx, "filename", "cancelled")
		return nil, "", err
	}
	utils.LoggerWithTrace(ctx).Info("filename_parsed", "filename", filepath.Base(r.filename), "clean_title", parsed.CleanTitle,
		"year", parsed.Year, "year_role", r.yearRole, "media_type", r.kind, "strict_type", parsed.StrictTV, "imdb_id", parsed.IMDBID)
	reason, reliability := "movie_default", "unknown"
	switch {
	case parsed.ExplicitType != "":
		reason, reliability = "user_type", "explicit"
	case parsed.StrictTV && isSeasonFolder(filepath.Base(filepath.Dir(r.filename))):
		reason, reliability = "season_folder", "strict"
	case parsed.StrictTV && parsed.UseParentTitle:
		reason, reliability = "grouped_episodes", "strict"
	case parsed.StrictTV:
		reason, reliability = "episode_or_season_marker", "strict"
	case r.kind == MediaTypeTV:
		reason, reliability = "parser_tv_hint", "hint"
	case normalizeForCompare(parsed.CleanTitle) != "" && !reOnlyDigits.MatchString(parsed.CleanTitle):
		reason, reliability = "parsed_movie_hint", "hint"
	}
	utils.LoggerWithTrace(ctx).Info("recognition_media_type", "media_type", r.kind, "type_reliability", reliability, "reason_code", reason,
		"marker", utils.DiagnosticText(reSeason.FindString(parsed.OriginalName)), "folder_title", utils.DiagnosticText(parsed.ParentDir))
	decision, err := r.recognize()
	if !r.preRecoveryObserved {
		skip := decision.unresolved
		switch {
		case ctx.Err() != nil:
			skip = "cancelled"
		case err != nil:
			skip = "primary_error"
		case parsed.IMDBID != "" || parsed.TMDBID > 0:
			skip = "explicit_identity"
		case decision.winner != nil && decision.review == "":
			skip = "primary_accepted"
		case r.dualTitle:
			skip = "bilingual_title_route"
		case skip == "":
			skip = "no_basename_route"
		default:
			skip = "primary_" + skip
		}
		logRecoverySkipped(ctx, "filename", skip)
	}
	if canceled := searchCancellation(ctx, err); canceled != nil {
		return nil, "", canceled
	}
	if err != nil {
		return nil, "", err
	}
	if decision.winner == nil {
		if decision.unresolved == "" && parsed.IMDBID != "" {
			decision.unresolved = "imdb_unresolved"
		}
		if decision.unresolved != "" {
			utils.LoggerWithTrace(ctx).Info("recognition_policy_unresolved", "reason_code", decision.unresolved)
		}
		return nil, decision.unresolved, nil
	}
	info, err := r.catalog(decision)
	return info, "", err
}

func (r *fileRecognition) recognize() (recognitionDecision, error) {
	if r.parsed.ConflictingIDs {
		return recognitionDecision{unresolved: "external_id_conflict"}, nil
	}
	var explicit *recognitionCandidate
	if r.parsed.TMDBID > 0 {
		kind := r.parsed.TMDBType
		if kind == "" {
			kind = r.kind
		}
		if r.parsed.StrictTV && kind != MediaTypeTV || r.parsed.ExplicitType != "" && kind != r.parsed.ExplicitType {
			return recognitionDecision{unresolved: "external_id_type_conflict"}, nil
		}
		explicit = &recognitionCandidate{key: recognitionID{kind, r.parsed.TMDBID}, ctx: r.ctx}
	}
	if r.parsed.IMDBID != "" {
		found, err := r.findIMDb()
		if err != nil {
			return recognitionDecision{}, err
		}
		if explicit != nil && (found == nil || explicit.key != found.key) {
			return recognitionDecision{unresolved: "external_id_conflict"}, nil
		}
		explicit = found
	}
	if explicit != nil {
		if err := r.verify(explicit, ""); err != nil {
			return recognitionDecision{}, err
		}
		source := "tmdb_marker"
		if r.parsed.IMDBID != "" {
			source = "imdb"
		}
		explicit.proof = titleEvidence{class: titleIMDb, score: 1, source: source}
		if explicit.country == countryBlocked {
			r.logDecision(explicit, AutomaticCountryRejection)
			return recognitionDecision{unresolved: AutomaticCountryRejection}, nil
		}
		return recognitionDecision{winner: explicit, review: recognitionReview(explicit, 0, false)}, nil
	}

	base := cleanReleaseTitle(r.parsed.CleanTitle, filepath.Base(r.filename))
	parent, parentYear := r.parentTitle()
	useParent := parent != "" && (r.parsed.UseParentTitle || r.parsed.StrictTV && reOnlyDigits.MatchString(base))
	query := correctMixedQuery(base)
	source := "basename"
	if query != base {
		source = "homoglyph"
	}
	var decision recognitionDecision
	if first, second := bilingualReleaseTitles(base, filepath.Base(r.filename)); first != "" && !useParent {
		return r.recognizeDualTitle(first, second)
	}
	if normalizeForCompare(base) != "" {
		r.addQuery(titleQuery{base, "basename"})
		if !useParent {
			if err := r.search(r.kind, titleQuery{query, source}, r.targetYear); err != nil {
				return decision, err
			}
			filtered := r.kind == MediaTypeMovie && r.targetYear > 0
			exactLimit := recognitionCandidateLimit
			if !filtered && len(r.ukSearches) > 0 {
				exactLimit--
			}
			if err := r.verifyCandidates(titleExact, exactLimit, filtered); err != nil {
				return decision, err
			}
			// An exact alias can settle a filtered Cyrillic search immediately.
			// Leave a slot available for a stronger ID on the unfiltered page.
			if filtered && utils.HasCyrillic(query) && !hasLatin(query) && r.slots == 0 {
				if err := r.verifyCandidates(titleNone, recognitionCandidateLimit-1, false); err != nil {
					return decision, err
				}
			}
			decision = r.choose()
			if filtered && (decision.winner == nil || decision.review != "" || decision.winner.year != r.targetYear) {
				if err := r.search(r.kind, titleQuery{query, source}, 0); err != nil {
					return decision, err
				}
				if err := r.verifyCandidates(titleExact, recognitionCandidateLimit, false); err != nil {
					return decision, err
				}
				decision = r.choose()
			}
			if r.terminalUnresolved(decision) || decision.winner != nil && decision.review == "" {
				return decision, nil
			}
			var err error
			decision, err = r.recoverTitle(decision)
			if err != nil || r.terminalUnresolved(decision) || decision.winner != nil && decision.review == "" {
				return decision, err
			}
		}
	}

	if parent != "" {
		folderSource := "folder_context"
		if normalizeForCompare(base) == "" || useParent {
			folderSource = "folder"
		}
		if r.targetYear == 0 && r.parsed.Year == 0 && r.kind == MediaTypeMovie && folderSource == "folder" {
			r.targetYear = parentYear
		}
		if err := r.search(r.kind, titleQuery{parent, folderSource}, 0); err != nil {
			return decision, err
		}
		if err := r.verifyCandidates(titleExact, recognitionCandidateLimit, false); err != nil {
			return decision, err
		}
		decision = r.choose()
		if decision.winner != nil || r.terminalUnresolved(decision) {
			return decision, nil
		}
	}

	// Leave one slot for a new exact ID from the last eligible search. Weak
	// IDs never consume the entire budget before these reserves can run.
	limit := recognitionCandidateLimit
	if len(r.ukSearches) > 0 || (r.allowOtherTypeFallback(base, parent) && normalizeForCompare(base) != "") {
		limit--
	}
	if err := r.verifyCandidates(titleNone, limit, false); err != nil {
		return decision, err
	}
	decision = r.choose()
	if r.terminalUnresolved(decision) || (decision.winner != nil && decision.winner.proof.class >= titleExact) {
		return decision, nil
	}

	if r.allowOtherTypeFallback(base, parent) && normalizeForCompare(base) != "" && !r.hasVerifiedExact(r.kind) {
		weakEpisode := r.isWeakSingleEpisode(base, parent)
		if !(r.kind == MediaTypeMovie && r.parsed.SingleVideoFile && weakEpisode) {
			other := MediaTypeTV
			if r.kind == MediaTypeTV {
				other = MediaTypeMovie
			}
			if err := r.search(other, titleQuery{query, source}, 0); err != nil {
				return decision, err
			}
		}
		if weakEpisode {
			if err := r.search(MediaTypeTV, titleQuery{parent, "weak_episode_folder"}, 0); err != nil {
				return decision, err
			}
		}
		// Verify an exact contender before any weaker result of the other type.
		if err := r.verifyCandidates(titleExact, recognitionCandidateLimit, false); err != nil {
			return decision, err
		}
		decision = r.choose()
		if r.terminalUnresolved(decision) || (decision.winner != nil && decision.winner.proof.class >= titleExact) {
			return decision, nil
		}
	}

	r.ruFallbackDone = true
	if key, ok := r.localeFallback(); ok && (decision.winner == nil || decision.winner.proof.class < titleExact) {
		key.locale = "ru-RU"
		key.year = 0
		if err := r.readSearch(key); err != nil {
			return decision, err
		}
	}
	if err := r.verifyCandidates(titleNone, recognitionCandidateLimit, false); err != nil {
		return decision, err
	}
	decision = r.choose()
	if decision.winner == nil && len(r.queries) == 0 {
		decision.unresolved = "no_usable_title"
	}
	return decision, nil
}

func (r *fileRecognition) addQuery(query titleQuery) {
	if !slices.Contains(r.queries, query) {
		r.queries = append(r.queries, query)
	}
}

// terminalUnresolved prevents premature AutomaticCountryRejection when
// targetYear == 0 and a Cyrillic search still has pending fallback steps
// (other media type or ru-RU search) that may surface valid non-RU candidates.
func (r *fileRecognition) terminalUnresolved(d recognitionDecision) bool {
	if d.unresolved == "" {
		return false
	}
	if d.unresolved == AutomaticCountryRejection && r.targetYear == 0 && !r.ruFallbackDone && len(r.ukSearches) > 0 {
		return false
	}
	return true
}

func (r *fileRecognition) search(kind MediaType, query titleQuery, year int) error {
	if kind == MediaTypeTV {
		year = 0
	}
	locale := primarySearchLanguage(query.title)
	r.addQuery(query)
	return r.readSearch(searchKey{kind, query.title, locale, year})
}

func (r *fileRecognition) readSearch(key searchKey) error {
	index := key.index()
	if _, searched := r.searched[index]; searched {
		return r.ctx.Err()
	}
	if err := r.ctx.Err(); err != nil {
		return err
	}
	searchCtx := newTypedSearch(r.ctx, key.kind, key.query, key.locale, key.year, r.targetYear)
	results, err := r.client.searchTypedAutomatic(searchCtx, key.kind, key.query, key.locale, key.year)
	if err != nil {
		return err
	}
	r.searched[index] = nil
	utils.LoggerWithTrace(searchCtx).Debug("recognition_search_page", "count", len(results), "language", key.locale)
	if key.locale == "uk-UA" {
		r.ukSearches = append(r.ukSearches, key)
	}
	eligible := 0
	for _, row := range results {
		titles, date := row.titleFields(key.kind)
		reason := ""
		switch {
		case row.ID <= 0:
			reason = "invalid_tmdb_id"
		case row.MediaType != "" && MediaType(row.MediaType) != key.kind:
			reason = "typed_search_result_mismatch"
		case normalizeForCompare(titles[0]) == "" && normalizeForCompare(titles[1]) == "":
			reason = "missing_title"
		}
		if reason != "" {
			utils.LoggerWithTrace(searchCtx).Debug("recognition_search_row_rejected", "tmdb_id", row.ID,
				"media_type", key.kind, "reason_code", reason)
			continue
		}
		id := recognitionID{key.kind, row.ID}
		cand := r.candidates[id]
		if cand == nil {
			cand = &recognitionCandidate{key: id, ctx: searchCtx, display: coalesce(titles[0], titles[1]), original: titles[1]}
			r.candidates[id] = cand
			r.order = append(r.order, cand)
		}
		year := mustAtoi(extractYearFromDate(date))
		if cand.searchYear == 0 || (year > 0 && abs(year-r.targetYear) < abs(cand.searchYear-r.targetYear)) {
			cand.searchYear = year
		}
		for i, value := range titles {
			source := []string{"search_display", "search_original"}[i]
			title := observedTitle{value, source}
			if value != "" && !slices.Contains(cand.observed, title) {
				cand.observed = append(cand.observed, title)
			}
		}
		cand.mergeVote(row.VoteCount, "search", searchCtx)
		cand.direct = r.prove(cand, cand.observed, false)
		logSearchCandidate(searchCtx, key, cand, titles, year, row.VoteCount)
		plausibleYear := (key.kind == MediaTypeTV && r.parsed.StrictTV) || r.targetYear == 0 || year == 0 || abs(year-r.targetYear) <= 2
		if plausibleYear {
			eligible++
		}
		cand.eligible = cand.eligible || cand.direct.class == titleExact ||
			(plausibleYear && (eligible <= 3 || cand.direct.class > titleNone))
		r.searched[index] = append(r.searched[index], cand)
		if key.locale == "uk-UA" {
			if plausibleYear && eligible <= 3 {
				cand.cyrillicPage = len(r.ukSearches)
			}
		}
	}
	return r.ctx.Err()
}

func (key searchKey) index() searchKey {
	key.query = strings.ToLower(strings.TrimSpace(key.query))
	return key
}

// logSearchCandidate records one typed Search row in the per-operation
// candidate pool, including the vote_count state captured at first sight.
func logSearchCandidate(ctx context.Context, key searchKey, cand *recognitionCandidate, titles [2]string, year int, rowVote voteCount) {
	logger := utils.LoggerWithTrace(ctx)
	if !logger.Enabled(ctx, slog.LevelDebug) {
		return
	}
	logger.Debug("recognition_search_candidate", "tmdb_id", cand.key.id, "media_type", key.kind,
		"query", utils.DiagnosticText(key.query), "search_language", key.locale, "query_year", key.year,
		"search_title", utils.DiagnosticText(titles[0]), "original_title", utils.DiagnosticText(titles[1]), "candidate_year", year,
		"vote_count", cand.votes.knownValue(), "vote_count_state", cmp.Or(cand.votes.state, "missing"),
		"vote_source", cmp.Or(cand.voteSource, "none"), "row_vote_count", rowVote.knownValue(),
		"row_vote_count_state", cmp.Or(rowVote.state, "missing"))
}

func (r *fileRecognition) addCleanedBaseQuery(base, cleaned string) {
	if normalizeForCompare(cleaned) == "" || normalizeForCompare(base) == normalizeForCompare(cleaned) {
		return
	}
	if r.kind == MediaTypeTV {
		r.addQuery(titleQuery{cleaned, "basename"})
		return
	}
	source := "cleaned_basename"
	if recoveryOCRYearTail.MatchString(cleanString(r.parsed.CleanTitle)) {
		source = "ocr_cleaned_basename"
	}
	r.addQuery(titleQuery{cleaned, source})
	utils.LoggerWithTrace(r.ctx).Debug("recognition_recovery_evidence", "source", source,
		"query", utils.DiagnosticText(cleaned), "transformed", true)
}

func primarySearchLanguage(query string) string {
	if hasLatin(query) {
		return "en-US"
	}
	return manualSearchLanguages(query)[0]
}

func (row tmdbSearchResult) titleFields(kind MediaType) ([2]string, string) {
	if kind == MediaTypeTV {
		if row.Title != "" || row.OriginalTitle != "" {
			return [2]string{}, ""
		}
		return [2]string{row.Name, row.OriginalName}, row.FirstAirDate
	}
	if row.Name != "" || row.OriginalName != "" {
		return [2]string{}, ""
	}
	return [2]string{row.Title, row.OriginalTitle}, row.ReleaseDate
}

func (r *fileRecognition) parentTitle() (string, int) {
	parent := r.parsed.ParentDir
	if parent == "" || parent == "." || genericParentDirs[strings.ToLower(parent)] ||
		isScanRootParent(r.filename, r.client.mediaRootForFile(r.filename)) {
		return "", 0
	}
	p := ParseFilename(parent)
	title := cleanReleaseTitle(p.CleanTitle, parent)
	if normalizeForCompare(title) == "" || reOnlyDigits.MatchString(title) || genericParentDirs[strings.ToLower(title)] ||
		normalizeForCompare(title) == normalizeForCompare(r.parsed.CleanTitle) {
		return "", 0
	}
	if p.YearUncertain {
		p.Year = 0
	}
	return title, p.Year
}

func (r *fileRecognition) localeFallback() (searchKey, bool) {
	var best searchKey
	bestClass := -1
	for _, key := range r.ukSearches {
		class := 0
		for _, candidate := range r.searched[key.index()] {
			if !candidate.eligible || candidate.country == countryBlocked {
				continue
			}
			class = max(class, 1)
			for _, name := range candidate.observed {
				class = max(class, 1+matchTitle(key.query, name.title).class)
			}
		}
		if class > bestClass {
			best, bestClass = key, class
		}
	}
	return best, bestClass >= 0
}

func (r *fileRecognition) allowOtherTypeFallback(base, parent string) bool {
	if r.parsed.StrictTV || r.parsed.ExplicitType != "" {
		return false
	}
	if r.kind == MediaTypeMovie && r.parsed.SingleVideoFile {
		return r.isWeakSingleEpisode(base, parent)
	}
	return true
}

func (r *fileRecognition) isWeakSingleEpisode(base, parent string) bool {
	if r.parsed.StrictTV || r.parsed.ExplicitType != "" || r.kind != MediaTypeMovie {
		return false
	}
	if r.parsed.Year > 0 || r.targetYear > 0 || parent == "" {
		return false
	}
	if !hasReleaseTailMarker(r.parsed.OriginalName, base) {
		return false
	}
	normBase := normalizeForCompare(base)
	normParent := normalizeForCompare(parent)
	if normParent == "" || reOnlyDigits.MatchString(normParent) || !strings.HasPrefix(normBase, normParent+" ") {
		return false
	}
	suffix := strings.TrimSpace(normBase[len(normParent)+1:])
	if len(suffix) < 1 || len(suffix) > 3 || !allASCIIDigits(suffix) {
		return false
	}
	n := mustAtoi(suffix)
	return n > 0 && n < 1000 && n != 264 && n != 265 && n != 720
}

func hasReleaseTailMarker(originalName, base string) bool {
	cleaned := cleanString(originalName)
	baseClean := cleanString(base)
	if baseClean != "" && len(cleaned) >= len(baseClean) && strings.EqualFold(cleaned[:len(baseClean)], baseClean) {
		cleaned = strings.TrimSpace(cleaned[len(baseClean):])
	}
	return reQuality.MatchString(cleaned) || reCodec.MatchString(cleaned)
}

func allASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (r *fileRecognition) hasVerifiedExact(kind MediaType) bool {
	return slices.ContainsFunc(r.order, func(p *recognitionCandidate) bool {
		return p.key.kind == kind && p.proof.class == titleExact
	})
}

func (r *fileRecognition) findIMDb() (*recognitionCandidate, error) {
	url := fmt.Sprintf("%s/find/%s?api_key=%s&external_source=imdb_id&language=uk-UA", baseURL, r.parsed.IMDBID, r.client.apiKey)
	var found imdbFindResponse
	if err := r.client.doRequestWithRetry(r.ctx, url, &found); err != nil {
		return nil, err
	}
	ids := make(map[recognitionID]bool)
	for kind, list := range map[MediaType][]tmdbSearchResult{MediaTypeMovie: found.MovieResults, MediaTypeTV: found.TvResults} {
		if r.parsed.StrictTV && kind != MediaTypeTV || r.parsed.ExplicitType != "" && kind != r.parsed.ExplicitType {
			continue
		}
		for _, row := range list {
			if row.ID > 0 && (row.MediaType == "" || MediaType(row.MediaType) == kind) {
				ids[recognitionID{kind, row.ID}] = true
			}
		}
	}
	if len(ids) == 1 {
		for id := range ids {
			return &recognitionCandidate{key: id, ctx: r.ctx}, nil
		}
	}
	return nil, nil
}

func hasLatin(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.Is(unicode.Latin, r) })
}

func correctMixedQuery(s string) string {
	words := strings.Fields(s)
	for i, word := range words {
		words[i] = correctMixedWord(word)
	}
	return strings.Join(words, " ")
}

func correctMixedWord(word string) string {
	// Only a mixed word with a clear dominant script is eligible.
	var latin, cyrillic int
	for _, r := range word {
		switch {
		case unicode.Is(unicode.Latin, r):
			latin++
		case unicode.Is(unicode.Cyrillic, r):
			cyrillic++
		}
	}
	if latin == 0 || cyrillic == 0 || latin == cyrillic {
		return word
	}
	if cyrillic > latin {
		if corrected := homoglyphToCyrillic.Replace(word); !hasLatin(corrected) {
			return corrected
		}
	} else if corrected := homoglyphToLatin.Replace(word); !utils.HasCyrillic(corrected) {
		return corrected
	}
	return word
}

func (r *fileRecognition) logDecision(p *recognitionCandidate, reason string) {
	utils.LoggerWithTrace(p.ctx).Debug("recognition_candidate_evaluated",
		slog.Int("tmdb_id", p.key.id), "media_type", p.key.kind, "title_evidence", p.proof.source,
		"title_class", titleClasses[p.proof.class], "title_match", p.proof.match, "transformed", p.proof.transformed,
		"score", p.proof.score, "strong_threshold", 0.95, "title", utils.DiagnosticText(p.proof.title),
		"query", utils.DiagnosticText(p.proof.query),
		"year", r.parsed.Year, "year_role", r.yearRole, "candidate_year", p.year,
		"movie_year_class", r.movieYear(p), "runtime", p.runtime,
		"flpr", runtimeClass(p.runtime), "country_priority", p.country, "reason_code", reason)
}
