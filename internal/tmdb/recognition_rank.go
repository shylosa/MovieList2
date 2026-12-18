package tmdb

import (
	"cmp"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"time"

	"movielist-app/internal/utils"
)

func matchTitle(query, title string) titleEvidence {
	best := matchSingleTitle(query, title)
	if best.class == titleExact && best.score == 1 {
		return best
	}
	if first, second := bilingualTitleParts(query); first != "" {
		for _, part := range []string{first, second} {
			if cand := matchSingleTitle(part, title); cand.class > best.class || (cand.class == best.class && cand.score > best.score) {
				best = cand
			}
		}
	}
	if best.class < titleExact {
		if first, second := bilingualTitleParts(title); first != "" {
			for _, part := range []string{first, second} {
				cand := matchSingleTitle(query, part)
				cand.title = title
				if cand.class > best.class || (cand.class == best.class && cand.score > best.score) {
					best = cand
				}
			}
		}
	}
	return best
}

func matchSingleTitle(query, title string) titleEvidence {
	a := canonicalizeSequelNumerals(normalizeForCompare(query))
	b := canonicalizeSequelNumerals(normalizeForCompare(title))
	proof := titleEvidence{title: title}
	if a == "" || b == "" {
		return proof
	}
	if a == b {
		proof.class, proof.score, proof.match = titleExact, 1, "normalized_exact"
		if query == title {
			proof.match = "direct_exact"
		}
		return proof
	}
	if significantRunes(a) < 4 || significantRunes(b) < 4 {
		return proof
	}
	if matchesWithoutFranchiseGlue(a, b) {
		proof.class, proof.score, proof.match = titleExact, 0.99, "franchise_glue_exact"
		return proof
	}
	if matchesIgnoringSubtitledSequelMarker(a, b) {
		proof.class, proof.score, proof.match = titleExact, 0.98, "subtitled_sequel_exact"
		return proof
	}
	score := runeJaroWinkler(a, b)
	proof.score = score
	switch {
	case containsTitleTokens(a, b) || containsTitleTokens(b, a):
		proof.class = titlePartial
	case score > 0.95 && slices.Equal(titleNumbers.FindAllString(a, -1), titleNumbers.FindAllString(b, -1)):
		proof.class = titleStrong
	case score > 0.90:
		proof.class = titleNear
	case score > 0.85:
		proof.class = titleFuzzy
	}
	return proof
}

// commonScriptTitle compares supplied titles locally without changing Search.
func commonScriptTitle(query, title string) titleEvidence {
	if utils.HasCyrillic(query) == utils.HasCyrillic(title) {
		return titleEvidence{}
	}
	a, b := phoneticTitle(query), phoneticTitle(title)
	if significantRunes(a) < 5 || significantRunes(b) < 5 {
		return titleEvidence{}
	}
	proof := matchTitle(a, b)
	proof.title, proof.transformed = title, true
	switch proof.class {
	case titleExact:
		proof.class, proof.match = titleTransliterated, "transliterated_exact"
	case titleStrong:
		proof.match = "transliterated_strong"
	default:
		return titleEvidence{}
	}
	return proof
}

var phoneticCyrillic = strings.NewReplacer("\u044d", "\u0435", "\u0451", "\u0435", "\u044c", "", "\u044a", "")

// Replace Slavic digraphs and caron diacritics using explicit Unicode escapes.
// Polygraphs/digraphs are listed before single-character rules (e.g. "ch"/"ck" before "c").
var phoneticForms = strings.NewReplacer(
	"shch", "sch", "\u0161\u010d", "sch", "sch", "sch", "chjo", "che", "chje", "che", "chj", "ch", "ch", "ch", "ck", "ck",
	"\u010d", "ch", "\u0161", "sh", "\u017e", "zh",
	"ja", "ya", "ju", "yu", "je", "e", "jo", "e", "ye", "e", "yo", "e",
	"kh", "h", "c", "ts", "yi", "i", "iy", "i", "yj", "i", "ij", "i", "yy", "i",
	"'", "", "ʼ", "", "’", "",
)

func phoneticTitle(value string) string {
	value = strings.ToLower(value)
	value = phoneticCyrillic.Replace(value)
	return normalizeForCompare(phoneticForms.Replace(utils.CyrillicToLatin(value)))
}

