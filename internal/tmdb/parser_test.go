package tmdb

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestParseFilename(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected ParsedFile
	}{
		{
			name:  "Стандартний фільм з роком",
			input: "D:/Movies/Inception.2010.1080p.mkv",
			expected: ParsedFile{
				OriginalName: "Inception.2010.1080p",
				CleanTitle:   "Inception",
				Year:         2010,
				MediaType:    MediaTypeMovie,
				TitleLang:    TitleLangLatin,
				ParentDir:    "Movies",
			},
		},
		{
			name:  "Серіал стандартний",
			input: "Rick.and.Morty.S07E05.WEBRip.mkv",
			expected: ParsedFile{
				OriginalName: "Rick.and.Morty.S07E05.WEBRip",
				CleanTitle:   "Rick and Morty",
				StrictTV:     true,
				MediaType:    MediaTypeTV,
				TitleLang:    TitleLangLatin,
			},
		},
		{
			name:  "Складний випадок: Серіал маркер НА ПОЧАТКУ",
			input: "S02E04.The.Boys.1080p.mkv",
			expected: ParsedFile{
				OriginalName: "S02E04.The.Boys.1080p",
				CleanTitle:   "The Boys",
				StrictTV:     true,
				MediaType:    MediaTypeTV,
				TitleLang:    TitleLangLatin,
			},
		},
		{
			name:  "Захист від go-ptn: рік через 'O' та інше сміття",
			input: "Avatar.2O09.BDRip.2000Mb.mkv", // 'O' замість нуля, 2000 як розмір
			expected: ParsedFile{
				OriginalName: "Avatar.2O09.BDRip.2000Mb",
				CleanTitle:   "Avatar",
				Year:         2009, // Має витягнути 2009, а не 2000
				MediaType:    MediaTypeMovie,
				TitleLang:    TitleLangLatin,
			},
		},
		{
			name:  "Кирилиця та IMDB ID",
			input: "C:/Downloads/tt1375666/Початок.2010.mkv",
			expected: ParsedFile{
				OriginalName: "Початок.2010",
				CleanTitle:   "Початок",
				Year:         2010,
				MediaType:    MediaTypeMovie,
				TitleLang:    TitleLangCyrillic,
				IMDBID:       "tt1375666",
				ParentDir:    "tt1375666",
			},
		},
		// Cases for naked language counters (BUG-03)
		{
			name:  "3xRus without brackets should be removed",
			input: "D:/Movies/Fracture.2007.1080p.BluRay.3xRus.Eng.HDCLUB.720.mp4",
			expected: ParsedFile{
				OriginalName: "Fracture.2007.1080p.BluRay.3xRus.Eng.HDCLUB.720",
				CleanTitle:   "Fracture",
				Year:         2007,
				MediaType:    MediaTypeMovie,
				TitleLang:    TitleLangLatin,
			},
		},
		{
			name:  "2xUkr without brackets should be removed",
			input: "D:/Movies/Film.Title.2xUkr.Eng.2021.mkv",
			expected: ParsedFile{
				OriginalName: "Film.Title.2xUkr.Eng.2021",
				CleanTitle:   "Film Title",
				Year:         2021,
				MediaType:    MediaTypeMovie,
				TitleLang:    TitleLangLatin,
			},
		},
		{
			name:  "Open Matte release marker should be removed",
			input: "Fracture.Open.Matte.2007.WEB-DLRip.by.Seven.avi",
			expected: ParsedFile{
				OriginalName: "Fracture.Open.Matte.2007.WEB-DLRip.by.Seven",
				CleanTitle:   "Fracture",
				Year:         2007,
				MediaType:    MediaTypeMovie,
				TitleLang:    TitleLangLatin,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseFilename(tt.input)

			// Ігноруємо ParentDir для тестів де він не заданий явно
			if tt.expected.ParentDir == "" {
				got.ParentDir = ""
			}

			if !reflect.DeepEqual(got, tt.expected) {
				t.Errorf("\nОтримано: %+v\nОчікувано: %+v", got, tt.expected)
			}
		})
	}
}

