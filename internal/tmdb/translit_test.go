package tmdb

import (
	"movielist-app/internal/utils"
	"slices"
	"testing"
)

func TestCyrillicToLatin(t *testing.T) {
	tests := []struct {
		in   string
		want string
	}{
		{"Слово Пацана", "Slovo Patsana"},
		{"Скарпетта", "Skarpetta"},
		{"Rick and Morty", "Rick and Morty"},
		{"Враг", "Vrag"},
	}
	for _, tt := range tests {
		got := utils.CyrillicToLatin(tt.in)
		if got != tt.want {
			t.Errorf("utils.CyrillicToLatin(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestTitleSimilarity(t *testing.T) {
	if TitleSimilarity("Enemy", "Enemy") < 0.99 {
		t.Error("exact match should be ~1.0")
	}
	if TitleSimilarity("Enemy", "Enemy") >= 0.85 && TitleSimilarity("Enemy", "Inception") >= 0.85 {
		t.Error("unrelated titles should not both pass verify threshold")
	}
}

func TestSlavicTransliterationDetection(t *testing.T) {
	positives := []string{"Tretyi lishnyi", "Dorozhnoe prikljuchenie", "Nochnoj Rejs", "Zhertva obstoyatelstv", "Moj malenkij angel"}
	for _, title := range positives {
		if score, markers := isLikelySlavicTransliteration(title); score < transliterationMinScore {
			t.Errorf("%q score=%d markers=%v", title, score, markers)
		}
	}
	negatives := []string{"Inception", "The Dark Knight", "You", "Road Trip", "Shrek", "Chicago", "Yellowstone", "The Last of Us", "", "tt1234567", "https://www.imdb.com/title/tt1234567/"}
	for _, title := range negatives {
		if score, markers := isLikelySlavicTransliteration(title); score >= transliterationMinScore {
			t.Errorf("false positive %q score=%d markers=%v", title, score, markers)
		}
	}
}

func TestTransliterationVariants(t *testing.T) {
	tests := []struct{ input, want string }{
		{"Tretyi lishnyi", "Третий лишний"},
		{"Dorozhnoe prikljuchenie", "Дорожное приключение"},
		{"Nochnoj Rejs", "Ночной Рейс"},
		{"Poshchada", "Пощада"},
	}
	for _, tt := range tests {
		variants := transliterationVariants(tt.input)
		if len(variants) == 0 || variants[0] != tt.want {
			t.Errorf("variants(%q)=%v want %q", tt.input, variants, tt.want)
		}
	}
	if got := TransliterationHint("Inception"); got != "" {
		t.Fatalf("English title got hint %q", got)
	}
}

func TestCommonScriptTitlePhoneticForms(t *testing.T) {
	questionCases := []struct {
		filename  string
		tmdbTitle string
	}{
		{"Kto.ya.2014.mkv", "Кто я?"},
		{"Gde.ty.Adam.mkv", "Где ты, Адам?"},
	}
	for _, tt := range questionCases {
		parsed := ParseFilename(tt.filename)
		got := commonScriptTitle(parsed.CleanTitle, tt.tmdbTitle)
		if got.class != titleTransliterated || got.match != "transliterated_exact" {
			t.Errorf("commonScriptTitle(%q, %q) = %+v; want titleTransliterated/transliterated_exact",
				parsed.CleanTitle, tt.tmdbTitle, got)
		}
	}

	diacriticCases := []struct {
		latin    string
		cyrillic string
	}{
		{"\u010cernobyl", "Чернобыль"},
		{"\u0160kola", "Школа"},
		{"\u017dizn", "Жизнь"},
		{"\u0160\u010dedrik", "Щедрик"},
	}
	for _, tt := range diacriticCases {
		got := commonScriptTitle(tt.latin, tt.cyrillic)
		if got.class != titleTransliterated || got.match != "transliterated_exact" {
			t.Errorf("commonScriptTitle(%q, %q) = %+v; want titleTransliterated/transliterated_exact",
				tt.latin, tt.cyrillic, got)
		}
	}

	// Preserve significantRunes >= 5 threshold in commonScriptTitle.
	if got := commonScriptTitle("Dom", "Дом"); got.class != titleNone {
		t.Errorf("short title commonScriptTitle(\"Dom\", \"Дом\") = %+v; want titleNone", got)
	}
}

func TestManualReverseSpellingsCyrillicYoFallback(t *testing.T) {
	got := manualReverseSpellings("Dom konca vremjon")
	want := []string{"Дом конца времён", "Дом конца времен"}
	if !slices.Equal(got, want) {
		t.Fatalf("manualReverseSpellings(%q) = %q, want %q", "Dom konca vremjon", got, want)
	}

	gotUpper := manualReverseSpellings("Jolki")
	wantUpper := []string{"Ёлки", "Елки"}
	if !slices.Equal(gotUpper, wantUpper) {
		t.Fatalf("manualReverseSpellings(%q) = %q, want %q", "Jolki", gotUpper, wantUpper)
	}

	gotNoYo := manualReverseSpellings("Nochnoj Rejs")
	if len(gotNoYo) != 1 || gotNoYo[0] != "Ночной Рейс" {
		t.Fatalf("manualReverseSpellings(%q) = %q, want single form", "Nochnoj Rejs", gotNoYo)
	}
}
