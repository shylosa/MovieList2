package tmdb

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"movielist-app/internal/utils"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

var titleFold = cases.Fold()

var (
	englishNTStems = map[string]bool{
		"don": true, "can": true, "won": true, "ain": true,
		"isn": true, "aren": true, "wasn": true, "weren": true,
		"hasn": true, "haven": true, "hadn": true,
		"doesn": true, "didn": true,
		"wouldn": true, "couldn": true, "shouldn": true, "mustn": true,
		"shan": true, "needn": true, "daren": true, "oughtn": true, "mightn": true,
	}
	englishREStems = map[string]bool{
		"you": true, "they": true, "what": true, "who": true,
		"where": true, "how": true, "that": true, "there": true,
	}
	englishVEStems = map[string]bool{
		"i": true, "you": true, "we": true, "they": true,
		"could": true, "would": true, "should": true, "might": true, "must": true,
		"who": true, "what": true, "where": true, "there": true, "that": true,
	}
	englishLLUnambiguousStems = map[string]bool{
		"you": true, "they": true, "that": true, "it": true,
		"who": true, "what": true, "where": true, "there": true,
	}
	englishLLKeepApostropheStems = map[string]bool{
		"i": true, "we": true, "he": true, "she": true,
	}
	englishDUnambiguousStems = map[string]bool{
		"you": true, "they": true,
	}
	englishDKeepApostropheStems = map[string]bool{
		"he": true, "she": true, "we": true,
	}
	nonPossessiveTwoLetterWords = map[string]bool{
		"of": true, "in": true, "on": true, "at": true, "to": true, "by": true,
		"or": true, "as": true, "is": true, "us": true, "vs": true, "mr": true,
		"ms": true, "dr": true, "st": true, "la": true, "le": true, "de": true,
		"el": true, "al": true, "un": true, "no": true, "so": true, "do": true,
		"go": true, "up": true, "we": true, "me": true, "my": true, "be": true,
		"am": true, "an": true, "if": true,
	}
	romanNumeralTokens = map[string]bool{
		"i": true, "ii": true, "iii": true, "iv": true, "v": true,
		"vi": true, "vii": true, "viii": true, "ix": true, "x": true,
		"xi": true, "xii": true, "xiii": true, "xiv": true, "xv": true,
		"xvi": true, "xvii": true, "xviii": true, "xix": true, "xx": true,
	}
	// romanSequelToArabic maps sequel Roman numerals II..X to Arabic 2..10.
	// Standalone "i" is intentionally excluded so English pronoun titles
	// ("I, Robot", "I Am Legend", "I, Tonya") are never distorted.
	romanSequelToArabic = map[string]string{
		"ii": "2", "iii": "3", "iv": "4", "v": "5",
		"vi": "6", "vii": "7", "viii": "8", "ix": "9", "x": "10",
	}
	franchiseGlueWords = map[string]bool{
		"сага":    true,
		"часть":   true,
		"глава":   true,
		"эпизод":  true,
		"епізод":  true,
		"частина": true,
		"saga":    true,
		"part":    true,
		"chapter": true,
		"episode": true,
	}
)

func normalizeForCompare(s string) string {
	runes := []rune(norm.NFC.String(titleFold.String(norm.NFC.String(s))))
	var out strings.Builder
	var separator, usable, hasASCII bool
	for i, r := range runes {
		if strings.ContainsRune("'’‘ʼ＇`", r) {
			if i > 0 && i+1 < len(runes) && titleWordRune(runes[i-1]) && titleWordRune(runes[i+1]) {
				out.WriteByte('\'')
				continue
			}
			separator = out.Len() > 0
			continue
		}
		word := titleWordRune(r)
		if !word && !unicode.IsSymbol(r) {
			separator = out.Len() > 0
			continue
		}
		if separator {
			out.WriteByte(' ')
			separator = false
		}
		out.WriteRune(r)
		if r >= 'a' && r <= 'z' {
			hasASCII = true
		}
		usable = usable || unicode.IsLetter(r) || unicode.IsNumber(r)
	}
	if !usable {
		return ""
	}
	normStr := out.String()
	if !hasASCII {
		return normStr
	}
	return foldEnglishApostrophes(normStr)
}