func TestR13AParseFilenameExtensions(t *testing.T) {
	tests := []struct {
		input, original, title string
		year                   int
		mediaType              MediaType
		lang                   TitleLanguage
		parent, imdb           string
	}{
		{"Охрана звёзд.mkv", "Охрана звёзд", "Охрана звёзд", 0, MediaTypeMovie, TitleLangCyrillic, ".", ""},
		{"Охрана звёзд.2026.mkv", "Охрана звёзд.2026", "Охрана звёзд", 2026, MediaTypeMovie, TitleLangCyrillic, ".", ""},
		{"Охрана звёзд.1080p.mkv", "Охрана звёзд.1080p", "Охрана звёзд", 0, MediaTypeMovie, TitleLangCyrillic, ".", ""},
		{"Охрана звёзд.2026.1080p.mkv", "Охрана звёзд.2026.1080p", "Охрана звёзд", 2026, MediaTypeMovie, TitleLangCyrillic, ".", ""},
		{"Film.mp4", "Film", "Film", 0, MediaTypeMovie, TitleLangLatin, ".", ""},
		{"Film.2024.avi", "Film.2024", "Film", 2024, MediaTypeMovie, TitleLangLatin, ".", ""},
		{"Film.mov", "Film", "Film", 0, MediaTypeMovie, TitleLangLatin, ".", ""},
		{"Film.MKV", "Film", "Film", 0, MediaTypeMovie, TitleLangLatin, ".", ""},
		{"Film.Mp4", "Film", "Film", 0, MediaTypeMovie, TitleLangLatin, ".", ""},
		{"Mr. & Mrs. Smith.mkv", "Mr. & Mrs. Smith", "Mr. & Mrs. Smith", 0, MediaTypeMovie, TitleLangLatin, ".", ""},
		{"Dr. Strangelove.1964.mkv", "Dr. Strangelove.1964", "Dr. Strangelove", 1964, MediaTypeMovie, TitleLangLatin, ".", ""},
		{"WALL.E.2008.mkv", "WALL.E.2008", "WALL E", 2008, MediaTypeMovie, TitleLangLatin, ".", ""},
		{"Назва.2026", "Назва.2026", "Назва", 2026, MediaTypeMovie, TitleLangCyrillic, ".", ""},
		{"Назва", "Назва", "Назва", 0, MediaTypeMovie, TitleLangCyrillic, ".", ""},
		{"Mr. & Mrs. Smith", "Mr. & Mrs. Smith", "Mr. & Mrs. Smith", 0, MediaTypeMovie, TitleLangLatin, ".", ""},
		{"Dr. Strangelove", "Dr. Strangelove", "Dr. Strangelove", 0, MediaTypeMovie, TitleLangLatin, ".", ""},
		{"WALL.E", "WALL.E", "WALL E", 0, MediaTypeMovie, TitleLangLatin, ".", ""},
		{"Movies/Назва.2026", "Назва.2026", "Назва", 2026, MediaTypeMovie, TitleLangCyrillic, "Movies", ""},
		{"Shows/S01E01.The.Boys.mkv", "S01E01.The.Boys", "The Boys", 0, MediaTypeTV, TitleLangLatin, "Shows", ""},
		{"Shows/The.Rookie.S07.mkv", "The.Rookie.S07", "The Rookie", 0, MediaTypeTV, TitleLangLatin, "Shows", ""},
		{"Movies/TT1375666/Початок.2010.mkv", "Початок.2010", "Початок", 2010, MediaTypeMovie, TitleLangCyrillic, "TT1375666", "tt1375666"},
		{"Film.Title.2xUkr.[2xUkr,Eng].2021.mkv", "Film.Title.2xUkr.[2xUkr,Eng].2021", "Film Title", 2021, MediaTypeMovie, TitleLangLatin, ".", ""},
		{"Fracture.Open.Matte.2007.WEB-DLRip.by.Seven.avi", "Fracture.Open.Matte.2007.WEB-DLRip.by.Seven", "Fracture", 2007, MediaTypeMovie, TitleLangLatin, ".", ""},
		{"Once.Upon.a.Time", "Once.Upon.a.Time", "Once Upon a Time", 0, MediaTypeMovie, TitleLangLatin, ".", ""},
		{"Movies/Далека планета.mov", "Далека планета", "Далека планета", 0, MediaTypeMovie, TitleLangCyrillic, "Movies", ""},
		{"Назва.2О26", "Назва.2О26", "Назва", 2026, MediaTypeMovie, TitleLangCyrillic, ".", ""},
		{"Shows/The.Rookie.S07", "The.Rookie.S07", "The Rookie", 0, MediaTypeTV, TitleLangLatin, "Shows", ""},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			want := ParsedFile{
				OriginalName: tt.original, CleanTitle: tt.title, Year: tt.year,
				MediaType: tt.mediaType, TitleLang: tt.lang, ParentDir: tt.parent, IMDBID: tt.imdb, StrictTV: tt.mediaType == MediaTypeTV,
			}
			got := ParseFilename(tt.input)
			observation, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			t.Logf("R13A parse %s", observation)
			if got != want {
				t.Errorf("ParseFilename(%q) = %+v; want %+v", tt.input, got, want)
			}
		})
	}
}

