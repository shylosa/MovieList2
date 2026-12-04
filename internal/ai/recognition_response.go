package ai

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"movielist-app/internal/tmdb"
	"movielist-app/internal/utils"
)

type recognitionDiagnostic struct {
	fields, reasons, normalized []string
	fieldErrors                 []string
	index                       int
}

type recognitionPayloadError struct {
	code, kind string
	shape      string
	offset     int64
}

func (e *recognitionPayloadError) Error() string { return e.code }

type recognitionAttemptKey struct{}

type recognitionAttempt struct {
	id, provider, model string
	technical           bool
}

func (a *recognitionAttempts) attemptContext(ctx context.Context, inputs []FileRecognitionContext, provider, model string, technical bool) context.Context {
	attempt := recognitionAttempt{id: utils.NewLogID(), provider: provider, model: model, technical: technical}
	a.attempt = attempt
	ctx = context.WithValue(utils.WithAPIRequestID(ctx, attempt.id), recognitionAttemptKey{}, attempt)
	if !utils.LoggerWithTrace(ctx).Enabled(ctx, slog.LevelDebug) {
		return ctx
	}
	for _, input := range inputs {
		options := make([]string, 0, len(input.Candidates))
		for _, option := range input.Candidates {
			options = append(options, option.Identity)
		}
		logger := utils.LoggerWithTrace(recognitionSlotContext(ctx, attempt, input.RequestID))
		logger.Debug("ai_recognition_input", "request_id", utils.DiagnosticText(input.RequestID),
			"clean_title", utils.DiagnosticText(input.CleanTitle), "transliterated_hint", utils.DiagnosticText(input.TransliteratedHint),
			"folder_title", utils.DiagnosticText(input.ParentDir), "year", input.Year, "year_role", input.YearRole,
			"media_type_hint", input.MediaType, "strict_tv", input.StrictTV, "candidate_count", len(options),
			"candidate_ids", options, "ai_reason", input.Reason)
		for _, option := range input.Candidates {
			titles := make([]string, 0, len(option.Titles))
			for _, title := range option.Titles {
				titles = append(titles, utils.DiagnosticText(title))
			}
			logger.Debug("ai_recognition_input_candidate", "request_id", utils.DiagnosticText(input.RequestID),
				"candidate", option.Identity, "display_title", utils.DiagnosticText(option.Display),
				"original_title", utils.DiagnosticText(option.Original), "titles", titles, "candidate_year", option.Year,
				"runtime", option.Runtime, "verified", option.Verified, "title_evidence", option.Source, "reason_code", option.Reason)
		}
	}
	return ctx
}

func recognitionSlotContext(ctx context.Context, attempt recognitionAttempt, id string) context.Context {
	if attempt.id != "" {
		ctx = utils.LogScope(ctx, nil, "api_request_id", attempt.id, "provider", attempt.provider, "model", attempt.model,
			"technical_attempt", attempt.technical, "contract", recognitionContract, "prompt_version", recognitionPromptVersion)
	}
	members, _ := ctx.Value(recognitionMembersKey{}).(map[string]RecognitionLogMember)
	if member, ok := members[id]; ok {
		ctx = utils.LogScope(ctx, nil, "member_file_key", utils.FileKey(member.Filename), "member_recognition_id", member.RecognitionID)
	}
	return ctx
}

func decodeRecognition(ctx context.Context, raw string) ([]RecognizedTitle, error) {
	attempt, _ := ctx.Value(recognitionAttemptKey{}).(recognitionAttempt)
	logger := utils.LoggerWithTrace(recognitionSlotContext(ctx, attempt, ""))
	logger.Info("ai_recognition_payload", "response_bytes", len(raw))
	rows, err := parseRecognizeResponse(raw)
	var invalid *recognitionPayloadError
	if errors.As(err, &invalid) {
		logger.Info("ai_recognition_decode_failed", "reason_code", invalid.code,
			"json_error_type", invalid.kind, "json_error_offset", invalid.offset, "json_structure", invalid.shape)
	}
	return rows, err
}