// foldEnglishApostrophes canonicalizes English contractions and possessives
// across canonical ("hitman's", "don't", "you're"), space-separated ("hitman s",
// "don t", "you re"), and apostrophe-dropped ("hitmans", "dont", "youre") forms
// while keeping ambiguous stems ("we'll"/"well", "she'll"/"shell", "we're"/"were")
// and dotted initialisms ("u s", "s h i e l d", "i d") distinct.
func foldEnglishApostrophes(s string) string {
	if !strings.ContainsRune(s, '\'') && !strings.ContainsRune(s, ' ') {
		return s
	}
	tokens := strings.Fields(s)
	if len(tokens) == 0 {
		return s
	}

	merged := make([]string, 0, len(tokens))
	changed := false
	for i := 0; i < len(tokens); i++ {
		cur := tokens[i]
		if i+1 < len(tokens) && isASCIILowerWord(cur) {
			next := tokens[i+1]
			switch next {
			case "s":
				if len(cur) >= 2 && !nonPossessiveTwoLetterWords[cur] && !startsDottedInitialism(tokens, i+2) {
					merged = append(merged, cur+"s")
					i++
					changed = true
					continue
				}
			case "t":
				if englishNTStems[cur] {
					merged = append(merged, cur+"t")
					i++
					changed = true
					continue
				}
			case "re":
				if englishREStems[cur] {
					merged = append(merged, cur+"re")
					i++
					changed = true
					continue
				}
				if cur == "we" {
					merged = append(merged, "we're")
					i++
					changed = true
					continue
				}
			case "ve":
				if englishVEStems[cur] {
					merged = append(merged, cur+"ve")
					i++
					changed = true
					continue
				}
			case "m":
				if cur == "i" && len(tokens) > 2 {
					merged = append(merged, "im")
					i++
					changed = true
					continue
				}
			case "ll":
				if englishLLUnambiguousStems[cur] {
					merged = append(merged, cur+"ll")
					i++
					changed = true
					continue
				}
				if englishLLKeepApostropheStems[cur] {
					merged = append(merged, cur+"'ll")
					i++
					changed = true
					continue
				}
			case "d":
				if englishDUnambiguousStems[cur] {
					merged = append(merged, cur+"d")
					i++
					changed = true
					continue
				}
				if englishDKeepApostropheStems[cur] {
					merged = append(merged, cur+"'d")
					i++
					changed = true
					continue
				}
			}
		}
		folded := foldApostropheToken(cur)
		if folded != cur {
			changed = true
		}
		merged = append(merged, folded)
	}
	if !changed {
		return s
	}
	return strings.Join(merged, " ")
}

func startsDottedInitialism(tokens []string, idx int) bool {
	if idx >= len(tokens) {
		return false
	}
	tok := tokens[idx]
	return len(tok) == 1 && isASCIILowerWord(tok) && tok != "a" && tok != "i"
}

func foldApostropheToken(tok string) string {
	stem, suffix, ok := strings.Cut(tok, "'")
	if !ok || strings.ContainsRune(suffix, '\'') || !isASCIILowerWord(stem) || !isASCIILowerWord(suffix) {
		return tok
	}
	switch suffix {
	case "s":
		if len(stem) >= 2 {
			return stem + "s"
		}
	case "t":
		if englishNTStems[stem] {
			return stem + "t"
		}
	case "re":
		if englishREStems[stem] {
			return stem + "re"
		}
	case "ve":
		if englishVEStems[stem] {
			return stem + "ve"
		}
	case "m":
		if stem == "i" {
			return "im"
		}
	case "ll":
		if englishLLUnambiguousStems[stem] {
			return stem + "ll"
		}
	case "d":
		if englishDUnambiguousStems[stem] {
			return stem + "d"
		}
	}
	return tok
}