func TestCorrectMixedQuery(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"Рік і Морті", "Рік і Морті"},           // Чиста кирилиця
		{"Rick and Morty", "Rick and Morty"},     // Чиста латиниця
		{"Сhеrnobyl", "Chernobyl"},               // Латиниця з вкрапленнями кириличних 'С' та 'е'
		{"Дoм кoнца времён", "Дом конца времён"}, // Кирилиця з латинськими 'o'
	}

	for _, tt := range tests {
		if got := correctMixedQuery(tt.input); got != tt.expected {
			t.Errorf("Для %q очікувано %q, отримано %q", tt.input, tt.expected, got)
		}
	}
}

func TestNormalizeYearLikeTokens(t *testing.T) {
	for _, input := range []string{"Iz.Tmy.2O16.mkv", "Iz.Tmy.2o16.mkv", "Iz.Tmy.2О16.mkv", "Iz.Tmy.2о16.mkv"} {
		parsed := ParseFilename(input)
		if parsed.Year != 2016 {
			t.Errorf("ParseFilename(%q).Year = %d; want 2016", input, parsed.Year)
		}
	}

	for _, word := range []string{"Room", "Doctor", "Oppenheimer"} {
		if got := normalizeYearLikeTokens(word); got != word {
			t.Errorf("normalizeYearLikeTokens(%q) = %q; want unchanged", word, got)
		}
	}
	if got := ParseFilename("Film.2O99.mkv").Year; got != 0 {
		t.Errorf("invalid future year parsed as %d; want 0", got)
	}
}