func parseRecognizeResponse(raw string) ([]RecognizedTitle, error) {
	var rows []json.RawMessage
	// Preserve the existing fence handling. Do not let brackets inside a
	// valid non-array root be mistaken for the root array.
	data := []byte(strings.TrimSpace(raw))
	if !json.Valid(data) {
		data = []byte(cleanJSON(raw))
	}
	if err := json.Unmarshal(data, &rows); err != nil || rows == nil {
		failure := &recognitionPayloadError{code: "invalid_root_type", kind: "non_array"}
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			failure.code, failure.kind, failure.offset = "invalid_json", "syntax_error", syntax.Offset
			failure.shape = jsonErrorShape(data, int(syntax.Offset))
		}
		return nil, failure
	}
	results := make([]RecognizedTitle, len(rows))
	for i, row := range rows {
		results[i] = parseRecognitionObject(row, i)
	}
	return results, nil
}

// Retain only JSON punctuation around a syntax error. Text, keys, numbers
// and string contents are replaced even when the payload is unterminated.
func jsonErrorShape(data []byte, offset int) string {
	var out strings.Builder
	quoted, escaped := false, false
	for i, char := range data[:min(len(data), offset+16)] {
		shape := byte('_')
		switch {
		case escaped:
			escaped = false
		case quoted && char == 92:
			escaped = true
		case char == '"':
			quoted, shape = !quoted, '"'
		case !quoted && strings.ContainsRune("{}[],:", rune(char)):
			shape = char
		}
		if i >= offset-16 {
			out.WriteByte(shape)
		}
	}
	return out.String()
}

var recognitionFields = []string{"request_id", "action", "candidate", "search_title", "media_type", "year"}

func parseRecognitionObject(row json.RawMessage, index int) RecognizedTitle {
	item := RecognizedTitle{diagnostic: recognitionDiagnostic{index: index}}
	d := &item.diagnostic
	if row[0] != '{' {
		d.reject("invalid_object")
		d.fields = []string{"object:" + jsonFieldState(row)}
		return item
	}
	// The array decoder has validated the JSON. Preserve the first value
	// for diagnostics and reject duplicate keys before correlating the row.
	fields := make(map[string]json.RawMessage)
	decoder := json.NewDecoder(strings.NewReader(string(row)))
	_, _ = decoder.Token()
	for decoder.More() {
		token, _ := decoder.Token()
		key := token.(string)
		var value json.RawMessage
		_ = decoder.Decode(&value)
		if _, duplicate := fields[key]; duplicate {
			d.reject("conflicting_response")
			continue
		}
		fields[key] = value
	}
	var extra []string
	for key := range fields {
		if !slices.Contains(recognitionFields, key) {
			extra = append(extra, key)
		}
	}
	slices.Sort(extra)
	for _, key := range extra[:min(len(extra), 16)] {
		d.fields = append(d.fields, utils.DiagnosticText(key)+":"+jsonFieldState(fields[key]))
	}
	if len(extra) > 0 {
		d.normalized = append(d.normalized, "unknown_field")
	}
	if len(extra) > 16 {
		d.fields = append(d.fields, "additional_fields_omitted")
	}
	targets := []any{&item.RequestID, &item.Action, &item.Candidate, &item.SearchTitle, &item.MediaType, &item.Year}
	for i, name := range recognitionFields {
		value := fields[name]
		d.fields = append(d.fields, name+":"+jsonFieldState(value))
		if value != nil && string(value) != "null" && json.Unmarshal(value, targets[i]) != nil {
			d.fieldErrors = append(d.fieldErrors, name+":invalid_field_type")
			switch {
			case name == "media_type" && item.Action == "propose":
				d.normalized = append(d.normalized, "ignored_media_type")
			case name == "year" && item.Action == "propose":
				item.Year = nil
				d.normalized = append(d.normalized, "discarded_invalid_year")
			default:
				d.reject("invalid_field_type")
			}
		}
	}
	validateRecognitionAction(&item, fields)
	return item
}