func isASCIILowerWord(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return true
}

// bilingualTitleParts extracts the individual Cyrillic and Latin title segments
// when a parsed title contains both a localized Cyrillic segment and a distinct
// Latin title separated by '-', '/', '|', or a single script boundary.
// Mixed-script single words without a second distinct Latin title (e.g. "SuperАлиби")
// and short acronyms or Roman numerals (e.g. "NBA", "IMAX", "IV", "X") are not split.
func bilingualTitleParts(title string) (string, string) {
	if !utils.HasCyrillic(title) || !hasLatin(title) {
		return "", ""
	}

	var buf strings.Builder
	buf.Grow(len(title) + 8)
	for i := 0; i < len(title); {
		r, size := utf8.DecodeRuneInString(title[i:])
		switch r {
		case '/', '|', '–', '—':
			buf.WriteString(" / ")
		case '-':
			prev, prevSize := utf8.DecodeLastRuneInString(title[:i])
			next, nextSize := utf8.DecodeRuneInString(title[i+size:])
			if prevSize > 0 && nextSize > 0 && titleWordRune(prev) && titleWordRune(next) &&
				((isCyrillic(prev) && unicode.Is(unicode.Latin, next)) || (unicode.Is(unicode.Latin, prev) && isCyrillic(next))) {
				buf.WriteString(" - ")
			} else {
				buf.WriteRune(r)
			}
		default:
			buf.WriteRune(r)
		}
		i += size
	}

	const (
		scriptNone = iota
		scriptCyr
		scriptLat
	)
	tokens := strings.Fields(buf.String())
	if len(tokens) < 2 {
		return "", ""
	}
	scripts := make([]int, len(tokens))
	delims := make([]bool, len(tokens))
	for i, tok := range tokens {
		if isBilingualDelimiterToken(tok) {
			delims[i] = true
			continue
		}
		cyr, lat := utils.HasCyrillic(tok), hasLatin(tok)
		switch {
		case cyr && lat:
			// Allow a stylized mixed-script localized word (such as "SuperАлиби")
			// on the Cyrillic side only when it has a substantial Cyrillic stem;
			// it will still require a separate pure-Latin segment to split.
			if countScriptRunes(tok, isCyrillic) < 3 {
				return "", ""
			}
			scripts[i] = scriptCyr
		case cyr:
			scripts[i] = scriptCyr
		case lat:
			scripts[i] = scriptLat
		}
	}

	firstScript, curScript := scriptNone, scriptNone
	lastFirstIdx, firstSecondIdx := -1, -1
	transitions := 0
	for i, sc := range scripts {
		if sc == scriptNone {
			continue
		}
		if firstScript == scriptNone {
			firstScript, curScript = sc, sc
			lastFirstIdx = i
			continue
		}
		if sc == curScript {
			if transitions == 0 {
				lastFirstIdx = i
			}
			continue
		}
		transitions++
		if transitions > 1 {
			return "", ""
		}
		curScript = sc
		firstSecondIdx = i
	}
	if transitions != 1 || lastFirstIdx < 0 || firstSecondIdx <= lastFirstIdx {
		return "", ""
	}

	delimIdx := -1
	for i := lastFirstIdx + 1; i < firstSecondIdx; i++ {
		if delims[i] {
			delimIdx = i
			break
		}
	}
	var leftTokens, rightTokens []string
	explicitSep := delimIdx >= 0
	if explicitSep {
		leftTokens = tokens[:delimIdx]
		rightTokens = tokens[delimIdx+1:]
	} else {
		leftTokens = tokens[:firstSecondIdx]
		rightTokens = tokens[firstSecondIdx:]
	}

	first := cleanBilingualSegment(strings.Join(leftTokens, " "))
	second := cleanBilingualSegment(strings.Join(rightTokens, " "))
	if first == "" || second == "" {
		return "", ""
	}

	cyrSeg, latSeg := first, second
	if firstScript == scriptLat {
		cyrSeg, latSeg = second, first
	}
	if !validBilingualSegments(cyrSeg, latSeg, explicitSep) {
		return "", ""
	}
	return first, second
}

