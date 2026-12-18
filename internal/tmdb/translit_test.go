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

func TestSlavicTransliterationJoJeAndCVariants(t *testing.T) {
	latinTests := []struct {
		input, want string
	}{
		{"Dom konca vremjon", "Дом конца времён"},
		{"Dom konca vremjen", "Дом конца времен"},
		{"Pojezd v Pusan", "Поезд в Пусан"},
		{"Jevgenij", "Евгений"},
		{"Zabiraja Chjensa", "Забирая Ченса"},
		{"Kraljevstvo", "Кралевство"},
		{"Kanjon", "Канён"},
		{"Nochnoj Rejs", "Ночной Рейс"},
		{"Shchuka", "Щука"},
		{"Schuka", "Щука"},
	}
	for _, tt := range latinTests {
		if got := latinToCyrillic(tt.input); got != tt.want {
			t.Errorf("latinToCyrillic(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}

	variants, _, _ := transliterationVariantsForFile(ParseFilename("Dom.konca.vremjon.2013.L1.HDRip.1400Mb.avi"), "Dom.konca.vremjon.2013.L1.HDRip.1400Mb.avi")
	if len(variants) == 0 || variants[0] != "Дом конца времён" {
		t.Fatalf("transliterationVariantsForFile = %q, want [\"Дом конца времён\"]", variants)
	}

	reverseTests := []struct {
		input string
		want  []string
	}{
		{"Dom konca", []string{"Дом конца"}},
		{"Bojcovskij club", []string{"Бойцовский цлуб", "Бойцовский клуб"}},
		{"Chernyj doctor", []string{"Черный доцтор", "Черный доктор"}},
		{"Moj secret", []string{"Мой сецрет", "Мой секрет"}},
		{"Secretnyj agent", []string{"Сецретный агент", "Секретный агент"}},
		{"Nochnoj alice", []string{"Ночной алице", "Ночной алисе"}},
		{"Pojezd v Pusan", []string{"Поезд в Пусан"}},
		{"Konec tura", []string{"Конец тура"}},
	}
	for _, tt := range reverseTests {
		if got := manualReverseSpellings(tt.input); !slices.Equal(got, tt.want) {
			t.Errorf("manualReverseSpellings(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}

	for _, english := range []string{"Inception", "Chicago", "Doctor", "Club", "Secret", "The Dark Knight"} {
		if score, _ := isLikelySlavicTransliteration(english); score >= transliterationMinScore {
			t.Errorf("isLikelySlavicTransliteration(%q) = %d, want < %d", english, score, transliterationMinScore)
		}
		if hint := TransliterationHint(english); hint != "" {
			t.Errorf("TransliterationHint(%q) = %q, want empty", english, hint)
		}
	}
}

func TestCommonScriptTitleJoJeAndC(t *testing.T) {
	matches := []struct {
		latin, cyrillic string
	}{
		{"Dom konca vremjon", "Дом конца времён"},
		{"Dom konca vremjon", "Дом конца времен"},
		{"Pojezd v Pusan", "Поезд в Пусан"},
		{"Jolki 2", "Ёлки 2"},
		{"Konec tura", "Конец тура"},
		{"Chjornyj voron", "Чёрный ворон"},
	}
	for _, tc := range matches {
		got := commonScriptTitle(tc.latin, tc.cyrillic)
		if got.class != titleTransliterated || got.match != "transliterated_exact" {
			t.Errorf("commonScriptTitle(%q, %q) = %+v (%q / %q); want titleTransliterated",
				tc.latin, tc.cyrillic, got, phoneticTitle(tc.latin), phoneticTitle(tc.cyrillic))
		}
	}

	nonMatches := []struct {
		latin, cyrillic string
	}{
		{"Inception", "Начало"},
		{"Chicago", "Чикаго"},
		{"Scarpetta", "Скарпетта"},
	}
	for _, tc := range nonMatches {
		if got := commonScriptTitle(tc.latin, tc.cyrillic); got.class != titleNone {
			t.Errorf("commonScriptTitle(%q, %q) = %+v; want titleNone", tc.latin, tc.cyrillic, got)
		}
	}
}

func TestSlavicTransliterationTargetedScanFixes(t *testing.T) {
	latinTests := []struct {
		input, want string
	}{
		{"Prorvatsya v NBA", "Прорватся в НБА"},
		{"Ryitsari spravedlivosti", "Рыцари справедливости"},
		{"Dyrackaya", "Дырацкая"},
		{"Durackaya", "Дурацкая"},
		{"Otel` Grand Budapesht", "Отель Гранд Будапешт"},
		{"Otel' Grand Budapesht", "Отель Гранд Будапешт"},
		{"Tretyi lishnyi", "Третий лишний"},
	}
	for _, tt := range latinTests {
		if got := latinToCyrillic(tt.input); got != tt.want {
			t.Errorf("latinToCyrillic(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}

	reverseTests := []struct {
		input string
		want  []string
	}{
		{"Prorvatsya v NBA", []string{"Прорватся в НБА", "Прорваться в НБА"}},
		{"Ryitsari spravedlivosti", []string{"Рыцари справедливости"}},
		{"Dyrackaya", []string{"Дырацкая"}},
		{"Otel` Grand Budapesht", []string{"Отель Гранд Будапешт"}},
		{"Otel' Grand Budapesht", []string{"Отель Гранд Будапешт"}},
	}
	for _, tt := range reverseTests {
		if got := manualReverseSpellings(tt.input); !slices.Equal(got, tt.want) {
			t.Errorf("manualReverseSpellings(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}

	if got := normalizeForCompare("Otel` Grand Budapesht"); got != "otel grand budapesht" {
		t.Errorf("normalizeForCompare with backtick = %q, want %q", got, "otel grand budapesht")
	}

	// Ensure English false-positive protection stays strict.
	for _, english := range []string{
		"Coda", "US", "Black", "Playing", "Spider in the Web", "The Change-Up",
		"On the Line", "Warehouse 13", "Dexter", "Cloud Atlas", "Dallas Buyers Club",
		"Goodfellas", "Pirates of the Caribbean", "Bates Motel", "Nicholas Nickleby", "Young Nicholas",
	} {
		for _, form := range recoveryForms(english, false) {
			if utils.HasCyrillic(form) {
				t.Errorf("recoveryForms(%q, false) produced Cyrillic form %q", english, form)
			}
		}
		if variants := transliterationVariants(english); len(variants) > 0 {
			t.Errorf("transliterationVariants(%q) = %q, want empty", english, variants)
		}
	}

	// Reflexive verb endings (-las -> -лась, -tes -> -тесь) without speculative noun soft signs.
	verbCases := []struct {
		input string
		want  string
	}{
		{"Den kogda Zemlya ostanovilas", "День когда Земля остановилась"},
		{"Soznavajtes Fletch", "Сознавайтесь Флетч"},
	}
	for _, tc := range verbCases {
		forms := manualReverseSpellings(tc.input)
		if !slices.Contains(forms, tc.want) {
			t.Errorf("manualReverseSpellings(%q) = %q, missing %q", tc.input, forms, tc.want)
		}
	}
	if batalon := manualReverseSpellings("Batalon"); slices.Contains(batalon, "Батальон") {
		t.Errorf("manualReverseSpellings(\"Batalon\") = %q, must not insert speculative soft sign", batalon)
	}
}
