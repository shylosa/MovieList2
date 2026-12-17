package tmdb

import (
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

var titleFold = cases.Fold()

func normalizeForCompare(s string) string {
	runes := []rune(norm.NFC.String(titleFold.String(norm.NFC.String(s))))
	var out strings.Builder
	var separator, usable bool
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
		usable = usable || unicode.IsLetter(r) || unicode.IsNumber(r)
	}
	if !usable {
		return ""
	}
	return out.String()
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