func TestSafePTNParseCountryAndExtendedContainers(t *testing.T) {
	tests := []struct {
		name          string
		input         string
		wantOriginal  string
		wantTitle     string
		wantYear      int
		wantMediaType MediaType
		wantUncertain bool
	}{
		{
			name:          "US release does not panic in go-ptn",
			input:         "US.2019.1080p.BluRay.mkv",
			wantOriginal:  "US.2019.1080p.BluRay",
			wantTitle:     "US",
			wantYear:      2019,
			wantMediaType: MediaTypeMovie,
		},
		{
			name:          "UK release does not panic in go-ptn",
			input:         "UK.2020.WEB-DL.mkv",
			wantOriginal:  "UK.2020.WEB-DL",
			wantTitle:     "UK",
			wantYear:      2020,
			wantMediaType: MediaTypeMovie,
		},
		{
			name:          "standalone US title",
			input:         "US.mkv",
			wantOriginal:  "US",
			wantTitle:     "US",
			wantYear:      0,
			wantMediaType: MediaTypeMovie,
		},
		{
			name:          "multi-word title starting with US preserves case",
			input:         "US.Marshals.1998.1080p.mkv",
			wantOriginal:  "US.Marshals.1998.1080p",
			wantTitle:     "US Marshals",
			wantYear:      1998,
			wantMediaType: MediaTypeMovie,
		},
		{
			name:          "extended video container m4v stripped",
			input:         "The Death of Robin Hood.m4v",
			wantOriginal:  "The Death of Robin Hood",
			wantTitle:     "The Death of Robin Hood",
			wantYear:      0,
			wantMediaType: MediaTypeMovie,
		},
		{
			name:          "double video extension stripped iteratively",
			input:         "The Death of Robin Hood.mkv.mkv",
			wantOriginal:  "The Death of Robin Hood",
			wantTitle:     "The Death of Robin Hood",
			wantYear:      0,
			wantMediaType: MediaTypeMovie,
		},
		{
			name:          "Mr and Mrs Smith keeps dots and strips container",
			input:         "Mr. & Mrs. Smith.mkv",
			wantOriginal:  "Mr. & Mrs. Smith",
			wantTitle:     "Mr. & Mrs. Smith",
			wantYear:      0,
			wantMediaType: MediaTypeMovie,
		},
		{
			name:          "trailing spaces trimmed before stripping extension",
			input:         "The Death of Robin Hood.mkv   ",
			wantOriginal:  "The Death of Robin Hood",
			wantTitle:     "The Death of Robin Hood",
			wantYear:      0,
			wantMediaType: MediaTypeMovie,
		},
		{
			name:          "leading and trailing spaces with m4v container",
			input:         "  Film.2024.m4v  ",
			wantOriginal:  "Film.2024",
			wantTitle:     "Film",
			wantYear:      2024,
			wantMediaType: MediaTypeMovie,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseFilename(tt.input)
			if got.OriginalName != tt.wantOriginal || got.CleanTitle != tt.wantTitle ||
				got.Year != tt.wantYear || got.MediaType != tt.wantMediaType ||
				got.YearUncertain != tt.wantUncertain {
				t.Errorf("ParseFilename(%q) = %+v; want OriginalName=%q CleanTitle=%q Year=%d MediaType=%q YearUncertain=%v",
					tt.input, got, tt.wantOriginal, tt.wantTitle, tt.wantYear, tt.wantMediaType, tt.wantUncertain)
			}
		})
	}
}

func TestCleanExactContextTitlePreservesNonVideoSuffixes(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"Mr. & Mrs. Smith", "Mr & Mrs Smith"},
		{"Mr. & Mrs. Smith.mkv", "Mr & Mrs Smith"},
		{"WALL.E", "WALL E"},
		{"WALL.E.2008.mkv", "WALL E 2008"},
		{"Movies/Назва.2026", "Назва 2026"},
		{"The Death of Robin Hood.m4v", "The Death of Robin Hood"},
	}
	for _, tt := range tests {
		if got := cleanExactContextTitle(tt.input); got != tt.want {
			t.Errorf("cleanExactContextTitle(%q) = %q; want %q", tt.input, got, tt.want)
		}
	}
}

func TestParseTorrentSlavicFilenameNoTagLeak(t *testing.T) {
	const filename = "Dom.konca.vremjon.2013.L1.HDRip.1400Mb.avi"
	got := ParseFilename(filename)
	if got.CleanTitle != "Dom konca vremjon" || got.Year != 2013 || got.MediaType != MediaTypeMovie || got.TitleLang != TitleLangLatin {
		t.Fatalf("ParseFilename(%q) = %+v; want CleanTitle=%q Year=2013 MediaType=movie", filename, got, "Dom konca vremjon")
	}
	if cleaned := CleanRecoveryTitle("Dom konca vremjon L1 HDRip 1400Mb"); cleaned != "Dom konca vremjon" {
		t.Fatalf("CleanRecoveryTitle leaked release tags: %q", cleaned)
	}
}