func (r *fileRecognition) prove(p *recognitionCandidate, titles []observedTitle, verified bool) titleEvidence {
	var best titleEvidence
	for _, query := range r.queries {
		if query.source == "folder_context" {
			continue // A contradictory basename must supply its own proof.
		}
		if query.source == "weak_episode_folder" && p.key.kind != MediaTypeTV {
			continue // Guarded single-episode fallback only authorizes exact TV matches.
		}
		recovery := query.source == "reverse_transliteration" || query.source == "plural_normalization" ||
			query.source == "cleaned_basename" || query.source == "ocr_cleaned_basename"
		for _, title := range titles {
			proof := matchTitle(query.title, title.title)
			if cross := commonScriptTitle(query.title, title.title); cross.class > proof.class {
				proof = cross
			}
			proof.source, proof.query = query.source+":"+title.source, query.title
			if query.source == "weak_episode_folder" && proof.class != titleExact {
				continue
			}
			if recovery && (proof.class != titleExact || verified && strings.HasPrefix(title.source, "search_")) {
				continue
			}
			// Subtitled sequel marker tolerance requires an exact release-year
			// match whenever a target year is known.
			if verified && proof.match == "subtitled_sequel_exact" && r.targetYear > 0 && p.year != r.targetYear {
				continue
			}
			proof.transformed = proof.transformed || query.source == "homoglyph" || recovery
			if verified && proof.class == titleExact && proof.transformed {
				if strings.HasPrefix(title.source, "search_") {
					continue
				}
				switch p.key.kind {
				case MediaTypeTV:
					if !r.parsed.StrictTV {
						continue
					}
				case MediaTypeMovie:
					year := r.targetYear
					if year == 0 && r.parsed.YearUncertain && r.parsed.Year > 0 {
						// An OCR-suspect year is not authoritative, but a typed
						// candidate within one year of it stays compatible with
						// the filename evidence instead of discarding an exact
						// independent title match.
						year = r.parsed.Year
					}
					if year == 0 || p.year == 0 || abs(year-p.year) > 1 {
						continue
					}
					if query.source == "plural_normalization" && !r.featureWithExactYear(p) {
						continue
					}
				}
			}
			if proof.class > best.class || (proof.class == best.class && proof.class > titleNone &&
				(best.transformed && !proof.transformed || proof.score > best.score)) {
				best = proof
			}
		}
	}
	return best
}

func (r *fileRecognition) candidateProof(p *recognitionCandidate) titleEvidence {
	titles := r.candidateTitles(p)
	if r.hadUnavailableRoot {
		// Removing a missing competitor cannot make a Search label alone
		// sufficient for another candidate whose root has a different title.
		titles = titles[len(p.observed):]
	}
	return r.prove(p, titles, true)
}

func (r *fileRecognition) candidateTitles(p *recognitionCandidate) []observedTitle {
	titles := append([]observedTitle(nil), p.observed...)
	switch {
	case p.movie != nil:
		titles = append(titles, observedTitle{detailsTitle(p.movie.Title), "details_display"},
			observedTitle{detailsTitle(p.movie.OriginalTitle), "details_original"})
	case p.tv != nil:
		titles = append(titles, observedTitle{detailsTitle(p.tv.Name), "details_display"},
			observedTitle{detailsTitle(p.tv.OriginalName), "details_original"})
	}
	for _, title := range p.aliases.titles {
		titles = append(titles, observedTitle{title, "alias"})
	}
	for _, title := range p.translations.titles {
		titles = append(titles, observedTitle{title, "translation"})
	}
	return titles
}

