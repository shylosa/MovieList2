package tmdb

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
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
	// rePTNLineWord matches standalone "line" tokens so title words before year/technical markers
	// can be shielded from go-ptn's case-insensitive LiNE audio-tag pattern.
	rePTNLineWord     = regexp.MustCompile(`(?i)\bline\b`)
	rePTNLineAudioTag = regexp.MustCompile(`(?i)^[ ._-]+audio\b`)
	// reLeadingIndexPrefix matches 1-2 digit (or zero-padded 3-digit) collection/playlist numbering
	// only when followed by explicit " - ", ". ", or ") " separators (or zero-padded "01.-.").
	reLeadingIndexPrefix = regexp.MustCompile(`^(0\d{2}|0[1-9]|[1-9][0-9]?)(?:\s+[-–—]\s+|\.\s+|\)\s+|[._]+-[._]+)`)
	// reTrailingPartNumber strips dangling TV/part suffixes such as " -02", " -01", or " - 02".
	reTrailingPartNumber = regexp.MustCompile(`(?:\s+-(?:0[1-9]|[12][0-9])|\s+-\s+0[1-9])$`)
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
	nameForPTN = stripLeadingIndexPrefix(nameForPTN)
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

	// ptnHyphenGuard and ptnLineGuard temporarily shield title-internal hyphens
	// and title-word "Line" from go-ptn's release-group and LiNE audio regexes
	// before year or technical markers.
	const (
		ptnHyphenGuard = '\u2010'
		ptnLineGuard   = '\uE000'
	)
	parseInput = rePTNWebDLRip.ReplaceAllString(parseInput, "WEB-DL")
	parseInput = guardPTNTitleHyphens(parseInput, ptnHyphenGuard)
	parseInput = guardPTNTitleLine(parseInput, ptnLineGuard)

	info, err = ptn.Parse(parseInput)
	if err != nil || info == nil {
		return info, err
	}
	info.Title = strings.ReplaceAll(info.Title, string(ptnHyphenGuard), "-")
	info.Title = strings.ReplaceAll(info.Title, string(ptnLineGuard), "")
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

// guardPTNTitleLine shields genuine title words "Line" before the release
// boundary from go-ptn's case-insensitive LiNE audio regex, while leaving
// "LINE.Audio" and post-year / post-quality LINE audio markers unshielded.
func guardPTNTitleLine(s string, placeholder rune) string {
	matches := rePTNLineWord.FindAllStringIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	boundary := len(s)
	hasYearBoundary := false
	for _, pos := range metadataTokenIndices(s, reYearLike) {
		if pos[0] > 0 && pos[0] < boundary {
			boundary = pos[0]
			hasYearBoundary = true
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
	out.Grow(len(s) + len(matches)*utf8.RuneLen(placeholder))
	pos := 0
	for _, m := range matches {
		start, end := m[0], m[1]
		token := s[start:end]
		shield := start < boundary && !rePTNLineAudioTag.MatchString(s[end:])
		if shield && !hasYearBoundary && boundary < len(s) && (token == "LINE" || token == "LiNE") && hasASCIIlower(s[:start]) {
			// Preserve scene "Movie.LINE.CAMRip" stripping when no year is present.
			shield = false
		}
		out.WriteString(s[pos:start])
		if shield {
			out.WriteByte(token[0])
			out.WriteRune(placeholder)
			out.WriteString(token[1:])
		} else {
			out.WriteString(token)
		}
		pos = end
	}
	out.WriteString(s[pos:])
	return out.String()
}

func hasASCIIlower(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'a' && s[i] <= 'z' {
			return true
		}
	}
	return false
}

// stripLeadingIndexPrefix strips playlist/collection numbering such as
// "01 - Агент Джонни Инглиш", "02. Title", or "1) Title" without touching
// numeric titles like "12 Angry Men", "1917", "300", "2001: A Space Odyssey",
// or "007 - Skyfall".
func stripLeadingIndexPrefix(s string) string {
	trimmed := strings.TrimSpace(s)
	m := reLeadingIndexPrefix.FindStringSubmatchIndex(trimmed)
	if m == nil {
		return s
	}
	numToken := trimmed[m[2]:m[3]]
	if numToken == "007" {
		return s
	}
	// Require zero-padding when matching dot/underscore hyphen separators like "01.-.Title".
	sep := trimmed[m[3]:m[1]]
	if !strings.ContainsAny(sep, " \t") && numToken[0] != '0' {
		return s
	}
	rest := strings.TrimSpace(trimmed[m[1]:])
	if rest == "" {
		return s
	}
	firstRune, _ := utf8.DecodeRuneInString(rest)
	if !titleWordRune(firstRune) {
		return s
	}
	return rest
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
	s = stripTrailingPartNumber(s)
	s = reTrail.ReplaceAllString(s, "")
	s = reSpace.ReplaceAllString(s, " ")
	s = strings.TrimSpace(s)
	return collapseRepeatedTitle(s)
}

func stripTrailingPartNumber(s string) string {
	s = strings.TrimSpace(s)
	loc := reTrailingPartNumber.FindStringIndex(s)
	if loc == nil {
		return s
	}
	prefix := strings.TrimSpace(s[:loc[0]])
	if prefix == "" {
		return s
	}
	return prefix
}

// collapseRepeatedTitle collapses exact duplicated title phrases caused by
// folder+file concatenation (e.g. "Dexter Dexter" -> "Dexter") while preserving
// legitimate short single-word repeats ("La La", "Win Win", "Sing Sing", "Knock Knock")
// and punctuated phrases ("New York, New York").
func collapseRepeatedTitle(s string) string {
	words := strings.Fields(s)
	if len(words) < 2 {
		return s
	}
	half, offset := 0, 0
	switch {
	case len(words)%2 == 0:
		half = len(words) / 2
		offset = half
	case len(words) >= 3 && len(words)%2 == 1 && words[len(words)/2] == "-":
		half = len(words) / 2
		offset = half + 1
	default:
		return s
	}
	letters := 0
	for i := 0; i < half; i++ {
		left, right := words[i], words[offset+i]
		if !strings.EqualFold(left, right) || strings.ContainsAny(left, ",!?") {
			return s
		}
		for _, r := range left {
			if unicode.IsLetter(r) {
				letters++
			}
		}
	}
	if (half == 1 && letters < 6) || (half > 1 && letters < 5) {
		return s
	}
	return strings.Join(words[:half], " ")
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
