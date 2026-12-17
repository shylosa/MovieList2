package tmdb

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"movielist-app/internal/utils"

	ptn "github.com/razsteinmetz/go-ptn"
)

// reSeason — детектор серіальних маркерів що go-ptn пропускає:
// S07 (без епізоду), Season 3, сезон
var (
	reSeason           = regexp.MustCompile(`(?i)(?:s\d{1,3}e\d{1,4}|\d{1,3}x\d{1,4}|s\d{1,3}|e\d{1,4}|(?:season|episode|сезон|серія|серия)[ ._-]+\d{1,4}|\d{1,3}[ ._-]+(?:сезон|серія|серия))`)
	reReleaseGroupTV   = regexp.MustCompile(`(?i)[ ._\[(-]+r[ ._-]*g[ ._-]+[\pL\pN_-]+.*$`)
	rePunctFallback    = regexp.MustCompile(`[._]`)
	reSpaceFallback    = regexp.MustCompile(`\s{2,}`)
	yearZeroReplacer   = strings.NewReplacer("O", "0", "О", "0", "o", "0", "о", "0")
	reYearLike         = regexp.MustCompile(`(?:19\d{2}|20\d{2}|2[OoОо]\d{2})`)
	reLeadingTitleYear = regexp.MustCompile(`^(\pN+)(?:[ ._-]+|$)`)
	reOnlyDigits       = regexp.MustCompile(`^\pN+$`)
	// reLangTag — знімає мовні теги виду [2xUkr,Eng] або [UKR_ENG] перед go-ptn.
	// Без цього go-ptn плутає "2x" з лічильником сезону/епізоду і ставить IsMovie=false.
	reLangTag = regexp.MustCompile(`(?i)\[\d*x?(?:Ukr|Eng|Rus|UA|EN|RU|UKR|ENG|RUS|DUB|VO|MVO|LF|MULTI)[^\]]*\]`)
	// reNakedLang — знімає мовні лічильники без дужок (напр. 3xRus, 2xUkr) перед go-ptn.
	// Без цього go-ptn бачить "3x" як ознаку серіалу і ставить IsMovie=false.
	reNakedLang = regexp.MustCompile(`(?i)\b\d+x(?:Rus|Ukr|Eng|UA|EN|RU)\b`)
	// reParserExt strips standard video containers before go-ptn without changing scanner.videoExts.
	reParserExt = regexp.MustCompile(`(?i)\.(mkv|mp4|avi|mov|m4v|webm|wmv|ts|m2ts|mpg|mpeg|flv)$`)
	// reLeadingPTNCountry guards against go-ptn's countryre panic on 2-letter "US"/"UK" titles.
	reLeadingPTNCountry = regexp.MustCompile(`^(US|UK)(?:$|[^[:alnum:]])`)
	// rePTNWebDLRip normalizes WEB-DLRip to WEB-DL for go-ptn, which only recognizes WEB-DL/WEBRip
	// and would otherwise split "-DLRip" as a release group and leave a trailing ".WEB" in Title.
	rePTNWebDLRip = regexp.MustCompile(`(?i)\bWEB[ ._-]?DLRip\b`)
)

// reIMDB — детектор IMDb ID (tt1234567)
var reTMDB = regexp.MustCompile(`(?i)\{tmdb-(?:(movie|tv)-)?([1-9][0-9]*)\}`)

var reIMDB = regexp.MustCompile(`(?i)tt\d{7,10}`)

// StripVideoExt trims surrounding whitespace and iteratively strips trailing
// video container extensions while preserving non-extension suffixes like .2026 or .E.
func StripVideoExt(value string) string {
	s := strings.TrimSpace(value)
	for {
		trimmed := reParserExt.ReplaceAllString(s, "")
		if trimmed == s {
			return s
		}
		s = strings.TrimSpace(trimmed)
	}
}