func (r *fileRecognition) verifyCandidates(minimum, limit int, filtered bool) error {
	var pool []*recognitionCandidate
	for _, p := range r.order {
		if p.rootUnavailable {
			continue
		}
		p.direct = r.prove(p, p.observed, false)
		p.eligible = p.eligible || p.direct.class == titleExact
		if p.verified() {
			p.proof = r.candidateProof(p)
		} else if p.eligible && p.direct.class >= minimum {
			pool = append(pool, p)
		}
	}
	comparePriority := func(a, b *recognitionCandidate) (int, string) {
		if byClass := cmp.Compare(b.direct.class, a.direct.class); byClass != 0 {
			return byClass, "title_class_priority"
		}
		if a.direct.class == titleNone && a.cyrillicPage != b.cyrillicPage {
			return cmp.Compare(b.cyrillicPage, a.cyrillicPage), "search_page_priority"
		}
		if byYear := cmp.Compare(r.yearClass(a.key.kind, a.searchYear), r.yearClass(b.key.kind, b.searchYear)); byYear != 0 {
			return byYear, "year_class_priority"
		}
		if byVotes := compareVotesDesc(a.votes, b.votes); byVotes != 0 {
			return byVotes, "vote_count_priority"
		}
		return 0, "equal_evidence"
	}
	slices.SortStableFunc(pool, func(a, b *recognitionCandidate) int {
		order, _ := comparePriority(a, b)
		return order
	})
	exact := 0
	for _, p := range r.order {
		if !p.rootUnavailable && p.direct.class == titleExact {
			exact++
		}
	}
	logger := utils.LoggerWithTrace(r.ctx)
	var priority []candidatePriority
	if logger.Enabled(r.ctx, slog.LevelDebug) {
		priority = make([]candidatePriority, 0, len(pool))
		for i, p := range pool {
			row := newCandidatePriority(p, i, p.direct.class, r.yearClass(p.key.kind, p.searchYear))
			if i > 0 {
				_, row.Priority = comparePriority(pool[i-1], p)
			}
			priority = append(priority, row)
		}
		defer func() {
			logger.Debug("recognition_candidate_priority", "source", "filename",
				"pool_size", len(pool), "details_limit", limit, "candidates", priority)
		}()
	}
	for i, p := range pool {
		if p.key.kind == MediaTypeMovie && r.yearClass(p.key.kind, p.searchYear) == yearIncompatible &&
			slices.ContainsFunc(r.order, func(best *recognitionCandidate) bool { return r.hasIndependentMovieEvidence(best) }) {
			continue
		}
		if r.slots >= limit {
			r.logCandidateBudget(pool[i:], p, limit)
			break
		}
		// Search dates only order exact candidates. An inexact filtered date
		// can wait for the unfiltered page without consuming a slot.
		if filtered && p.key.kind == MediaTypeMovie && p.searchYear != r.targetYear {
			continue
		}
		appendResources := "alternative_titles,translations"
		if exact == 1 && !r.dualTitle && p.direct.class == titleExact && !p.direct.transformed && titleMatchRank(p.direct.match) == 2 {
			appendResources = "credits"
		}
		if r.hadUnavailableRoot && r.slots+1 == limit {
			// The last slot can directly resolve root availability. A
			// combined request would leave a second 404 ambiguous.
			appendResources = ""
		}
		if priority != nil {
			priority[i].DetailsSlot, priority[i].DetailsOrder = true, r.slots+1
		}
		r.slots++
		err := r.verify(p, appendResources)
		if errors.Is(err, errCombinedDetailsNotFound) && r.slots < limit {
			// A combined 404 is ambiguous. A root-only probe takes a
			// separate slot, including when it confirms absence.
			r.slots++
			err = r.verify(p, "")
		}
		if p.rootUnavailable {
			continue
		}
		if err != nil {
			return err
		}
		p.proof = r.candidateProof(p)
		if p.proof.class < titleExact {
			if err := r.ensureTitleEvidence(p, r.candidateProof); err != nil {
				return err
			}
		}
		if p.direct.class == titleExact && p.proof.class == titleExact && exact == 1 &&
			r.movieYear(p) != yearIncompatible && p.country != countryBlocked {
			break
		}
	}
	return r.ctx.Err()
}

// candidatePriority snapshots the values used by the priority comparison.
type candidatePriority struct {
	Identity     string `json:"identity"`
	SearchTitle  string `json:"search_title"`
	Original     string `json:"original_title"`
	TitleClass   string `json:"title_class"`
	Hypothesis   string `json:"hypothesis_title_class,omitempty"`
	YearClass    int    `json:"year_class"`
	Votes        *int   `json:"vote_count"`
	VoteState    string `json:"vote_count_state"`
	VoteSource   string `json:"vote_source"`
	Priority     string `json:"priority_reason"`
	Order        int    `json:"priority_order"`
	DetailsSlot  bool   `json:"details_slot"`
	DetailsOrder int    `json:"details_order,omitempty"`
}

func newCandidatePriority(p *recognitionCandidate, index, class, year int) candidatePriority {
	return candidatePriority{
		Identity: p.key.String(), SearchTitle: utils.DiagnosticText(p.display), Original: utils.DiagnosticText(p.original),
		TitleClass: titleClasses[class], YearClass: year, Votes: p.votes.knownValue(),
		VoteState: cmp.Or(p.votes.state, "missing"), VoteSource: cmp.Or(p.voteSource, "none"),
		Priority: "first_in_order", Order: index + 1,
	}
}

