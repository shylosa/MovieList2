package tmdb

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

type titleSectionState string

type voteCount struct {
	n     int
	state string
}

func (v *voteCount) UnmarshalJSON(data []byte) error {
	*v = voteCount{state: "invalid"}
	if bytes.Equal(data, []byte("null")) {
		v.state = "null"
	} else if json.Unmarshal(data, &v.n) == nil && v.n >= 0 {
		v.state = "known"
	} else {
		v.n = 0
	}
	return nil
}

const (
	titleSectionMissing     titleSectionState = "missing"
	titleSectionNull        titleSectionState = "null"
	titleSectionInvalid     titleSectionState = "invalid_shape"
	titleSectionWrongID     titleSectionState = "wrong_id"
	titleSectionUnavailable titleSectionState = "unavailable"
	titleSectionValid       titleSectionState = "valid"
)

type titleSection struct {
	state  titleSectionState
	titles []string
}

func decodeTitleSection(raw json.RawMessage, key recognitionID, resource string, embedded bool) titleSection {
	if len(raw) == 0 {
		return titleSection{state: titleSectionMissing}
	}
	if bytes.Equal(raw, []byte("null")) {
		return titleSection{state: titleSectionNull}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return titleSection{state: titleSectionInvalid}
	}
	if supplied, ok := fields["id"]; ok || !embedded {
		var id int
		if json.Unmarshal(supplied, &id) != nil || bytes.Equal(supplied, []byte("null")) {
			return titleSection{state: titleSectionInvalid}
		}
		if id != key.id {
			return titleSection{state: titleSectionWrongID}
		}
	}
	list, title := "titles", "title"
	if resource == "translations" {
		list = "translations"
		if key.kind == MediaTypeTV {
			title = "name"
		}
	} else if key.kind == MediaTypeTV {
		list = "results"
	}
	var items []map[string]json.RawMessage
	if json.Unmarshal(fields[list], &items) != nil || items == nil {
		return titleSection{state: titleSectionInvalid}
	}
	otherTitle := "name"
	if title == "name" {
		otherTitle = "title"
	}
	out := titleSection{state: titleSectionValid}
	for _, item := range items {
		if resource == "translations" {
			var data map[string]json.RawMessage
			if json.Unmarshal(item["data"], &data) != nil {
				return titleSection{state: titleSectionInvalid}
			}
			item = data
		}
		var value *string
		if item[otherTitle] != nil || json.Unmarshal(item[title], &value) != nil || value == nil {
			return titleSection{state: titleSectionInvalid}
		}
		if normalizeForCompare(*value) != "" {
			out.titles = append(out.titles, *value)
		}
	}
	return out
}

func (c *Client) loadTitleSection(ctx context.Context, key recognitionID, resource string) (titleSection, error) {
	url := fmt.Sprintf("%s/%s/%d/%s?api_key=%s", baseURL, key.kind, key.id, resource, c.apiKey)
	var raw json.RawMessage
	if err := c.doRequestWithRetry(ctx, url, &raw); err != nil {
		if errors.Is(err, ErrNotFound) {
			return titleSection{state: titleSectionUnavailable}, nil
		}
		return titleSection{}, err
	}
	section := decodeTitleSection(raw, key, resource, false)
	if section.state != titleSectionValid {
		return section, fmt.Errorf("TMDB %s %s:%d: %s", resource, key.kind, key.id, section.state)
	}
	return section, nil
}

const (
	countryNeutral = iota
	countrySU
	countryRUPre2000
	countryRU2000s
	countryBlocked
)

const AutomaticCountryRejection = "production_country_ru"

func (m recognitionMetadata) countryPolicy(yearText string) int {
	var countries []struct {
		Code string `json:"iso_3166_1"`
	}
	if json.Unmarshal(m.ProductionCountries, &countries) != nil || len(countries) == 0 {
		return countryNeutral
	}
	hasRU := false
	for _, country := range countries {
		code := strings.ToUpper(strings.TrimSpace(country.Code))
		switch code {
		case "RU":
			hasRU = true
		case "SU":
		default:
			return countryNeutral
		}
	}
	if !hasRU {
		return countrySU
	}
	switch year := mustAtoi(yearText); {
	case year <= 0 || year >= 2010:
		return countryBlocked
	case year < 2000:
		return countryRUPre2000
	default:
		return countryRU2000s
	}
}

func (m recognitionMetadata) countryCodes() []string {
	var codes []struct {
		Code string `json:"iso_3166_1"`
	}
	if json.Unmarshal(m.ProductionCountries, &codes) != nil {
		return nil
	}
	var out []string
	for _, item := range codes {
		code := strings.ToUpper(strings.TrimSpace(item.Code))
		if len(code) == 2 && code[0] >= 'A' && code[0] <= 'Z' && code[1] >= 'A' && code[1] <= 'Z' {
			found := false
			for _, prior := range out {
				found = found || prior == code
			}
			if !found {
				out = append(out, code)
			}
		}
	}
	return out
}

// AutomaticPolicyReason also applies to identity obtained via an AI hypothesis.
func (info *MovieInfo) AutomaticPolicyReason(file ParsedFile) string {
	if file.StrictTV && info.MediaType != MediaTypeTV {
		return "strict_type_mismatch"
	}
	if info.countryPriority == countryBlocked {
		return AutomaticCountryRejection
	}
	if info.MediaType == MediaTypeMovie && info.Runtime > 0 && info.Runtime < 40 && info.exactMovieCompetitor {
		return "unverified_feature_length_competitor"
	}
	if info.MediaType == MediaTypeMovie && !file.YearUncertain && file.Year > 0 {
		if year := mustAtoi(info.Year); year > 0 && abs(file.Year-year) > 2 {
			return "year_mismatch"
		}
	}
	return ""
}

func (info *MovieInfo) AutomaticMovieReview(file ParsedFile) string {
	if info.MediaType != MediaTypeMovie {
		return ""
	}
	if year := mustAtoi(info.Year); year > 0 && file.Year > 0 && !file.YearUncertain && abs(file.Year-year) == 2 {
		return "year_conflict"
	}
	if info.Runtime > 0 && info.Runtime < 60 {
		return "short_runtime"
	}
	return ""
}
