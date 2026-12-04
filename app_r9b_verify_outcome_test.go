package main

import (
	"io"
	"net/http"
	"strings"
	"sync"
)

type r9bRecorder struct {
	mu    sync.Mutex
	calls []string
}

type r9bResp struct {
	status int
	body   string
	err    error
}

func (r *r9bRecorder) roundTrip(handler func(*http.Request) r9bResp) roundTripFunc {
	return func(req *http.Request) (*http.Response, error) {
		q := req.URL.Query()
		q.Del("api_key")
		r.mu.Lock()
		r.calls = append(r.calls, req.Method+" "+req.URL.Path+"?"+q.Encode())
		r.mu.Unlock()
		resp := handler(req)
		if resp.err != nil {
			return nil, resp.err
		}
		return &http.Response{
			StatusCode: resp.status,
			Body:       io.NopCloser(strings.NewReader(resp.body)),
			Header:     http.Header{"Content-Type": []string{"application/json"}},
		}, nil
	}
}

func (r *r9bRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func (r *r9bRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func r9bOK(body string) r9bResp { return r9bResp{status: 200, body: body} }

func r9bOutage() r9bResp { return r9bResp{status: 500, body: "fixture outage"} }