func isBilingualDelimiterToken(tok string) bool {
	if tok == "" {
		return false
	}
	for _, r := range tok {
		if !strings.ContainsRune("-/|–—", r) {
			return false
		}
	}
	return true
}

func cleanBilingualSegment(s string) string {
	return strings.TrimSpace(strings.Trim(s, "-_/|–— ."))
}

func countScriptRunes(s string, pred func(rune) bool) int {
	n := 0
	for _, r := range s {
		if pred(r) {
			n++
		}
	}
	return n
}

func isAllUpperASCIIWord(s string) bool {
	hasLetter := false
	for _, r := range s {
		if unicode.IsLetter(r) {
			if r < 'A' || r > 'Z' {
				return false
			}
			hasLetter = true
		}
	}
	return hasLetter
}

func validBilingualSegments(cyrSeg, latSeg string, explicitSep bool) bool {
	// Ensure the Latin segment stays pure Latin (never two mixed-script words).
	if utils.HasCyrillic(latSeg) {
		return false
	}
	cyrLetters := countScriptRunes(cyrSeg, isCyrillic)
	latLetters := countScriptRunes(latSeg, func(r rune) bool { return unicode.Is(unicode.Latin, r) })
	minCyr := 4
	if explicitSep {
		minCyr = 3
	}
	if cyrLetters < minCyr {
		return false
	}
	latWords := strings.Fields(latSeg)
	if len(latWords) == 0 {
		return false
	}
	if len(latWords) == 1 {
		word := strings.Trim(latWords[0], ".,!?:;'\"()")
		if romanNumeralTokens[strings.ToLower(word)] {
			return false
		}
		if isAllUpperASCIIWord(word) && latLetters <= 4 {
			return false
		}
		if latLetters < 4 && !(explicitSep && latLetters >= 3 && !isAllUpperASCIIWord(word)) {
			return false
		}
		return true
	}
	return latLetters >= 4
}

func titleWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsMark(r) || unicode.IsNumber(r)
}

func significantRunes(s string) int {
	count := 0
	for _, r := range s {
		if r != ' ' {
			count++
		}
	}
	return count
}

func containsTitleTokens(title, part string) bool {
	return part != "" && strings.Contains(" "+title+" ", " "+part+" ")
}

// canonicalizeSequelNumerals converts non-leading Roman sequel numerals (II..X)
// in an already normalized title into Arabic numerals (2..10). Standalone "i"
// and leading tokens (such as "V for Vendetta", "X-Men", "X") are never altered.
func canonicalizeSequelNumerals(norm string) string {
	if !strings.ContainsRune(norm, ' ') {
		return norm
	}
	tokens := strings.Fields(norm)
	if len(tokens) < 2 {
		return norm
	}
	changed := false
	for i := 1; i < len(tokens); i++ {
		if arabic, ok := romanSequelToArabic[tokens[i]]; ok {
			tokens[i] = arabic
			changed = true
		}
	}
	if !changed {
		return norm
	}
	return strings.Join(tokens, " ")
}

// matchesWithoutFranchiseGlue reports whether two canonicalized titles match
// identically after ignoring optional franchise connector tokens present on
// only one side, while keeping at least two remaining tokens (including letters).
func matchesWithoutFranchiseGlue(a, b string) bool {
	toksA, toksB := strings.Fields(a), strings.Fields(b)
	remA, removedA := stripFranchiseGlueWords(toksA)
	remB, removedB := stripFranchiseGlueWords(toksB)
	if (removedA > 0) == (removedB > 0) {
		return false
	}
	if len(remA) < 2 || len(remA) != len(remB) {
		return false
	}
	hasLetter := false
	for i := range remA {
		if remA[i] != remB[i] {
			return false
		}
		if !hasLetter && tokenHasLetter(remA[i]) {
			hasLetter = true
		}
	}
	return hasLetter
}