// logCandidateBudget shows which pool entries stay outside the Details budget
// and whether their known Search votes could change the decision.
func (r *fileRecognition) logCandidateBudget(pool []*recognitionCandidate, next *recognitionCandidate, limit int) {
	type entry struct {
		Identity   string `json:"identity"`
		TitleClass string `json:"title_class"`
		Votes      *int   `json:"vote_count"`
		VoteState  string `json:"vote_count_state"`
		VoteSource string `json:"vote_source"`
	}
	rows := make([]entry, 0, len(pool))
	for _, p := range pool {
		if p.verified() {
			continue
		}
		row := entry{Identity: p.key.String(), TitleClass: titleClasses[p.direct.class],
			VoteState: cmp.Or(p.votes.state, "missing"), VoteSource: cmp.Or(p.voteSource, "none")}
		if p.votes.state == "known" {
			row.Votes = &p.votes.n
		}
		rows = append(rows, row)
	}
	utils.LoggerWithTrace(r.ctx).Debug("recognition_candidate_budget", "limit", recognitionCandidateLimit,
		"used", r.slots, "reserved", recognitionCandidateLimit-limit, "next_class", titleClasses[next.direct.class],
		"outside_budget", rows)
}

var errCombinedDetailsNotFound = errors.New("TMDB HTTP 404: combined Details root unconfirmed")

func (r *fileRecognition) verify(p *recognitionCandidate, appendResources string) error {
	if p.rootUnavailable {
		return ErrNotFound
	}
	var metadata recognitionMetadata
	u := r.client.detailsURL(p.key.kind, p.key.id, "uk-UA", appendResources)
	p.appendResources = appendResources
	var err error
	if p.key.kind == MediaTypeTV {
		var root tmdbTVDetails
		root, err = r.client.loadTVDetails(p.ctx, u, p.key.id)
		if err == nil {
			p.tv, p.date, metadata = &root, root.FirstAirDate, root.recognitionMetadata
		}
	} else {
		var root tmdbMovieDetails
		root, err = r.client.loadMovieDetails(p.ctx, u, p.key.id)
		if err == nil {
			p.movie, p.date, p.runtime, metadata = &root, root.ReleaseDate, root.Runtime, root.recognitionMetadata
		}
	}
	if errors.Is(err, ErrNotFound) {
		if appendResources != "" {
			return errCombinedDetailsNotFound
		}
		p.rootUnavailable = true
		if !r.hadUnavailableRoot {
			r.hadUnavailableRoot = true
			for _, verified := range r.order {
				if verified.verified() {
					verified.proof = r.candidateProof(verified)
				}
			}
		}
		utils.LoggerWithTrace(p.ctx).Debug("recognition_root_unavailable", "identity", p.key.String())
	}
	if err != nil {
		return err
	}
	if p.movie != nil {
		p.mergeVote(p.movie.VoteCount, "details", p.ctx)
	} else if p.tv != nil {
		p.mergeVote(p.tv.VoteCount, "details", p.ctx)
	}
	year := extractYearFromDate(p.date)
	p.year, p.country = mustAtoi(year), metadata.countryPolicy(year)
	p.aliases = decodeTitleSection(metadata.Aliases, p.key, "alternative_titles", true)
	p.translations = decodeTitleSection(metadata.Translations, p.key, "translations", true)
	utils.LoggerWithTrace(p.ctx).Debug("recognition_details_verified", "tmdb_id", p.key.id, "media_type", p.key.kind,
		"append_to_response", appendResources, "alias_state", p.aliases.state, "translation_state", p.translations.state,
		"production_countries", metadata.countryCodes())
	return nil
}

func (r *fileRecognition) ensureTitleEvidence(p *recognitionCandidate, proof func(*recognitionCandidate) titleEvidence) error {
	for i, item := range []struct {
		resource string
		section  *titleSection
	}{{"alternative_titles", &p.aliases}, {"translations", &p.translations}} {
		if item.section.state == titleSectionValid || p.checkedTitles[i] {
			continue
		}
		p.checkedTitles[i] = true
		section, err := r.client.loadTitleSection(p.ctx, p.key, item.resource)
		if err != nil {
			return err
		}
		*item.section = section
		p.proof = proof(p)
		if p.proof.class == titleExact {
			break
		}
	}
	return nil
}

const (
	yearExact = iota
	yearAdjacent
	yearUnknown
	yearReview
	yearIncompatible
)

func (r *fileRecognition) yearClass(kind MediaType, year int) int {
	if (kind == MediaTypeTV && r.parsed.StrictTV) || r.targetYear <= 0 || year <= 0 {
		return yearUnknown
	}
	switch abs(r.targetYear - year) {
	case 0:
		return yearExact
	case 1:
		return yearAdjacent
	case 2:
		return yearReview
	default:
		return yearIncompatible
	}
}

