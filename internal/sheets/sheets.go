package sheets

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"movielist-app/internal/config"
	"movielist-app/internal/storage"
	"movielist-app/internal/utils"

	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
)

type Client struct {
	cfg     *config.Config
	service *sheets.Service
}

// NewClient створює підключення до Google Sheets (аналог __init__ в Python)
func NewClient(ctx context.Context, cfg *config.Config) (*Client, error) {
	if cfg.GoogleSheetURL == "" {
		slog.Warn("google_sheet_url_missing")
		return nil, fmt.Errorf("GOOGLE_SHEET_URL не знайдено у .env")
	}

	srv, err := sheets.NewService(ctx, option.WithCredentialsFile(filepath.Join(cfg.BaseDir, "credentials.json")))
	if err != nil {
		slog.Error("google_sheets_auth_failed", slog.Any("error", err))
		return nil, fmt.Errorf("помилка авторизації Google: %v", err)
	}

	slog.Info("google_sheets_client_initialized")
	return &Client{
		cfg:     cfg,
		service: srv,
	}, nil
}

// SyncMovies replaces the catalog and its obsolete tail in one server batch.
func (c *Client) SyncMovies(ctx context.Context, movies []storage.Movie) error {
	if len(movies) == 0 {
		return nil
	}
	spreadsheetID := c.extractID(c.cfg.GoogleSheetURL)
	sheetName := c.cfg.SheetWorksheetName
	if sheetName == "" {
		sheetName = "base"
	}

	slog.Info("google_sheets_sync_started",
		slog.String("spreadsheet_id", spreadsheetID),
		slog.String("sheet_name", sheetName))

	values := movieValues(movies)
	headers := values[0]
	width := int64(len(headers))
	var metadata *sheets.Spreadsheet
	err := retry(ctx, func() error {
		var err error
		metadata, err = c.service.Spreadsheets.Get(spreadsheetID).
			Fields("sheets(properties(sheetId,title,sheetType,gridProperties(rowCount,columnCount)))").
			Context(ctx).Do()
		return err
	})
	if err != nil {
		return fmt.Errorf("не вдалося отримати метадані таблиці: %w", err)
	}
	var sheet *sheets.SheetProperties
	for _, item := range metadata.Sheets {
		if item != nil && item.Properties != nil && item.Properties.Title == sheetName {
			sheet = item.Properties
			break
		}
	}
	if sheet == nil || sheet.SheetType != "GRID" || sheet.GridProperties == nil ||
		sheet.GridProperties.RowCount <= 0 || sheet.GridProperties.ColumnCount <= 0 {
		return fmt.Errorf("аркуш %q не має доступної сітки", sheetName)
	}

	grid := sheet.GridProperties
	endCol := c.colLetter(int(min(width, grid.ColumnCount)))
	readRange := "'" + strings.ReplaceAll(sheetName, "'", "''") + "'!A1:" + endCol
	var previous *sheets.ValueRange
	err = retry(ctx, func() error {
		var err error
		previous, err = c.service.Spreadsheets.Values.Get(spreadsheetID, readRange).
			ValueRenderOption("FORMULA").Context(ctx).Do()
		return err
	})
	if err != nil {
		return fmt.Errorf("не вдалося перевірити область каталогу: %w", err)
	}
	owned := catalogExtent(previous.Values, headers)
	if owned == 0 && hasLegacyCatalogHeader(previous.Values, headers) {
		return fmt.Errorf("аркуш %q має застарілий формат заголовка каталогу (%d колонок замість %d); оновіть заголовок або очистіть аркуш перед синхронізацією", sheetName, len(previous.Values[0]), len(headers))
	}
	for i := owned; i < min(len(values), len(previous.Values)); i++ {
		for _, cell := range previous.Values[i] {
			if cell != nil && cell != "" {
				return fmt.Errorf("рядок %d аркуша %q містить дані поза підтвердженою областю каталогу", i+1, sheetName)
			}
		}
	}
	lastRow := int64(max(owned, len(values)))
	var requests []*sheets.Request
	gridRows, gridCols := max(lastRow, grid.RowCount), max(width, grid.ColumnCount)
	if gridRows != grid.RowCount || gridCols != grid.ColumnCount {
		requests = append(requests, &sheets.Request{UpdateSheetProperties: &sheets.UpdateSheetPropertiesRequest{
			Properties: &sheets.SheetProperties{
				SheetId: sheet.SheetId, ForceSendFields: []string{"SheetId"},
				GridProperties: &sheets.GridProperties{RowCount: gridRows, ColumnCount: gridCols},
			},
			Fields: "gridProperties.rowCount,gridProperties.columnCount",
		}})
	}
	requests = append(requests, &sheets.Request{UpdateCells: &sheets.UpdateCellsRequest{
		Range: &sheets.GridRange{
			SheetId: sheet.SheetId, ForceSendFields: []string{"SheetId"},
			EndRowIndex: lastRow, EndColumnIndex: width,
		},
		Fields: "userEnteredValue",
		Rows:   sheetRows(values),
	}})
	batch := &sheets.BatchUpdateSpreadsheetRequest{Requests: requests}
	if err := retry(ctx, func() error {
		_, err := c.service.Spreadsheets.BatchUpdate(spreadsheetID, batch).Context(ctx).Do()
		return err
	}); err != nil {
		return fmt.Errorf("не вдалося записати каталог у таблицю: %w", err)
	}

	slog.Info("google_sheets_sync_completed", slog.Int("rows_written", len(values)))
	return nil
}

