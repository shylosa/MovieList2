package main

import (
	"encoding/json"
	"fmt"
)

type r10bIdentity struct {
	kind string
	id   int
}

func (id r10bIdentity) String() string {
	if id.id == 0 {
		return "U"
	}
	return fmt.Sprintf("%s:%d", id.kind, id.id)
}

type r10bWork struct {
	id                  r10bIdentity
	year                int
	original, localized string
	alias               string
}

func r10bMovie(id int) r10bIdentity { return r10bIdentity{"movie", id} }

func (w r10bWork) payload(title string) map[string]any {
	date := fmt.Sprintf("%d-01-01", w.year)
	if w.id.kind == "tv" {
		return map[string]any{"id": w.id.id, "name": title, "original_name": w.original, "first_air_date": date}
	}
	return map[string]any{"id": w.id.id, "title": title, "original_title": w.original, "release_date": date}
}

func r10bJSON(value any) []byte {
	data, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return data
}