func validateRecognitionAction(item *RecognizedTitle, fields map[string]json.RawMessage) {
	d := &item.diagnostic
	if item.RequestID == "" {
		d.reject("missing_request_id")
	}
	title, candidate := strings.TrimSpace(item.SearchTitle), strings.TrimSpace(item.Candidate)
	switch item.Action {
	case "select":
		if candidate == "" {
			d.reject("missing_required_field")
		}
		if title != "" {
			d.reject("unexpected_field_for_action")
			d.reject("contradictory_action_fields")
		}
	case "propose":
		if title == "" {
			d.reject("missing_required_field")
		}
		if candidate != "" {
			d.reject("unexpected_field_for_action")
			d.reject("contradictory_action_fields")
		}
		if title == "" || len([]rune(title)) > 240 || strings.ContainsFunc(item.SearchTitle, unicode.IsControl) {
			d.reject("invalid_search_title")
		}
	case "abstain", "reject_all":
		if candidate != "" || title != "" || strings.TrimSpace(item.MediaType) != "" || item.Year != nil {
			d.reject("unexpected_field_for_action")
			d.reject("contradictory_action_fields")
		}
	default:
		if item.Action == "" {
			d.reject("missing_required_field")
		}
		d.reject("invalid_action")
	}
	if item.Year != nil && (*item.Year < 1870 || *item.Year > time.Now().Year()+5) {
		if item.Action == "propose" {
			item.Year = nil
			d.normalized = append(d.normalized, "discarded_invalid_year")
		} else {
			d.reject("invalid_year")
		}
	}
	for _, name := range recognitionFields[2:] {
		used := item.Action == "select" && name == "candidate" || item.Action == "propose" && name != "candidate"
		if fields[name] != nil && !used {
			d.normalized = append(d.normalized, "ignored_"+name)
		}
	}
}

func jsonFieldState(value json.RawMessage) string {
	if len(value) == 0 {
		return "absent:absent"
	}
	switch value[0] {
	case 'n':
		return "null:null"
	case '"':
		if len(value) == 2 {
			return "string:empty"
		}
		return "string:nonempty"
	case '{', '[':
		kind := "object"
		if value[0] == '[' {
			kind = "array"
		}
		if len(strings.TrimSpace(string(value[1:len(value)-1]))) == 0 {
			return kind + ":empty"
		}
		return kind + ":nonempty"
	case 't', 'f':
		return "boolean:nonempty"
	default:
		return "number:nonempty"
	}
}

func (d *recognitionDiagnostic) reject(reason string) {
	if !slices.Contains(d.reasons, reason) {
		d.reasons = append(d.reasons, reason)
	}
}

