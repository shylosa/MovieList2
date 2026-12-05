package sheets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"movielist-app/internal/config"
	"movielist-app/internal/storage"

	"google.golang.org/api/option"
	sdk "google.golang.org/api/sheets/v4"
)

type fixtureSheetTransport func(*http.Request) (*http.Response, error)

func (f fixtureSheetTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func newSheetFixture(t *testing.T, transport fixtureSheetTransport) *Client {
	t.Helper()
	client := &http.Client{Transport: transport}
	service, err := sdk.NewService(t.Context(), option.WithHTTPClient(client))
	if err != nil {
		t.Fatal(err)
	}
	return &Client{cfg: &config.Config{GoogleSheetURL: "fixture", SheetWorksheetName: "O'Reilly"}, service: service}
}

func sheetFixtureResponse(req *http.Request, code int, body string) (*http.Response, error) {
	return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
}

func TestStage102SheetsCatalogReplacement(t *testing.T) {
	const metadataPath = "/v4/spreadsheets/fixture"
	const valuesPath = metadataPath + "/values/"
	const batchPath = metadataPath + ":batchUpdate"
	movie := storage.Movie{Filename: "New.mkv", TitleUA: "=literal", TitleEN: "Title", Year: "2024", VoteAverage: 0,
		VoteCount: 12, Genres: "Drama", Cast: "Cast", Plot: "Plot", PosterURL: "https://example.invalid/image.jpg"}
	for _, scenario := range []string{"smaller", "larger_grid", "empty", "write_failure", "foreign_overlap", "response_lost"} {
		t.Run(scenario, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				movies := []storage.Movie{movie}
				prior := movieValues([]storage.Movie{{Filename: "OldA.mkv"}, {Filename: "OldB.mkv"}})
				gridRows, gridCols, wantEnd := 40, 18, 3
				for _, row := range [][]interface{}{{}, {"External formula"}} {
					prior = append(prior, row)
				}
				switch scenario {
				case "larger_grid":
					gridRows, gridCols = 1, 8
					prior = nil
					movies = append(movies, storage.Movie{Filename: "Next.mkv"})
				case "empty":
					movies = nil
				case "foreign_overlap":
					prior = [][]interface{}{{}, {"Outside", "=SUM(1,2)"}}
				}
				var calls []string
				var payloads []string
				batches := 0
				client := newSheetFixture(t, func(req *http.Request) (*http.Response, error) {
					calls = append(calls, req.Method+" "+req.URL.Path)
					switch {
					case req.Method == http.MethodGet && req.URL.Path == metadataPath:
						want := "sheets(properties(sheetId,title,sheetType,gridProperties(rowCount,columnCount)))"
						if req.URL.Query().Get("fields") != want {
							t.Error("expected field-limited sheet properties")
						}
						return sheetFixtureResponse(req, 200, fmt.Sprintf(`{"sheets":[{"properties":{"sheetId":42,"title":"Other","sheetType":"GRID","gridProperties":{"rowCount":100,"columnCount":30}}},{"properties":{"sheetId":0,"title":"O'Reilly","sheetType":"GRID","gridProperties":{"rowCount":%d,"columnCount":%d}}}]}`, gridRows, gridCols))
					case req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, valuesPath):
						expectedRange := "'O''Reilly'!A1:J"
						if gridCols < 10 {
							expectedRange = "'O''Reilly'!A1:H"
						}
						if req.URL.Path != valuesPath+expectedRange || req.URL.Query().Get("valueRenderOption") != "FORMULA" {
							t.Errorf("wrong ownership read: %s", req.URL)
						}
						body, err := json.Marshal(map[string]any{"values": prior})
						if err != nil {
							t.Fatal(err)
						}
						return sheetFixtureResponse(req, 200, string(body))
					case req.Method == http.MethodPost && req.URL.Path == batchPath:
						batches++
						data, err := io.ReadAll(req.Body)
						if err != nil {
							t.Fatal(err)
						}
						payloads = append(payloads, string(data))
						var batch sdk.BatchUpdateSpreadsheetRequest
						if err := json.Unmarshal(data, &batch); err != nil {
							t.Fatal(err)
						}
						requests := batch.Requests
						if scenario == "larger_grid" {
							if len(requests) != 2 || requests[0].UpdateSheetProperties == nil {
								t.Fatalf("expected grid expansion inside write batch: %s", data)
							}
							grid := requests[0].UpdateSheetProperties
							if grid.Properties.SheetId != 0 || grid.Properties.GridProperties.RowCount != 3 ||
								grid.Properties.GridProperties.ColumnCount != 10 || grid.Fields != "gridProperties.rowCount,gridProperties.columnCount" {
								t.Fatalf("wrong grid expansion: %+v", grid)
							}
							requests = requests[1:]
						}
						if len(requests) != 1 || requests[0].UpdateCells == nil {
							t.Fatalf("unexpected mutation: %s", data)
						}
						update := requests[0].UpdateCells
						if update.Range.SheetId != 0 || update.Range.StartRowIndex != 0 || update.Range.StartColumnIndex != 0 ||
							update.Range.EndColumnIndex != 10 || int(update.Range.EndRowIndex) != wantEnd ||
							update.Fields != "userEnteredValue" || len(update.Rows) != len(movies)+1 ||
							!strings.Contains(string(data), `"sheetId":0`) {
							t.Fatalf("wrong UpdateCells range or mask: %s", data)
						}
						for i, row := range movieValues(movies) {
							if len(update.Rows[i].Values) != 10 {
								t.Fatalf("row %d has incomplete data", i)
							}
							for j, expected := range row {
								cell := update.Rows[i].Values[j]
								raw := cell.UserEnteredValue
								if cell.UserEnteredFormat != nil || raw == nil || raw.FormulaValue != nil {
									t.Fatalf("changed format or formula at row %d col %d", i, j)
								}
								switch expected := expected.(type) {
								case string:
									if raw.StringValue == nil || *raw.StringValue != expected {
										t.Fatalf("lost RAW string in row %d col %d", i, j)
									}
								case float64:
									if raw.NumberValue == nil || *raw.NumberValue != expected {
										t.Fatalf("wrong rating in row %d col %d", i, j)
									}
								case int:
									if raw.NumberValue == nil || *raw.NumberValue != float64(expected) {
										t.Fatalf("wrong votes in row %d col %d", i, j)
									}
								}
							}
						}
						if scenario == "write_failure" {
							return sheetFixtureResponse(req, 400, `{"error":{"code":400,"message":"write rejected"}}`)
						}
						if scenario == "response_lost" && batches == 1 {
							return nil, io.ErrUnexpectedEOF
						}
						return sheetFixtureResponse(req, 200, `{}`)
					default:
						t.Fatalf("unexpected HTTP request: %v", calls)
						return nil, errors.New("unexpected call")
					}
				})
				err := client.SyncMovies(t.Context(), movies)
				wantBatches, wantCalls := 1, 3
				if scenario == "response_lost" {
					wantBatches, wantCalls = 2, 4
					if len(payloads) != 2 || !reflect.DeepEqual(payloads[0], payloads[1]) {
						t.Fatal("retry after an unknown outcome changed the replacement payload")
					}
				}
				if scenario == "empty" {
					wantBatches, wantCalls = 0, 0
				}
				if scenario == "foreign_overlap" {
					wantBatches, wantCalls = 0, 2
				}
				if batches != wantBatches || len(calls) != wantCalls || (err != nil) != (scenario == "write_failure" || scenario == "foreign_overlap") {
					t.Fatalf("batches=%d err=%v calls=%v", batches, err, calls)
				}
			})
		})
	}
}