// ParseFilename приймає шлях або назву файла чи папки, а також текстову назву.
func ParseFilename(fullPath string) ParsedFile {
	name := StripVideoExt(filepath.Base(fullPath))

	result := ParsedFile{
		OriginalName: name,
		ParentDir:    filepath.Base(filepath.Dir(fullPath)),
	}

	parentPath := filepath.Dir(fullPath)
	if isSeasonFolder(result.ParentDir) {
		parentPath = filepath.Dir(parentPath)
	}
	basenameIDs, parentIDs := imdbIDs(name), imdbIDs(filepath.Dir(fullPath))
	switch {
	case len(basenameIDs) == 1:
		result.IMDBID = basenameIDs[0]
	case len(basenameIDs) == 0 && len(parentIDs) == 1:
		result.IMDBID = parentIDs[0]
	}
	result.ConflictingIDs = len(basenameIDs) > 1 || len(basenameIDs) == 0 && len(parentIDs) > 1
	if len(basenameIDs) == 1 {
		for _, id := range imdbIDs(filepath.Base(parentPath)) {
			if id != result.IMDBID {
				result.ConflictingIDs = true
			}
		}
	}
	for _, marker := range reTMDB.FindAllStringSubmatch(name+" "+filepath.Base(parentPath), -1) {
		id, err := strconv.Atoi(marker[2])
		kind := MediaType(strings.ToLower(marker[1]))
		if err != nil || (result.TMDBID > 0 && result.TMDBID != id) ||
			(result.TMDBType != "" && kind != "" && result.TMDBType != kind) {
			result.ConflictingIDs = true
		}
		result.TMDBID = id
		if kind != "" {
			result.TMDBType = kind
		}
	}

	nameForPTN := reLangTag.ReplaceAllString(reTMDB.ReplaceAllString(name, " "), "")
	nameForPTN = reNakedLang.ReplaceAllString(nameForPTN, "")
	nameForPTN = stripMetadataTokens(nameForPTN, reIMDB)
	seasonMarkers := metadataTokenIndices(nameForPTN, reSeason)
	result.StrictTV = len(seasonMarkers) > 0 || isSeasonFolder(result.ParentDir)
	if len(seasonMarkers) > 0 {
		markerEnd := seasonMarkers[0][1]
		nameForPTN = nameForPTN[:markerEnd] + reReleaseGroupTV.ReplaceAllString(nameForPTN[markerEnd:], "")
	}
	nameForPTN = strings.TrimSpace(stripMetadataTokens(nameForPTN, reSeason))
	nameForPTN = trimTechnicalReleaseTail(nameForPTN)
	if len(seasonMarkers) > 0 {
		nameForPTN = cleanString(nameForPTN)
	}
	if reOnlyDigits.MatchString(nameForPTN) {
		result.CleanTitle, result.TitleLang = nameForPTN, TitleLangLatin
		result.MediaType = MediaTypeMovie
		if result.StrictTV {
			result.MediaType = MediaTypeTV
		}
		return result
	}

	searchName := normalizeYearLikeTokens(cleanString(nameForPTN))
	leadingTitle := reLeadingTitleYear.FindStringSubmatch(strings.TrimSpace(cleanString(nameForPTN)))

	manualYear := 0
	maxAllowedYear := time.Now().Year() + 1 // +1 для ранніх WEB-релізів/анонсів

	years := metadataTokenIndices(searchName, reYear)
	for _, position := range years {
		token := searchName[position[0]:position[1]]
		if position[0] == 0 && len(leadingTitle) > 0 && leadingTitle[1] == token {
			continue
		}
		y := mustAtoi(token)
		if y > 1900 && y <= maxAllowedYear {
			if manualYear == 0 {
				manualYear = y
			} else if manualYear != y {
				result.YearUncertain = true
			}
		}
	}

	// go-ptn may retain a container in Title or panic on 2-letter "US"/"UK" titles.
	info, err := safePTNParse(nameForPTN)
	result.MediaType = MediaTypeMovie
	if result.StrictTV || (info != nil && (!info.IsMovie || info.Season > 0)) {
		result.MediaType = MediaTypeTV
	}
	result.Year = manualYear
	if err != nil || info == nil {
		result.CleanTitle = cleanFallback(nameForPTN)
		result.YearUncertain = manualYear > 0
		result.TitleLang = detectLanguage(result.CleanTitle)
		return result
	}

	title := info.Title
	if info.Year > 1900 && info.Year <= maxAllowedYear && info.Year != 2000 && info.Year != mustAtoi(firstTitleToken(leadingTitle)) {
		if result.Year != 0 && result.Year != info.Year {
			result.YearUncertain = true
		}
		result.Year = info.Year
	}
	if info.Year > maxAllowedYear {
		yearToken := strconv.Itoa(info.Year)
		if strings.HasSuffix(searchName, " "+yearToken) && !containsTitleTokens(normalizeForCompare(title), yearToken) {
			title = strings.TrimSpace(title + " " + yearToken)
		}
	}

	// 🔴 ХІРУРГІЧНЕ ВТРУЧАННЯ: Якщо go-ptn не розпізнав рік через друкарську помилку (напр. "2O09"),
	// він залишає його в Title. Вичищаємо його.
	if manualYear > 0 {
		words := strings.Fields(title)
		if len(words) > 0 {
			lastWord := words[len(words)-1]
			// Перевіряємо чи останнє слово після нормалізації нулів відповідає знайденому року
			if mustAtoi(normalizeYearLikeTokens(lastWord)) == manualYear {
				title = strings.TrimSuffix(title, lastWord)
				title = strings.TrimSpace(title)
			}
		}
	}

	title = cleanResidual(title)
	if result.StrictTV && manualYear > 0 {
		words := strings.Fields(cleanString(title))
		if len(words) > 2 && strings.EqualFold(words[len(words)-1], "D") && mustAtoi(normalizeYearLikeTokens(words[len(words)-2])) == manualYear {
			title = strings.Join(words[:len(words)-2], " ")
		}
	}
	if len(leadingTitle) > 0 && !strings.HasPrefix(title+" ", leadingTitle[1]+" ") {
		title = strings.TrimSpace(leadingTitle[1] + " " + title)
	}
	// A year-like token retained in the parsed title is ambiguous release evidence.
	if result.Year > 0 {
		result.YearUncertain = result.YearUncertain ||
			containsTitleTokens(normalizeForCompare(normalizeYearLikeTokens(title)), strconv.Itoa(result.Year))
	}
	result.CleanTitle = strings.TrimSpace(title)
	result.TitleLang = detectLanguage(result.CleanTitle)

	return result
}

