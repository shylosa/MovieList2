package main

import (
	"os"
	"path/filepath"
	"strings"

	"movielist-app/internal/config"
	"movielist-app/internal/storage"
	"movielist-app/internal/web"
)

func main() {
	dir := os.Args[1]
	must(os.MkdirAll(dir, 0755))
	must(os.WriteFile(filepath.Join(dir, "poster.svg"), []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="120" height="120"><rect width="120" height="120" fill="#28465c"/><rect x="5" y="5" width="110" height="110" fill="none" stroke="#f3bf6a" stroke-width="4"/><circle cx="60" cy="60" r="24" fill="#f3bf6a"/></svg>`), 0644))
	long := storage.Movie{
		Filename: "SyntheticRated_" + strings.Repeat("LongFileLabel", 9) + ".mkv",
		TitleUA:  "Довга українська назва про подорож до найвіддаленішого острова",
		TitleEN:  "The Very Long English Title About a Voyage to a Distant Island",
		Year:     "2025", TmdbID: 101, VoteCount: 24, VoteAverage: 8.6,
		Genres: "Пригоди, Історичний детектив, Наукова фантастика, Містика, Психологічна драма, Сімейний, Документальний, Трилер, Біографія, Екранізація",
		Cast:   strings.Repeat("Олена Підгірна, Марія Соловей, Андрій Гончар, Ігор Руденко, ", 6),
		Plot:   strings.Repeat("На світанку дослідники вирушили до острова, щоб дізнатися, чому зникли вогні старого маяка. ", 12),
	}
	noRating := long
	noRating.Filename, noRating.TmdbID, noRating.VoteCount = "SyntheticUnrated.mkv", 102, 0
	short := storage.Movie{
		Filename: "SyntheticShort.mkv", TitleUA: "Самотній маяк", TitleEN: "Lighthouse", Year: "1995",
		TmdbID: 103, Genres: "Драма", Cast: "Марія Соловей", Plot: "Короткий сюжет.",
	}
	for _, public := range []bool{false, true} {
		name := "local_index.html"
		movies := []storage.Movie{long, noRating, short}
		if public {
			name = "index.html"
		} else {
			movies[0].LocalPosterPath = "poster.svg"
		}
		cfg := &config.Config{BaseDir: dir, HTMLPath: filepath.Join(dir, name)}
		must(web.Generate(cfg, movies, public))
	}
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}
