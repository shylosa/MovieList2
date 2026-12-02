package tmdb

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"movielist-app/internal/utils"
)

// These clusters and endings admit a low-confidence lookup on a clean miss.
// A weak spelling never becomes an AI hint or a manual-search query.
var weakReverseMarker = regexp.MustCompile(`\bvr|nkl|nnic|[bdgklnrstv]ok\b|ovka\b|ivka\b|\biz [a-z]|\bv [a-z]`)
var reverseSource = regexp.MustCompile(`^[a-z0-9' -]+$`)
var reverseSequences = strings.NewReplacer("chje", "che", "ojen", "ozhen")
var reverseAdjective = regexp.MustCompile(`nyi\b`)
var reverseCyrillicWord = regexp.MustCompile(`[а-яё]+`)

func reverseSpellings(title string) []string {
	source := strings.ToLower(strings.TrimSpace(title))
	if len(source) < 4 || !reverseSource.MatchString(source) {
		return nil
	}
	score, _ := isLikelySlavicTransliteration(source)
	if score == 0 && !weakReverseMarker.MatchString(source) {
		return nil
	}
	variants := []string{latinToCyrillic(source)}
	if soft := softSignTransliteration(source); soft != "" {
		variants = append(variants, soft)
	}
	// Apply a spelling convention consistently within words. Do not enumerate a
	// product of independent substitutions or alter the existing converter.
	spelling := reverseAdjective.ReplaceAllString(reverseSequences.Replace(source), "nyj")
	alternate := latinToCyrillic(spelling)
	if strings.HasPrefix(source, "e") && strings.HasPrefix(alternate, "е") {
		alternate = "э" + strings.TrimPrefix(alternate, "е")
	}
	if !slices.Contains(variants, alternate) {
		variants = append(variants, alternate)
	}
	ukrainian := variants[0]
	if strings.Contains(source, "ivka") {
		ukrainian = reverseCyrillicWord.ReplaceAllStringFunc(ukrainian, func(word string) string {
			if stem, ok := strings.CutSuffix(word, "ивка"); ok {
				return strings.ReplaceAll(stem, "ы", "и") + "івка"
			}
			return word
		})
	}
	if len(variants) < 3 && !slices.Contains(variants, ukrainian) {
		variants = append(variants, ukrainian)
	}
	return variants
}

// Search only the file's typed endpoint. Collect exact year-compatible identities
// before any alias/details lookup, so a spelling's order cannot select a work.
func (c *Client) searchReverseSpellings(ctx context.Context, parsed ParsedFile, filename, triedSoftSign string) (*MovieInfo, error) {
	title := parsed.CleanTitle
	if parsed.MediaType == MediaTypeTV && !strings.EqualFold(title, ParseFilename(filename).CleanTitle) {
		return nil, ctx.Err()
	}
	if matches, _ := ctx.Value(fileMovieMatchesKey{}).(*fileMovieMatches); parsed.MediaType == MediaTypeMovie && matches != nil && matches.ambiguous {
		return nil, ctx.Err()
	}
	var candidate tmdbSearchResult
	var winningQuery, originalTitle string
	originalMatches := false
	for _, query := range reverseSpellings(title) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if strings.EqualFold(query, triedSoftSign) {
			continue
		}
		lang := "ru-RU"
		if strings.ContainsAny(query, "іїєґ") {
			lang = "uk-UA"
		}
		// The filtered page can surface a match missing from the broad page.
		// The broad page can expose a homonym hidden by the exact-year filter.
		var results []tmdbSearchResult
		for _, queryYear := range []int{parsed.Year, 0} {
			if !claimSearchAttempt(ctx, query, queryYear, parsed.Year, parsed.MediaType) {
				continue
			}
			page, err := c.searchTyped(ctx, parsed.MediaType, query, lang, queryYear)
			if err != nil {
				return nil, err
			}
			results = append(results, page...)
		}
		norm := normalizeForCompare(query)
		for _, r := range results {
			if r.ID <= 0 || (r.MediaType != "" && r.MediaType != string(parsed.MediaType)) {
				continue
			}
			display, original, date := r.Title, r.OriginalTitle, r.ReleaseDate
			if parsed.MediaType == MediaTypeTV {
				display, original, date = r.Name, r.OriginalName, r.FirstAirDate
			}
			if len(date) < 4 || !compatibleExactSearchYear(mustAtoi(date[:4]), parsed.Year) || (norm != normalizeForCompare(display) && norm != normalizeForCompare(original)) {
				continue
			}
			if candidate.ID != 0 && candidate.ID != r.ID {
				return nil, ctx.Err()
			}
			originalMatches = originalMatches || strings.EqualFold(title, original) || strings.EqualFold(title, display)
			if candidate.ID == 0 {
				r.MediaType = string(parsed.MediaType)
				candidate = r
				winningQuery = query
				originalTitle = original
			}
		}
	}
	if candidate.ID == 0 {
		return nil, ctx.Err()
	}
	winner, err := c.rankResults(ctx, []tmdbSearchResult{candidate}, winningQuery, parsed.Year, parsed.MediaType, true)
	if winner == nil || err != nil {
		return nil, err
	}
	parentConfirmed := false
	if !originalMatches {
		// A dated release folder can independently name the original work.
		// A folder repeating the generated spelling adds no evidence.
		parent := ParseFilename(parsed.ParentDir)
		folder := strings.ToLower(parent.CleanTitle)
		if parent.Year == winner.year && strings.EqualFold(parent.CleanTitle, originalTitle) &&
			reverseSource.MatchString(folder) && !genericParentDirs[folder] && !isScanRootParent(filename, c.mediaRootForFile(filename)) {
			parentConfirmed = normalizeForCompare(folder) != normalizeForCompare(title) &&
				normalizeForCompare(latinToCyrillic(folder)) != normalizeForCompare(winningQuery)
		}
	}
	if !originalMatches && !parentConfirmed {
		aliases, err := c.getAlternativeTitles(ctx, winner.result.ID, parsed.MediaType)
		if err != nil {
			return nil, err
		}
		for _, alias := range aliases {
			if strings.EqualFold(title, strings.TrimSpace(alias)) {
				winner.matchedAlias = alias
				break
			}
		}
		if winner.matchedAlias == "" {
			return nil, ctx.Err()
		}
	}
	info, err := c.fetchRankedDetails(ctx, winner, winningQuery, parsed.Year, parsed.MediaType, filename)
	if err != nil {
		return nil, err
	}
	if info.NeedsReview || !compatibleExactSearchYear(mustAtoi(info.Year), parsed.Year) {
		return nil, ctx.Err()
	}
	if parentConfirmed && (mustAtoi(info.Year) != winner.year || !strings.EqualFold(info.TitleEN, originalTitle)) {
		return nil, ctx.Err()
	}
	utils.LoggerWithTrace(ctx).Info("reverse_spelling_resolved", "query", winningQuery, "tmdb_id", info.TMDBID)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return info, nil
}