// safePTNParse guards ptn.Parse against go-ptn's countryre slice panic on
// 2-character "US"/"UK" tokens and recovers any unexpected upstream panic.
func safePTNParse(name string) (info *ptn.TorrentInfo, err error) {
	defer func() {
		if r := recover(); r != nil {
			info = nil
			err = fmt.Errorf("go-ptn panic: %v", r)
		}
	}()

	trimmed := strings.TrimSpace(name)
	parseInput := name
	var guardedPrefix string
	if m := reLeadingPTNCountry.FindStringSubmatch(trimmed); len(m) > 1 {
		guardedPrefix = m[1]
		parseInput = strings.ToLower(guardedPrefix) + trimmed[len(guardedPrefix):]
	}

	// ptnHyphenGuard temporarily shields title-internal hyphens from go-ptn's
	// release-group regex before year or technical markers.
	const ptnHyphenGuard = '\u2010'
	parseInput = rePTNWebDLRip.ReplaceAllString(parseInput, "WEB-DL")
	parseInput = guardPTNTitleHyphens(parseInput, ptnHyphenGuard)

	info, err = ptn.Parse(parseInput)
	if err != nil || info == nil {
		return info, err
	}
	info.Title = strings.ReplaceAll(info.Title, string(ptnHyphenGuard), "-")
	if guardedPrefix == "" {
		return info, nil
	}

	lowerPrefix := strings.ToLower(guardedPrefix)
	if strings.HasPrefix(strings.ToLower(info.Title), lowerPrefix) {
		rest := info.Title[len(guardedPrefix):]
		if rest == "" || !isASCIIAlphaNum(rest[0]) {
			info.Title = guardedPrefix + rest
		}
	}
	return info, nil
}

func isASCIIAlphaNum(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// guardPTNTitleHyphens replaces title-internal hyphens with a non-ASCII hyphen
// placeholder so go-ptn's trailing release-group regex does not truncate
// hyphenated titles such as "The Change-Up" or "Shang-Chi..." before year or
// technical markers.
func guardPTNTitleHyphens(s string, placeholder rune) string {
	if !strings.ContainsRune(s, '-') {
		return s
	}
	boundary := len(s)
	for _, pos := range metadataTokenIndices(s, reYearLike) {
		if pos[0] > 0 && pos[0] < boundary {
			boundary = pos[0]
			break
		}
	}
	for _, idx := range [][]int{
		firstTechnicalMarker(s),
		reAudio.FindStringIndex(s),
		reRelease.FindStringIndex(s),
	} {
		if idx != nil && idx[0] < boundary {
			boundary = idx[0]
		}
	}

	var out strings.Builder
	out.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == '-' && i < boundary && i > 0 && i+size < len(s) {
			prev, _ := utf8.DecodeLastRuneInString(s[:i])
			next, _ := utf8.DecodeRuneInString(s[i+size:])
			if titleWordRune(prev) && titleWordRune(next) {
				if boundary < len(s) || strings.ContainsAny(s[i+size:], " .") {
					out.WriteRune(placeholder)
					i += size
					continue
				}
			}
		}
		out.WriteRune(r)
		i += size
	}
	return out.String()
}