func (r *fileRecognition) movieYear(p *recognitionCandidate) int {
	return r.yearClass(p.key.kind, p.year)
}

func runtimeClass(runtime int) string {
	switch {
	case runtime <= 0:
		return "unknown"
	case runtime < 40:
		return "short"
	case runtime < 60:
		return "borderline"
	default:
		return "feature"
	}
}

func runtimeRank(runtime int) int {
	if runtime <= 0 || runtime >= 60 {
		return 0
	}
	if runtime >= 40 {
		return 1
	}
	return 2
}

func (r *fileRecognition) featureOutranksShort(feature, short *recognitionCandidate) bool {
	return feature.key.kind == MediaTypeMovie && short.key.kind == MediaTypeMovie &&
		feature.proof.class == titleExact && short.proof.class == titleExact &&
		feature.runtime >= 60 && short.runtime > 0 && short.runtime < 40 &&
		(r.targetYear == 0 || (r.movieYear(feature) <= yearAdjacent && r.movieYear(short) <= yearAdjacent))
}

func (r *fileRecognition) choose(outsideHypothesisBudget ...*recognitionCandidate) recognitionDecision {
	var allowed, blocked []*recognitionCandidate
	for _, p := range r.order {
		if !p.verified() {
			continue
		}
		reason := ""
		year := r.movieYear(p)
		switch {
		case year == yearIncompatible:
			reason = "year_mismatch"
		case p.proof.class == titleTransliterated:
			switch {
			case p.key.kind != MediaTypeMovie:
				reason = "transliterated_requires_movie"
			case year > yearAdjacent:
				reason = "transliterated_requires_release_year"
			case p.runtime < 60:
				reason = "transliterated_requires_feature_runtime"
			case strings.Contains(p.proof.source, ":search_"):
				reason = "transliterated_search_title_only"
			case p.country == countryBlocked:
				reason = AutomaticCountryRejection
				blocked = append(blocked, p)
			default:
				allowed = append(allowed, p)
			}
		case p.proof.class < titleExact && (p.proof.class != titleStrong ||
			!r.strongIndependentMovieProof(p) && (p.proof.match == "transliterated_strong" ||
				p.key.kind != MediaTypeMovie || year > yearAdjacent || runtimeRank(p.runtime) != 0)):
			reason = "insufficient_title_evidence"
		case p.country == countryBlocked:
			reason = AutomaticCountryRejection
			blocked = append(blocked, p)
		default:
			allowed = append(allowed, p)
		}
		r.logDecision(p, reason)
	}

	byType := make(map[MediaType][]*recognitionCandidate, 2)
	for _, p := range allowed {
		if i := slices.IndexFunc(allowed, func(other *recognitionCandidate) bool { return r.featureOutranksShort(other, p) }); i >= 0 {
			r.logCompetitor(p, allowed[i], "feature_outranks_short")
			continue
		}
		finalists := byType[p.key.kind]
		if len(finalists) == 0 {
			byType[p.key.kind] = append(finalists, p)
			continue
		}
		best := finalists[0]
		switch c := r.compare(p, best, true); {
		case c > 0:
			for _, other := range finalists {
				r.logCompetitor(other, p, "lower_typed_rank")
			}
			byType[p.key.kind] = append(finalists[:0], p)
		case c == 0:
			byType[p.key.kind] = append(finalists, p)
		default:
			r.logCompetitor(p, best, "lower_typed_rank")
		}
	}
	finalists, tv := byType[MediaTypeMovie], byType[MediaTypeTV]
	if len(tv) > 0 {
		switch {
		case len(finalists) == 0 || tv[0].proof.class > finalists[0].proof.class:
			finalists = tv
		case tv[0].proof.class == finalists[0].proof.class:
			finalists = append(finalists, tv...)
		}
	}
	if len(finalists) == 0 {
		if slices.ContainsFunc(blocked, r.authoritativeCountryBlock) &&
			!(r.targetYear == 0 && r.hasUnverifiedEligibleCandidate()) {
			return recognitionDecision{unresolved: AutomaticCountryRejection}
		}
		return recognitionDecision{}
	}
	if len(tv) == 0 && len(finalists) > 1 {
		slices.SortFunc(finalists, func(a, b *recognitionCandidate) int {
			return cmp.Compare(a.key.id, b.key.id)
		})
	}
	ambiguous := len(finalists) > 1
	best := finalists[0]
	statistical, newest, dominantReview := false, false, false
	statisticalRejection := ""
	numericTitle := best.key.kind == MediaTypeMovie && r.targetYear == 0 && reOnlyDigits.MatchString(r.parsed.CleanTitle)
	if ambiguous && !numericTitle && best.proof.class >= titleExact {
		if leader, ok := r.newest(finalists); ok {
			if dominant := r.dominantVotesForReview(finalists); dominant != nil {
				best, dominantReview = dominant, true
			} else {
				best, newest = leader, true
			}
		} else if leader, reason := r.voteTiebreaker(finalists); leader != nil {
			best, statistical = leader, true
		} else {
			statisticalRejection = reason
		}
	}
	for _, denied := range blocked {
		if r.featureOutranksShort(best, denied) {
			continue
		}
		if !r.authoritativeCountryBlock(denied) {
			// A blocked RU namesake from a different release year never kills a
			// valid non-RU target-year match and never blocks AI escalation.
			if r.targetYear > 0 && r.movieYear(best) == yearExact {
				continue
			}
			if r.compare(best, denied, false) <= 0 {
				r.logCompetitor(best, denied, "blocked_country_competitor")
				return recognitionDecision{}
			}
			continue
		}
		if r.compare(best, denied, false) <= 0 {
			r.logCompetitor(best, denied, "blocked_country_competitor")
			if r.targetYear == 0 {
				return recognitionDecision{}
			}
			return recognitionDecision{unresolved: AutomaticCountryRejection}
		}
	}
	if statisticalRejection != "" {
		r.logVoteDecision(finalists, recognitionDecision{}, outsideHypothesisBudget, statisticalRejection)
		return recognitionDecision{}
	}
	reviewCompetitor, blocking := false, false
	var competitors []*recognitionCandidate
	independent := r.hasIndependentMovieEvidence(best)
	competitionFloor := best.direct.class
	if independent {
		competitionFloor = max(titleStrong, competitionFloor)
	}
	for _, other := range r.order {
		if other.verified() || other.rootUnavailable {
			continue
		}
		fromHypothesis := slices.Contains(outsideHypothesisBudget, other)
		fromFilename := other.eligible && (other.direct.class == titleExact ||
			best.proof.class == titleStrong && other.direct.class >= titleStrong ||
			r.slots >= recognitionCandidateLimit && best.direct.class < titleExact && other.direct.class >= competitionFloor)
		if !fromHypothesis && !fromFilename {
			continue
		}
		competitors = append(competitors, other)
		searchYear := r.yearClass(other.key.kind, other.searchYear)
		reason := "unverified_competitor"
		switch {
		case other.key.kind == best.key.kind && independent && searchYear == yearIncompatible:
			reason = "unverified_search_year_incompatible"
		case other.key.kind == best.key.kind && independent && searchYear == yearReview && r.movieYear(best) == yearExact:
			reason, reviewCompetitor = "unverified_search_year_weaker", true
		default:
			reason = r.unverifiedVoteDecision(best, other)
			if reason == "unverified_competitor_dominated" {
				statistical = true
			} else {
				blocking = true
			}
		}
		r.logUnverifiedCompetitor(best, other, reason, fromHypothesis)
	}
	if blocking || ambiguous && statistical && !newest && !dominantReview && reviewCompetitor {
		if statistical || len(finalists) > 1 {
			r.logVoteDecision(finalists, recognitionDecision{}, competitors, "unverified_competitor")
		}
		return recognitionDecision{}
	}
	weakEpisode := strings.HasPrefix(best.proof.source, "weak_episode_folder:")
	if statistical && !newest && !dominantReview && !numericTitle && best.proof.class >= titleExact && !reviewCompetitor {
		decision := recognitionDecision{winner: best, statistical: true}
		if weakEpisode {
			decision.review = "weak_episode_number"
		}
		r.logVoteDecision(finalists, decision, competitors, "dominant_vote_count")
		return decision
	}
	if best.proof.class == titleTransliterated {
		if len(finalists) != 1 || slices.ContainsFunc(r.order, func(p *recognitionCandidate) bool {
			return p != best && r.movieYear(p) <= yearUnknown &&
				(p.proof.class >= titleStrong || !p.verified() && p.direct.class >= titleStrong)
		}) {
			return recognitionDecision{}
		}
		if r.featureWithExactYear(best) && !reviewCompetitor {
			return recognitionDecision{winner: best}
		}
		if reviewCompetitor {
			return recognitionDecision{winner: best, review: "unverified_competitor_weaker"}
		}
		return recognitionDecision{winner: best, review: "transliterated_title"}
	}
	if best.proof.class == titleStrong {
		if len(finalists) > 1 || slices.ContainsFunc(allowed, func(p *recognitionCandidate) bool {
			return p != best && p.proof.class == titleStrong
		}) {
			return recognitionDecision{}
		}
		if r.strongIndependentMovieProof(best) && !reviewCompetitor {
			return recognitionDecision{winner: best}
		}
		return recognitionDecision{winner: best, review: "low_verification_score"}
	}
	if best.proof.match == "subtitled_sequel_exact" {
		if r.targetYear > 0 && best.year != r.targetYear {
			return recognitionDecision{}
		}
		if r.targetYear == 0 && r.hasCompetingSequelOrOriginal(best) {
			return recognitionDecision{}
		}
	}
	if numericTitle {
		if ambiguous {
			return recognitionDecision{}
		}
		return recognitionDecision{winner: best, review: "ambiguous_exact"}
	}
	if dominantReview {
		r.logVoteDecision(finalists, recognitionDecision{winner: best, review: "ambiguous_exact"}, competitors, "dominant_vote_count_review")
	} else if newest {
		r.logVoteDecision(finalists, recognitionDecision{winner: best, review: "ambiguous_exact"}, competitors, "existing_newest_rule")
	}
	review := recognitionReview(best, r.targetYear, ambiguous)
	if weakEpisode && review == "" {
		review = "weak_episode_number"
	}
	if review == "" && reviewCompetitor {
		review = "unverified_competitor_weaker"
	}
	return recognitionDecision{winner: best, review: review}
}

