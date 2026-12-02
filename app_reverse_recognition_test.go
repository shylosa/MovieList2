package main

import (
	"os"
	"testing"
)

// Exercise the coordinator, isolated SQLite and the local inference recorder.
// Each case starts with an empty catalogue. The fixture answers the same
// query in both revisions, even when the baseline never requests it.
func TestReverseScanAIQueue(t *testing.T) {
	id := r10bMovie(51)
	work := r10bWork{id: id, year: 2024, original: "Vrenok", localized: "Українська назва"}
	collision := r10bWork{id: r10bMovie(99), year: 2024, original: "Unrelated", localized: "Інша назва"}
	afterMiss := id
	if os.Getenv("MOVIELIST_REVERSE_BASELINE") == "1" {
		afterMiss = r10bIdentity{}
	}
	for _, f := range []r12aFixture{
		{name: "direct", filename: "Vrenok.2024.mkv", primary: "Vrenok", works: []r10bWork{work}, truth: id, resultA: id},
		{name: "recovered", filename: "Vrenok.2024.mkv", primary: "вренок", works: []r10bWork{work}, truth: id, resultA: afterMiss, ai: 2},
		{name: "collision", filename: "Vrenok.2024.mkv", primary: "вренок", works: []r10bWork{collision}, truth: id, ai: 2},
	} {
		t.Run(f.name, func(t *testing.T) { r12aRunFixture(t, f, false) })
	}
}