func TestParseFilenameHyphensWebAndDubbingStudios(t *testing.T) {
	tests := []struct {
		name         string
		input        string
		wantTitle    string
		wantYear     int
		wantType     MediaType
		wantStrictTV bool
	}{
		{"standalone web word preserved", "Spider.in.the.Web.2019.1080p.WEB-DL.mkv", "Spider in the Web", 2019, MediaTypeMovie, false},
		{"web dot dl tag still stripped", "Spider.in.the.Web.2019.WEB.DL.mkv", "Spider in the Web", 2019, MediaTypeMovie, false},
		{"web-dl without year still stripped", "Movie.WEB-DL.1080p.mkv", "Movie", 0, MediaTypeMovie, false},
		{"hyphenated suffix before year", "The.Change-Up.2011.1080p.BluRay.mkv", "The Change-Up", 2011, MediaTypeMovie, false},
		{"hyphenated prefix before year", "Shang-Chi.and.the.Legend.of.the.Ten.Rings.2021.1080p.mkv", "Shang-Chi and the Legend of the Ten Rings", 2021, MediaTypeMovie, false},
		{"on the come up intact", "On.the.Come.Up.2022.1080p.WEB-DL.mkv", "On the Come Up", 2022, MediaTypeMovie, false},
		{"hyphenated tv series", "The.X-Files.S01E01.720p.mkv", "The X-Files", 0, MediaTypeTV, true},
		{"studio LostFilm stripped", "Lucifer.S01.LostFilm.720p.mkv", "Lucifer", 0, MediaTypeTV, true},
		{"studio CasStudio stripped", "The.Night.Manager.S01.CasStudio.1080p.mkv", "The Night Manager", 0, MediaTypeTV, true},
		{"studio NewStudio stripped", "Severance.S01.NewStudio.1080p.mkv", "Severance", 0, MediaTypeTV, true},
		{"studio AlexFilm stripped", "Fargo.S01.AlexFilm.720p.mkv", "Fargo", 0, MediaTypeTV, true},
		{"studio HDRezka stripped", "Fallout.S01.HDRezka.1080p.mkv", "Fallout", 0, MediaTypeTV, true},
		{"studio ColdFilm stripped", "Silo.S01.ColdFilm.720p.mkv", "Silo", 0, MediaTypeTV, true},
		{"studio BaibaKo stripped", "Dark.S01.BaibaKo.1080p.mkv", "Dark", 0, MediaTypeTV, true},
		{"studio Kubik v Kube latin stripped", "The.Boys.S01.Kubik.v.Kube.1080p.mkv", "The Boys", 0, MediaTypeTV, true},
		{"studio Kubik v Kube cyrillic stripped", "Пацаны.S01.Кубик.в.Кубе.1080p.mkv", "Пацаны", 0, MediaTypeTV, true},
		{"studio ViruseProject stripped", "Shogun.S01.ViruseProject.1080p.mkv", "Shogun", 0, MediaTypeTV, true},
		{"studio IdeaFilm stripped", "Andor.S01.IdeaFilm.1080p.mkv", "Andor", 0, MediaTypeTV, true},
		{"normal words untouched", "The.Lost.City.2022.1080p.WEB-DL.mkv", "The Lost City", 2022, MediaTypeMovie, false},
		{"normal cold word untouched", "Cold.Mountain.2003.1080p.BluRay.mkv", "Cold Mountain", 2003, MediaTypeMovie, false},
		{"backtick normalized to apostrophe", "Otel`.Grand.Budapesht.2014.BDRip.mkv", "Otel' Grand Budapesht", 2014, MediaTypeMovie, false},
		{"on the line title word preserved", "On.the.Line.2022.1080p.WEB-DL.mkv", "On the Line", 2022, MediaTypeMovie, false},
		{"walk the line preserved", "Walk.the.Line.2005.BDRip.mkv", "Walk the Line", 2005, MediaTypeMovie, false},
		{"line of duty leading title word preserved", "Line.of.Duty.S01E01.1080p.mkv", "Line of Duty", 0, MediaTypeTV, true},
		{"all caps title with line before year preserved", "ON.THE.LINE.2022.1080p.WEB-DL.mkv", "ON THE LINE", 2022, MediaTypeMovie, false},
		{"line audio tag after year stripped", "Movie.2022.LINE.Audio.1080p.mkv", "Movie", 2022, MediaTypeMovie, false},
		{"line audio tag before quality stripped", "Movie.LINE.Audio.CAMRip.avi", "Movie", 0, MediaTypeMovie, false},
		{"scene LINE tag before camrip stripped", "Movie.LINE.CAMRip.avi", "Movie", 0, MediaTypeMovie, false},
		{"post-year LD tag stripped", "Movie.2022.1080p.WEB-DL.LD.mkv", "Movie", 2022, MediaTypeMovie, false},
		{"post-year MD tag stripped", "Movie.2022.BDRip.MD.avi", "Movie", 2022, MediaTypeMovie, false},
		{"house MD title untouched", "House.MD.S01E01.720p.mkv", "House MD", 0, MediaTypeTV, true},
		{"leading index dash stripped", "01 - Агент Джонни Инглиш.mkv", "Агент Джонни Инглиш", 0, MediaTypeMovie, false},
		{"leading index dot space stripped", "02. Агент Джонни Инглиш 2.mkv", "Агент Джонни Инглиш 2", 0, MediaTypeMovie, false},
		{"leading index paren stripped", "03) Агент Джонни Инглиш 3.mkv", "Агент Джонни Инглиш 3", 0, MediaTypeMovie, false},
		{"numeric title 12 Angry Men untouched", "12.Angry.Men.1957.1080p.BluRay.mkv", "12 Angry Men", 1957, MediaTypeMovie, false},
		{"numeric title 12 Angry Men spaces untouched", "12 Angry Men (1957).mkv", "12 Angry Men", 1957, MediaTypeMovie, false},
		{"numeric title 1917 untouched", "1917.2019.1080p.mkv", "1917", 2019, MediaTypeMovie, false},
		{"numeric title 300 untouched", "300.2006.1080p.mkv", "300", 2006, MediaTypeMovie, false},
		{"numeric title 2001 colon untouched", "2001: A Space Odyssey.1968.mkv", "2001: A Space Odyssey", 1968, MediaTypeMovie, false},
		{"numeric title 2001 dash untouched", "2001 - A Space Odyssey (1968).mkv", "2001 - A Space Odyssey", 1968, MediaTypeMovie, false},
		{"numeric title 007 dash untouched", "007 - Skyfall.2012.1080p.mkv", "007 - Skyfall", 2012, MediaTypeMovie, false},
		{"numeric cyrillic 12 dates untouched", "12 рождественских свиданий.2011.mkv", "12 рождественских свиданий", 2011, MediaTypeMovie, false},
		{"duplicated title Dexter collapsed", "Dexter.Dexter.S01.mkv", "Dexter", 0, MediaTypeTV, true},
		{"duplicated multi-word title collapsed", "Breaking.Bad.Breaking.Bad.S01E01.mkv", "Breaking Bad", 0, MediaTypeTV, true},
		{"legitimate short repeat Knock Knock preserved", "Knock.Knock.2015.1080p.mkv", "Knock Knock", 2015, MediaTypeMovie, false},
		{"legitimate short repeat Sing Sing preserved", "Sing.Sing.2023.1080p.mkv", "Sing Sing", 2023, MediaTypeMovie, false},
		{"legitimate short repeat Win Win preserved", "Win.Win.2011.1080p.mkv", "Win Win", 2011, MediaTypeMovie, false},
		{"legitimate punctuated New York New York preserved", "New York, New York.1977.mkv", "New York, New York", 1977, MediaTypeMovie, false},
		{"trailing tv part suffix -02 stripped", "Warehouse 13 -02.mkv", "Warehouse 13", 0, MediaTypeMovie, false},
		{"trailing tv part suffix -01 stripped", "Warehouse 13 -01.mkv", "Warehouse 13", 0, MediaTypeMovie, false},
		{"attached hyphen number Catch-22 preserved", "Catch-22.2019.S01.mkv", "Catch-22", 2019, MediaTypeTV, true},
		{"attached hyphen tank T-34 preserved", "Т-34.2018.1080p.mkv", "Т-34", 2018, MediaTypeMovie, false},
		{"cyrillic sequel dash number preserved", "Брат - 2.2000.mkv", "Брат - 2", 2000, MediaTypeMovie, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ParseFilename(tt.input)
			if got.CleanTitle != tt.wantTitle || got.Year != tt.wantYear || got.MediaType != tt.wantType || got.StrictTV != tt.wantStrictTV {
				t.Errorf("ParseFilename(%q) = {CleanTitle:%q Year:%d MediaType:%q StrictTV:%v}; want {CleanTitle:%q Year:%d MediaType:%q StrictTV:%v}",
					tt.input, got.CleanTitle, got.Year, got.MediaType, got.StrictTV,
					tt.wantTitle, tt.wantYear, tt.wantType, tt.wantStrictTV)
			}
		})
	}
}