func (r *fileRecognition) logCompetitor(candidate, competitor *recognitionCandidate, reason string) {
	utils.LoggerWithTrace(r.ctx).Debug("recognition_competitor", "candidate", candidate.key.String(),
		"competitor", competitor.key.String(), "reason_code", reason)
}

// authoritativeCountryBlock reports whether a country-blocked candidate can
// trigger a terminal AutomaticCountryRejection. When targetYear > 0, a blocked
// movie from a different known release year is not an authoritative match for
// the file's year and must not suppress valid matches or AI escalation.
func (r *fileRecognition) authoritativeCountryBlock(denied *recognitionCandidate) bool {
	if r.targetYear > 0 && denied.year > 0 && denied.year != r.targetYear {
		return false
	}
	return true
}

func (r *fileRecognition) hasUnverifiedEligibleCandidate() bool {
	return slices.ContainsFunc(r.order, func(p *recognitionCandidate) bool {
		return !p.verified() && !p.rootUnavailable && p.eligible && p.country != countryBlocked
	})
}

// Search dates only discount a distant competitor when typed Details
// already corroborate a movie with strong independent filename evidence.
func (r *fileRecognition) hasIndependentMovieEvidence(p *recognitionCandidate) bool {
	return p.movie != nil && p.country != countryBlocked && p.runtime >= 60 && r.movieYear(p) <= yearAdjacent &&
		(r.independentAIProof(p).class >= titleTransliterated || r.strongIndependentMovieProof(p))
}