func stripFranchiseGlueWords(tokens []string) ([]string, int) {
	out := make([]string, 0, len(tokens))
	removed := 0
	for _, tok := range tokens {
		if franchiseGlueWords[tok] {
			removed++
			continue
		}
		out = append(out, tok)
	}
	return out, removed
}

// matchesIgnoringSubtitledSequelMarker reports whether two canonicalized titles
// differ only by a single internal sequel marker (2..10, covering Arabic 2..9
// and Roman II..X) between franchise and subtitle words, with at least 3 shared
// content words so bare numbered sequels never match originals.
func matchesIgnoringSubtitledSequelMarker(a, b string) bool {
	toksA, toksB := strings.Fields(a), strings.Fields(b)
	longer, shorter := toksA, toksB
	if len(toksB) == len(toksA)+1 {
		longer, shorter = toksB, toksA
	} else if len(toksA) != len(toksB)+1 {
		return false
	}
	if len(shorter) < 3 {
		return false
	}
	diffIdx := -1
	for i, j := 0, 0; i < len(longer); i++ {
		if j < len(shorter) && longer[i] == shorter[j] {
			j++
			continue
		}
		if diffIdx >= 0 {
			return false
		}
		diffIdx = i
	}
	// The extra sequel marker must sit strictly between franchise and subtitle
	// words (never leading and never trailing like a bare sequel number).
	if diffIdx <= 0 || diffIdx >= len(longer)-1 {
		return false
	}
	if !isSequelMarkerToken(longer[diffIdx]) {
		return false
	}
	contentWords := 0
	for _, tok := range shorter {
		if tokenHasLetter(tok) && !franchiseGlueWords[tok] {
			contentWords++
		}
	}
	return contentWords >= 3
}

func isSequelMarkerToken(tok string) bool {
	switch tok {
	case "2", "3", "4", "5", "6", "7", "8", "9", "10":
		return true
	default:
		return false
	}
}

func tokenHasLetter(tok string) bool {
	for _, r := range tok {
		if unicode.IsLetter(r) {
			return true
		}
	}
	return false
}

// Same greedy matching, integer transpositions and prefix bonus as the pinned
// smetrics implementation, with code points as the unit throughout.
func runeJaroWinkler(left, right string) float64 {
	const boostThreshold, prefixSize = 0.7, 4
	a, b := []rune(left), []rune(right)
	if len(a) == 0 || len(b) == 0 {
		if len(a) == len(b) {
			return 1
		}
		return 0
	}
	window := max(0, max(len(a), len(b))/2-1)
	matchedA, matchedB := make([]bool, len(a)), make([]bool, len(b))
	var matches float64
	for i, symbol := range a {
		for j := max(0, i-window); j <= min(len(b)-1, i+window); j++ {
			if !matchedB[j] && symbol == b[j] {
				matchedA[i], matchedB[j] = true, true
				matches++
				break
			}
		}
	}
	if matches == 0 {
		return 0
	}
	unaligned, j := 0, 0
	for i, matched := range matchedA {
		if !matched {
			continue
		}
		for !matchedB[j] {
			j++
		}
		if a[i] != b[j] {
			unaligned++
		}
		j++
	}
	jaro := (matches/float64(len(a)) + matches/float64(len(b)) + (matches-float64(unaligned/2))/matches) / 3
	if jaro <= boostThreshold {
		return jaro
	}
	prefix := 0
	for prefix < min(prefixSize, len(a), len(b)) && a[prefix] == b[prefix] {
		prefix++
	}
	return jaro + 0.1*float64(prefix)*(1-jaro)
}
