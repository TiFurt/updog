package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/TiFurt/updog/internal/checker"
)

// A minimal stand-in for the real index.html so server tests don't depend on
// the production markup. It exercises the same fields and template funcs.
const testIndexTmpl = `<!doctype html><html><body>
<form method="post" action="/check"><textarea name="urls">{{.URLsText}}</textarea></form>
{{range .Results}}<div class="result {{statusClass .}}">{{.URL}} {{.StatusCode}}</div>{{end}}
{{range .Rejected}}<div class="rejected">{{.Line}}: {{.Reason}}</div>{{end}}
</body></html>`

func newTestHandler(t *testing.T) http.Handler {
	t.Helper()
	tmplFS := fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte(testIndexTmpl)},
	}
	staticFS := fstest.MapFS{
		"style.css": &fstest.MapFile{Data: []byte("body{color:red}")},
	}
	chk := checker.New(checker.WithTimeout(2*time.Second), checker.WithAllowPrivate(true))
	srv, err := New(chk, tmplFS, staticFS, 50, nil, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return srv.Handler()
}

// upstream returns a test server that always answers 200.
func upstream(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestRoutes(t *testing.T) {
	up := upstream(t)
	h := newTestHandler(t)

	tests := []struct {
		name        string
		method      string
		target      string
		body        io.Reader
		ctype       string
		wantStatus  int
		wantCTSub   string
		wantBodyHas []string
	}{
		{
			name:        "index renders the form",
			method:      "GET",
			target:      "/",
			wantStatus:  200,
			wantCTSub:   "text/html",
			wantBodyHas: []string{"<textarea", "</form>"},
		},
		{
			name:        "healthz returns ok json",
			method:      "GET",
			target:      "/healthz",
			wantStatus:  200,
			wantCTSub:   "application/json",
			wantBodyHas: []string{`"status":"ok"`},
		},
		{
			name:       "static asset is served",
			method:     "GET",
			target:     "/static/style.css",
			wantStatus: 200,
			wantCTSub:  "text/css",
		},
		{
			name:       "unknown path is 404",
			method:     "GET",
			target:     "/nope",
			wantStatus: 404,
		},
		{
			name:       "wrong method on root is 405",
			method:     "DELETE",
			target:     "/",
			wantStatus: 405,
		},
		{
			name:        "form check renders results",
			method:      "POST",
			target:      "/check",
			body:        strings.NewReader("urls=" + url.QueryEscape(up.URL)),
			ctype:       "application/x-www-form-urlencoded",
			wantStatus:  200,
			wantCTSub:   "text/html",
			wantBodyHas: []string{up.URL, "200"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, tt.target, tt.body)
			if tt.ctype != "" {
				req.Header.Set("Content-Type", tt.ctype)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tt.wantStatus {
				t.Errorf("status = %d, want %d", rec.Code, tt.wantStatus)
			}
			if tt.wantCTSub != "" && !strings.Contains(rec.Header().Get("Content-Type"), tt.wantCTSub) {
				t.Errorf("Content-Type = %q, want substring %q", rec.Header().Get("Content-Type"), tt.wantCTSub)
			}
			body := rec.Body.String()
			for _, sub := range tt.wantBodyHas {
				if !strings.Contains(body, sub) {
					t.Errorf("body missing %q\nbody:\n%s", sub, body)
				}
			}
		})
	}
}

func TestAPICheckJSON(t *testing.T) {
	up := upstream(t)
	h := newTestHandler(t)

	// Two distinct URLs (different paths) so dedup keeps both.
	body := `{"urls":["` + up.URL + `/a","` + up.URL + `/b"]}`
	req := httptest.NewRequest("POST", "/api/check", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}

	var resp struct {
		Results []struct {
			URL        string `json:"url"`
			Up         bool   `json:"up"`
			StatusCode int    `json:"statusCode"`
			LatencyMS  int64  `json:"latencyMs"`
			CheckedAt  string `json:"checkedAt"`
		} `json:"results"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v\nbody: %s", err, rec.Body.String())
	}
	if len(resp.Results) != 2 {
		t.Fatalf("results = %d, want 2", len(resp.Results))
	}
	for i, r := range resp.Results {
		if !r.Up || r.StatusCode != 200 {
			t.Errorf("result[%d]: up=%v status=%d, want up/200", i, r.Up, r.StatusCode)
		}
		if r.URL == "" || r.CheckedAt == "" {
			t.Errorf("result[%d]: missing url/checkedAt: %+v", i, r)
		}
	}
}

func TestAPICheckGETQuery(t *testing.T) {
	up := upstream(t)
	h := newTestHandler(t)

	target := "/api/check?url=" + url.QueryEscape(up.URL)
	req := httptest.NewRequest("GET", target, nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var resp apiResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.Results) != 1 {
		t.Errorf("results = %d, want 1", len(resp.Results))
	}
}

// TestAPICheckCancellation proves the handler propagates request-context
// cancellation down into the checker and returns promptly.
func TestAPICheckCancellation(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(200)
	}))
	defer slow.Close()

	h := newTestHandler(t)
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest("GET", "/api/check?url="+url.QueryEscape(slow.URL), nil).WithContext(ctx)
	rec := httptest.NewRecorder()

	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	start := time.Now()
	h.ServeHTTP(rec, req)
	if elapsed := time.Since(start); elapsed > 1*time.Second {
		t.Errorf("handler took %v after cancellation; expected a prompt return", elapsed)
	}
}

func TestAPICheckBadJSON(t *testing.T) {
	h := newTestHandler(t)
	req := httptest.NewRequest("POST", "/api/check", strings.NewReader("{not json"))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != 400 {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "invalid JSON body") {
		t.Errorf("body = %q, want 'invalid JSON body'", rec.Body.String())
	}
}

func TestEmptyInputs(t *testing.T) {
	h := newTestHandler(t)

	// Form POST with no URLs renders without panicking and with no rows.
	form := httptest.NewRequest("POST", "/check", strings.NewReader("urls="))
	form.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, form)
	if rec.Code != 200 {
		t.Errorf("form status = %d, want 200", rec.Code)
	}

	// JSON POST with an empty list returns 200 and an empty (non-null) array.
	j := httptest.NewRequest("POST", "/api/check", strings.NewReader(`{"urls":[]}`))
	j.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, j)
	if rec2.Code != 200 {
		t.Fatalf("json status = %d, want 200", rec2.Code)
	}
	if !strings.Contains(rec2.Body.String(), `"results":[]`) {
		t.Errorf("body = %q, want an empty results array", rec2.Body.String())
	}
}

func TestRejectedSurfaced(t *testing.T) {
	h := newTestHandler(t)
	req := httptest.NewRequest("POST", "/api/check", strings.NewReader(`{"urls":["ftp://files.example.com"]}`))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	var resp apiResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(resp.Rejected) != 1 {
		t.Errorf("rejected = %v, want 1 entry", resp.Rejected)
	}
}