func (r *fileRecognition) featureWithExactYear(p *recognitionCandidate) bool {
	return r.kind == MediaTypeMovie && p.movie != nil && p.runtime >= 60 && r.movieYear(p) == yearExact
}

func (r *fileRecognition) strongIndependentMovieProof(p *recognitionCandidate) bool {
	return r.featureWithExactYear(p) && !r.dualTitle && p.proof.class == titleStrong &&
		p.proof.score >= 0.97 && !strings.Contains(p.proof.source, ":search_") &&
		significantRunes(normalizeForCompare(p.proof.query)) >= 10 &&
		slices.Equal(titleNumbers.FindAllString(p.proof.query, -1), titleNumbers.FindAllString(p.proof.title, -1))
}

var titleNumbers = regexp.MustCompile(`[0-9]+`)

func titleMatchRank(match string) int {
	switch match {
	case "subtitled_sequel_exact":
		return 0
	case "franchise_glue_exact":
		return 1
	default:
		return 2
	}
}

func (r *fileRecognition) hasCompetingSequelOrOriginal(best *recognitionCandidate) bool {
	return slices.ContainsFunc(r.order, func(other *recognitionCandidate) bool {
		if other == best || other.rootUnavailable || other.key.kind != best.key.kind {
			return false
		}
		if other.verified() {
			return other.proof.class >= titlePartial
		}
		return other.direct.class >= titlePartial
	})
}

