package sheets

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"movielist-app/internal/config"
	"movielist-app/internal/storage"

	"google.golang.org/api/option"
	google "google.golang.org/api/sheets/v4"
)

type stage101Transport func(*http.Request) (*http.Response, error)

func (f stage101Transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestStage101SheetsPartialFailure(t *testing.T) {
	for _, cancelUpdate := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel_%t", cancelUpdate), func(t *testing.T) {
			t.Parallel()
			type contextKey struct{}
			ctx, cancel := context.WithCancel(context.WithValue(t.Context(), contextKey{}, "fixture"))
			defer cancel()
			remoteHasData := true
			var clear, update int
			var cancelledAt time.Time
			service, err := google.NewService(t.Context(), option.WithHTTPClient(&http.Client{Transport: stage101Transport(func(req *http.Request) (*http.Response, error) {
				if req.Context().Value(contextKey{}) != "fixture" {
					t.Error("sync context not propagated")
				}
				status, body := http.StatusOK, `{}`
				switch {
				case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/base:clear"):
					clear++
					remoteHasData = false
				case req.Method == http.MethodPut && strings.Contains(req.URL.Path, "base!A1:J2"):
					update++
					if req.URL.Query().Get("valueInputOption") != "RAW" || clear != 1 {
						t.Error("Update did not follow Clear in RAW mode")
					}
					if cancelUpdate {
						if update == 1 {
							cancelledAt = time.Now()
							cancel()
						}
						return nil, req.Context().Err()
					}
					status, body = http.StatusServiceUnavailable, `{"error":{"code":503,"message":"synthetic update failure"}}`
				default:
					t.Errorf("unexpected SDK request %s %s", req.Method, req.URL.Path)
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
			})}))
			if err != nil {
				t.Fatal(err)
			}
			client := Client{cfg: &config.Config{GoogleSheetURL: "synthetic"}, service: service}
			err = client.SyncMovies(ctx, []storage.Movie{{Filename: "Synthetic.mkv", TitleEN: "=literal"}})
			if err == nil || clear != 1 || remoteHasData || (!cancelUpdate && update != 3) {
				t.Fatalf("clear=%d update=%d remoteHasData=%t err=%v", clear, update, remoteHasData, err)
			}
			if cancelUpdate && (cancelledAt.IsZero() || time.Since(cancelledAt) < 10*time.Second || ctx.Err() == nil) {
				t.Fatalf("retry did not exhibit both fixed sleeps: cancelledAt=%v err=%v", cancelledAt, err)
			}
			t.Logf("clear=%d update_transport_calls=%d remoteHasData=%t error=%v", clear, update, remoteHasData, err)
			if cancelUpdate {
				t.Logf("return after cancellation: %v", time.Since(cancelledAt))
			}
		})
	}
}