func correlateRecognition(ctx context.Context, attempt recognitionAttempt, inputs []FileRecognitionContext, rows []RecognizedTitle,
	results []*RecognizedTitle, states []string, payloadErr *recognitionPayloadError) []int {
	slots := make(map[string]int, len(inputs))
	byID := make(map[string][]int, len(rows))
	for i, input := range inputs {
		slots[input.RequestID] = i
	}
	for i := range rows {
		if id := rows[i].RequestID; id != "" {
			byID[id] = append(byID[id], i)
		}
	}
	for i := range rows {
		row := &rows[i]
		d := &row.diagnostic
		slot, known := slots[row.RequestID]
		if !known && row.RequestID != "" {
			d.reject("unknown_request_id")
		}
		if indexes := byID[row.RequestID]; len(indexes) > 1 {
			d.reject("duplicate_request_id")
			first := rows[indexes[0]]
			for _, j := range indexes[1:] {
				other := rows[j]
				sameYear := other.Year == nil && first.Year == nil ||
					other.Year != nil && first.Year != nil && *other.Year == *first.Year
				if other.Action != first.Action || other.Candidate != first.Candidate ||
					other.SearchTitle != first.SearchTitle || other.Action != "propose" && other.MediaType != first.MediaType || !sameYear {
					d.reject("conflicting_response")
					break
				}
			}
		}
		if known {
			validateRecognitionIdentity(inputs[slot], row)
		}
		validation := "valid"
		if len(d.reasons) > 0 {
			validation = "invalid"
		}
		logger := utils.LoggerWithTrace(recognitionSlotContext(ctx, attempt, row.RequestID))
		logger.Info("ai_recognition_object", "request_id", utils.DiagnosticText(row.RequestID), "object_index", d.index,
			"action", utils.DiagnosticText(row.Action), "validation", validation, "reason_codes", d.reasons, "normalization", d.normalized)
		var year any
		if row.Year != nil {
			year = *row.Year
		}
		logger.Debug("ai_recognition_object_fields", "request_id", utils.DiagnosticText(row.RequestID),
			"object_index", d.index, "action", utils.DiagnosticText(row.Action), "candidate", utils.DiagnosticText(row.Candidate),
			"search_title", utils.DiagnosticText(row.SearchTitle), "media_type", utils.DiagnosticText(row.MediaType), "year", year,
			"field_states", d.fields, "field_errors", d.fieldErrors, "normalization", d.normalized, "validation", validation, "reason_codes", d.reasons)
	}
	var retry []int
	for i, input := range inputs {
		indexes := byID[input.RequestID]
		state, action := "missing", ""
		var reasons []string
		switch {
		case payloadErr != nil:
			state, reasons = "invalid", []string{payloadErr.code}
		case len(indexes) == 1 && len(rows[indexes[0]].diagnostic.reasons) == 0:
			row := rows[indexes[0]]
			normalizeRecognitionObject(&row)
			results[i], state, action = &row, "valid", row.Action
		case len(indexes) > 0:
			state = "invalid"
			for _, j := range indexes {
				for _, reason := range rows[j].diagnostic.reasons {
					if !slices.Contains(reasons, reason) {
						reasons = append(reasons, reason)
					}
				}
			}
		default:
			reasons = []string{"missing_ai_slot"}
		}
		if state != "valid" {
			retry = append(retry, i)
		}
		states[i] = state
		utils.LoggerWithTrace(recognitionSlotContext(ctx, attempt, input.RequestID)).Info("ai_recognition_slot",
			"request_id", utils.DiagnosticText(input.RequestID), "action", action,
			"validation", state, "candidate_count", len(input.Candidates), "reason_codes", reasons)
	}
	return retry
}

func validateRecognitionIdentity(input FileRecognitionContext, row *RecognizedTitle) {
	d := &row.diagnostic
	switch row.Action {
	case "select":
		if row.Candidate != "" {
			kind, rawID, _ := strings.Cut(row.Candidate, ":")
			id, err := strconv.Atoi(rawID)
			if err != nil || id <= 0 || strconv.Itoa(id) != rawID || kind != "movie" && kind != "tv" {
				d.reject("invalid_typed_candidate")
			}
			if input.StrictTV && kind != "tv" {
				d.reject("strict_media_type_mismatch")
			}
			if row.MediaType != "" && row.MediaType != kind {
				d.reject("contradictory_action_fields")
			}
			if !slices.ContainsFunc(input.Candidates, func(option tmdb.RecognitionOption) bool { return option.Identity == row.Candidate }) {
				d.reject("candidate_not_in_whitelist")
			}
		}
	case "propose":
		if legacy := strings.TrimSpace(row.MediaType); legacy != "" {
			d.normalized = append(d.normalized, "ignored_media_type")
			if input.MediaType != "" && legacy != input.MediaType || input.StrictTV && legacy != "tv" {
				d.normalized = append(d.normalized, "legacy_media_type_mismatch")
			}
		}
	}
}

func normalizeRecognitionObject(row *RecognizedTitle) {
	row.diagnostic = recognitionDiagnostic{}
	switch row.Action {
	case "select":
		row.SearchTitle, row.MediaType, row.Year = "", "", nil
	case "propose":
		row.Candidate, row.SearchTitle, row.MediaType = "", strings.TrimSpace(row.SearchTitle), ""
	default:
		row.Candidate, row.SearchTitle, row.MediaType, row.Year = "", "", "", nil
	}
}