func firstTitleToken(match []string) string {
	if len(match) > 0 {
		return match[1]
	}
	return ""
}

func isSeasonFolder(name string) bool {
	name = strings.TrimSpace(name)
	return len(metadataTokenIndices(name, reSeason)) > 0 && normalizeForCompare(stripMetadataTokens(name, reSeason)) == ""
}

// normalizeYearLikeTokens виправляє O/o/О/о лише у чотиризначному токені року.
// Звичайні слова на кшталт Room або Doctor залишаються незмінними.
func normalizeYearLikeTokens(s string) string {
	tokens := metadataTokenIndices(s, reYearLike)
	for i := len(tokens) - 1; i >= 0; i-- {
		start, end := tokens[i][0], tokens[i][1]
		s = s[:start] + yearZeroReplacer.Replace(s[start:end]) + s[end:]
	}
	return s
}

func metadataTokenIndices(s string, pattern *regexp.Regexp) [][]int {
	var tokens [][]int
	for _, match := range pattern.FindAllStringIndex(s, -1) {
		left, _ := utf8.DecodeLastRuneInString(s[:match[0]])
		right, _ := utf8.DecodeRuneInString(s[match[1]:])
		if !titleWordRune(left) && !titleWordRune(right) {
			tokens = append(tokens, match)
		}
	}
	return tokens
}

func stripMetadataTokens(s string, pattern *regexp.Regexp) string {
	var out strings.Builder
	start := 0
	for _, match := range metadataTokenIndices(s, pattern) {
		out.WriteString(s[start:match[0]])
		out.WriteByte(' ')
		start = match[1]
	}
	out.WriteString(s[start:])
	return out.String()
}

func imdbIDs(path string) []string {
	var ids []string
	seen := make(map[string]bool)
	for _, match := range metadataTokenIndices(path, reIMDB) {
		id := strings.ToLower(path[match[0]:match[1]])
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	return ids
}

// --- ОПТИМІЗАЦІЯ: Регулярки скомпільовані один раз при запуску ---
var (
	reResidual      = regexp.MustCompile(`(?i)\b(ELEKTRI4KA|UNIONGANG|NNM-?Club|MegaPeer|stalkerok|new-team|HELLYWOOD|MIXTV|HRIME|HDClub|LineFilm|grab777|vitolinform|ivanes|seleZen|JNS82|Dalemake|R\.G\.Resident|lexx256|Jaskier|Hurtom|Open[ ._-]*Matte)\b`)
	reDubbingStudio = regexp.MustCompile(`(?i)(?:LostFilm(?:[ ._-]+TV)?|CasStudio|NewStudio|AlexFilm|HDRezka(?:[ ._-]+Studio)?|Jaskier|ColdFilm|BaibaKo(?:[ ._-]+TV)?|Kubik[ ._-]+v[ ._-]+Kube|Кубик[ ._-]+в[ ._-]+Кубе|ViruseProject|IdeaFilm)`)
	reLang          = regexp.MustCompile(`(?i)\b(Ukr|Eng|Rus|RUS|DUB|VO|MVO|LF|WEB[ ._-]*(?:DL(?:Rip)?|Rip))\b`)
	reTrail         = regexp.MustCompile(`[\s\-_\[(\.,•:()\]]+$`)
	reSpace         = regexp.MustCompile(`\s{2,}`)
)

// cleanResidual — видаляє хвости, які go-ptn не знає
func cleanResidual(s string) string {
	s = strings.ReplaceAll(s, "`", "'")
	s = reResidual.ReplaceAllString(s, "")
	s = stripMetadataTokens(s, reDubbingStudio)
	s = reLang.ReplaceAllString(s, "")
	s = reTrail.ReplaceAllString(s, "")
	s = reSpace.ReplaceAllString(s, " ")
	return strings.TrimSpace(s)
}

// cleanFallback — мінімальне очищення якщо go-ptn впав
func cleanFallback(name string) string {
	s := rePunctFallback.ReplaceAllString(name, " ")
	return strings.TrimSpace(reSpaceFallback.ReplaceAllString(s, " "))
}

// detectLanguage визначає мову назви (кирилиця або латиниця)
func detectLanguage(s string) TitleLanguage {
	if utils.HasCyrillic(s) {
		return TitleLangCyrillic
	}
	return TitleLangLatin
}

// isCyrillic перевіряє чи є руна кириличною.
func isCyrillic(r rune) bool {
	return utils.IsCyrillic(r)
}