func TestStage102SheetsCancellationWhileRetrying(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		firstWrite := make(chan struct{})
		writes := 0
		client := newSheetFixture(t, func(req *http.Request) (*http.Response, error) {
			switch {
			case req.Method == http.MethodGet && strings.Contains(req.URL.Path, "/values/"):
				return sheetFixtureResponse(req, 200, `{}`)
			case req.Method == http.MethodGet:
				return sheetFixtureResponse(req, 200, `{"sheets":[{"properties":{"sheetId":17,"title":"O'Reilly","sheetType":"GRID","gridProperties":{"rowCount":20,"columnCount":12}}}]}`)
			case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, ":batchUpdate"):
				writes++
				if writes == 1 {
					close(firstWrite)
				}
				return sheetFixtureResponse(req, 503, `{"error":{"code":503,"message":"temporary failure"}}`)
			}
			return nil, errors.New("unexpected call")
		})
		done := make(chan error, 1)
		start := time.Now()
		go func() { done <- client.SyncMovies(ctx, []storage.Movie{{Filename: "New.mkv"}}) }()
		<-firstWrite
		synctest.Wait() // the first retry timer is armed and the goroutine is blocked
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) || writes != 1 || time.Since(start) != 0 {
			t.Fatalf("retry did not stop immediately: writes=%d duration=%s err=%v", writes, time.Since(start), err)
		}
	})
}