// Older exports have an exact header and consecutive rows with a file label
// and numeric rating/votes. A gap or a different row shape ends ownership.
func catalogExtent(rows [][]interface{}, headers []interface{}) int {
	if len(rows) == 0 || len(rows[0]) != len(headers) {
		return 0
	}
	for i, header := range headers {
		if rows[0][i] != header {
			return 0
		}
	}
	end := 1
	for _, row := range rows[1:] {
		if len(row) < 6 {
			break
		}
		label, hasLabel := row[0].(string)
		_, hasRating := row[4].(float64)
		_, hasVotes := row[5].(float64)
		if !hasLabel || label == "" || !hasRating || !hasVotes {
			break
		}
		end++
	}
	return end
}

// hasLegacyCatalogHeader detects an older MovieList catalog header with fewer
// columns than the current schema while preserving protection against overwriting
// unrelated sheet content.
func hasLegacyCatalogHeader(rows [][]interface{}, headers []interface{}) bool {
	if len(rows) == 0 || len(rows[0]) < 2 || len(rows[0]) >= len(headers) {
		return false
	}
	return rows[0][0] == headers[0] && rows[0][1] == headers[1]
}

func sheetRows(values [][]interface{}) []*sheets.RowData {
	rows := make([]*sheets.RowData, 0, len(values))
	for _, row := range values {
		cells := make([]*sheets.CellData, 0, len(row))
		for _, value := range row {
			var cell sheets.ExtendedValue
			switch value := value.(type) {
			case string:
				cell.StringValue = &value
			case int:
				number := float64(value)
				cell.NumberValue = &number
			case float64:
				cell.NumberValue = &value
			}
			cells = append(cells, &sheets.CellData{UserEnteredValue: &cell})
		}
		rows = append(rows, &sheets.RowData{Values: cells})
	}
	return rows
}

func movieValues(movies []storage.Movie) [][]interface{} {
	values := make([][]interface{}, 0, len(movies)+1)
	values = append(values, []interface{}{"File", "Title (UA)", "Title (EN)", "Year", "TMDB Rating", "TMDB Votes", "Genre", "Cast", "Plot", "Poster URL"})
	for _, m := range movies {
		values = append(values, []interface{}{
			utils.DisplayFileLabel(m.Filename),
			m.TitleUA,
			m.TitleEN,
			m.Year,
			m.VoteAverage,
			m.VoteCount,
			m.Genres,
			m.Cast,
			m.Plot,
			m.PosterURL,
		})
	}
	return values
}

func retry(ctx context.Context, fn func() error) error {
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		err := fn()
		if err == nil || attempt == 3 || !temporarySheetError(err) {
			return err
		}
		slog.Warn("google_sheets_retry_scheduled", slog.Int("attempt", attempt+1))
		timer := time.NewTimer(time.Duration(attempt) * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func temporarySheetError(err error) bool {
	var api *googleapi.Error
	if errors.As(err, &api) {
		switch api.Code {
		case 408, 429, 500, 502, 503, 504:
			return true
		}
		return false
	}
	var network net.Error
	return errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.As(err, &network) && network.Timeout()
}

// colLetter конвертує номер у літеру (аналог _col_letter: 1->A, 26->Z, 27->AA)
func (c *Client) colLetter(n int) string {
	result := ""
	for n > 0 {
		n--
		result = string(rune('A'+(n%26))) + result
		n /= 26
	}
	return result
}

// extractID extracts a Google Spreadsheet ID from a full URL or bare ID.
func (c *Client) extractID(sheetURL string) string {
	raw := strings.TrimSpace(sheetURL)
	if raw == "" {
		return ""
	}
	if parsed, err := url.Parse(raw); err == nil && (parsed.Scheme != "" || parsed.Host != "") {
		segments := strings.Split(strings.Trim(parsed.Path, "/"), "/")
		for i := 0; i < len(segments)-1; i++ {
			if segments[i] == "d" && segments[i+1] != "" {
				return segments[i+1]
			}
		}
	}
	if idx := strings.IndexAny(raw, "?#"); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.Trim(raw, "/")
}