func (r *fileRecognition) compare(a, b *recognitionCandidate, includeCountryAndRuntime bool) int {
	if result := cmp.Compare(a.proof.class, b.proof.class); result != 0 {
		return result
	}
	if byPrecision := cmp.Compare(titleMatchRank(a.proof.match), titleMatchRank(b.proof.match)); byPrecision != 0 {
		return byPrecision
	}
	if a.key.kind != b.key.kind {
		return 0 // Soft type is never a tiebreaker.
	}
	if byYear := cmp.Compare(r.movieYear(b), r.movieYear(a)); byYear != 0 {
		return byYear
	}
	if !includeCountryAndRuntime {
		return 0
	}
	if byCountry := cmp.Compare(b.country, a.country); byCountry != 0 {
		return byCountry
	}
	return cmp.Compare(runtimeRank(b.runtime), runtimeRank(a.runtime))
}

func (r *fileRecognition) newest(candidates []*recognitionCandidate) (*recognitionCandidate, bool) {
	best := candidates[0]
	kind := best.key.kind
	if kind == MediaTypeMovie && r.targetYear > 0 {
		return nil, false
	}
	newest, unique := "", false
	for _, p := range candidates {
		if p.key.kind != kind || p.year <= 0 {
			return nil, false
		}
		date := extractYearFromDate(p.date)
		if kind == MediaTypeTV {
			if _, err := time.Parse(time.DateOnly, p.date); err != nil {
				return nil, false
			}
			date = p.date
		}
		switch {
		case date > newest:
			newest, best, unique = date, p, true
		case date == newest:
			unique = false
		}
	}
	return best, unique
}

func recognitionReview(p *recognitionCandidate, targetYear int, ambiguous bool) string {
	if targetYear > 0 && p.year > 0 && abs(p.year-targetYear) == 2 {
		return "year_conflict"
	}
	if ambiguous {
		return "ambiguous_exact"
	}
	if p.key.kind == MediaTypeMovie && runtimeRank(p.runtime) != 0 {
		return "short_runtime"
	}
	return ""
}

func (r *fileRecognition) catalog(decision recognitionDecision) (*MovieInfo, error) {
	p := decision.winner
	if err := r.ctx.Err(); err != nil {
		return nil, err
	}
	credits := &tmdbCredits{}
	if p.movie != nil {
		credits = &p.movie.Credits
	} else {
		credits = &p.tv.Credits
	}
	if !credits.validFor(p.key.id) {
		u := fmt.Sprintf("%s/%s/%d/credits?api_key=%s&language=uk-UA", baseURL, p.key.kind, p.key.id, r.client.apiKey)
		var standalone tmdbCredits
		err := r.client.doRequestAttempt(p.ctx, u, &standalone, 1)
		if canceled := searchCancellation(r.ctx, err); canceled != nil {
			return nil, canceled
		}
		if err == nil && standalone.validFor(p.key.id) {
			*credits = standalone
		} else {
			utils.LoggerWithTrace(p.ctx).Warn("recognition_credits_unavailable", "tmdb_id", p.key.id, "media_type", p.key.kind)
			*credits = tmdbCredits{}
		}
	}

	utils.LoggerWithTrace(p.ctx).Debug("recognition_root_reused", "tmdb_id", p.key.id, "media_type", p.key.kind,
		"append_to_response", p.appendResources)
	var info *MovieInfo
	var err error
	if p.movie != nil {
		info, err = r.client.catalogMovieDetails(p.ctx, p.key.id, r.filename, p.movie)
	} else {
		info, err = r.client.catalogTVDetails(p.ctx, p.key.id, r.filename, p.tv)
	}
	if err != nil {
		return nil, err
	}
	info.SearchTitle, info.MatchedAlias = p.display, ""
	if strings.HasSuffix(p.proof.source, ":alias") || strings.HasSuffix(p.proof.source, ":translation") {
		info.MatchedAlias = p.proof.title
	}
	info.NeedsReview, info.ReviewReason = decision.review != "", decision.review
	info.AmbiguousExact = decision.review == "ambiguous_exact"
	info.VerificationScore = p.proof.score
	utils.LoggerWithTrace(p.ctx).Info("recognition_candidate_selected", "tmdb_id", p.key.id, "media_type", p.key.kind,
		"title_evidence", p.proof.source, "title_class", titleClasses[p.proof.class], "title_match", p.proof.match, "needs_review", info.NeedsReview,
		"reason_code", decision.review, "statistical_tiebreaker", decision.statistical)
	return info, nil
}
