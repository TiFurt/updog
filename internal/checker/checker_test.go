package checker

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// newTestChecker builds a checker allowed to dial loopback addresses, since the
// tests target httptest servers on 127.0.0.1. Production defaults to blocking
// private/loopback/link-local addresses (the SSRF guard).
func newTestChecker(opts ...Option) *Checker {
	return New(append(opts, WithAllowPrivate(true))...)
}

func TestCheckOne(t *testing.T) {
	// A server that is started then immediately closed, so connecting to its
	// address yields a connection-refused error.
	closed := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	closedURL := closed.URL
	closed.Close()

	tests := []struct {
		name       string
		handler    http.HandlerFunc
		url        string // overrides the test-server URL when non-empty
		timeout    time.Duration
		wantUp     bool
		wantStatus int
		wantErrSub string
	}{
		{
			name:       "200 ok",
			handler:    func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) },
			wantUp:     true,
			wantStatus: 200,
		},
		{
			name: "301 redirect followed to 200",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/final" {
					w.WriteHeader(200)
					return
				}
				http.Redirect(w, r, "/final", http.StatusMovedPermanently)
			},
			wantUp:     true,
			wantStatus: 200,
		},
		{
			// 4xx means the server is alive and answering, so it is "up"; the
			// status code carries the detail, and Error stays empty (it is
			// reserved for genuine failures that make a host "down").
			name:       "404 is up with no error",
			handler:    func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(404) },
			wantUp:     true,
			wantStatus: 404,
		},
		{
			name:       "401 is up with no error",
			handler:    func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(401) },
			wantUp:     true,
			wantStatus: 401,
		},
		{
			name:       "500 is down",
			handler:    func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(500) },
			wantUp:     false,
			wantStatus: 500,
			wantErrSub: "Internal Server Error",
		},
		{
			name:       "503 is down",
			handler:    func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) },
			wantUp:     false,
			wantStatus: 503,
			wantErrSub: "Service Unavailable",
		},
		{
			name: "slow times out",
			handler: func(w http.ResponseWriter, r *http.Request) {
				time.Sleep(200 * time.Millisecond)
				w.WriteHeader(200)
			},
			timeout:    50 * time.Millisecond,
			wantUp:     false,
			wantStatus: 0,
			wantErrSub: "timeout",
		},
		{
			name:       "connection refused",
			url:        closedURL,
			wantUp:     false,
			wantStatus: 0,
			wantErrSub: "connection refused",
		},
		{
			name:       "malformed url",
			url:        "://nope",
			wantUp:     false,
			wantStatus: 0,
			wantErrSub: "invalid URL",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			target := tt.url
			if tt.handler != nil {
				srv := httptest.NewServer(tt.handler)
				defer srv.Close()
				target = srv.URL
			}
			timeout := tt.timeout
			if timeout == 0 {
				timeout = 2 * time.Second
			}

			c := newTestChecker(WithTimeout(timeout))
			got := c.CheckOne(context.Background(), target)

			if got.Up != tt.wantUp {
				t.Errorf("Up = %v, want %v (err=%q status=%d)", got.Up, tt.wantUp, got.Error, got.StatusCode)
			}
			if got.StatusCode != tt.wantStatus {
				t.Errorf("StatusCode = %d, want %d", got.StatusCode, tt.wantStatus)
			}
			if tt.wantErrSub != "" && !strings.Contains(got.Error, tt.wantErrSub) {
				t.Errorf("Error = %q, want substring %q", got.Error, tt.wantErrSub)
			}
			if got.URL != target {
				t.Errorf("URL = %q, want %q", got.URL, target)
			}
		})
	}
}

// TestCheckAll_ConcurrencyIsFast is the headline proof: N checks against a
// server that sleeps 100ms each complete in roughly 100ms, not N*100ms.
func TestCheckAll_ConcurrencyIsFast(t *testing.T) {
	const n = 20
	const delay = 100 * time.Millisecond

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(delay)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	urls := make([]string, n)
	for i := range urls {
		urls[i] = srv.URL
	}

	c := newTestChecker(WithTimeout(2*time.Second), WithMaxConcurrency(n))
	start := time.Now()
	results := c.CheckAll(context.Background(), urls)
	elapsed := time.Since(start)

	// Serial would be n*delay (2s). A budget well under that proves concurrency
	// without demanding near-ideal latency, which keeps the test stable on a
	// loaded CI runner. The cap test below proves bounding structurally.
	if elapsed > 600*time.Millisecond {
		t.Errorf("CheckAll took %v for %d concurrent checks; expected far below the serial sum of %v",
			elapsed, n, time.Duration(n)*delay)
	}
	for i, r := range results {
		if !r.Up || r.StatusCode != 200 {
			t.Errorf("result[%d]: Up=%v Status=%d, want up/200", i, r.Up, r.StatusCode)
		}
	}
}

// TestCheckAll_RespectsConcurrencyCap proves the semaphore actually bounds
// in-flight work: with cap 2 the peak concurrency never exceeds 2 and the
// batch serializes into waves.
func TestCheckAll_RespectsConcurrencyCap(t *testing.T) {
	const cap = 2
	const total = 6
	const delay = 100 * time.Millisecond

	var inFlight, peak int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cur := atomic.AddInt64(&inFlight, 1)
		for { // record the high-water mark
			old := atomic.LoadInt64(&peak)
			if cur <= old || atomic.CompareAndSwapInt64(&peak, old, cur) {
				break
			}
		}
		time.Sleep(delay)
		atomic.AddInt64(&inFlight, -1)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	urls := make([]string, total)
	for i := range urls {
		urls[i] = srv.URL
	}

	c := newTestChecker(WithTimeout(2*time.Second), WithMaxConcurrency(cap))
	start := time.Now()
	c.CheckAll(context.Background(), urls)
	elapsed := time.Since(start)

	if got := atomic.LoadInt64(&peak); got > cap {
		t.Errorf("peak in-flight = %d, want <= %d", got, cap)
	}
	// total/cap = 3 waves of ~100ms.
	if elapsed < 250*time.Millisecond {
		t.Errorf("elapsed = %v, expected >= ~3 waves; the cap did not serialize", elapsed)
	}
}

// TestCheckAll_PreservesInputOrder makes completion order the reverse of input
// order (earlier indices sleep longer) and asserts results still line up.
func TestCheckAll_PreservesInputOrder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var code, delayMS int
		fmt.Sscanf(r.URL.Path, "/%d/%d", &code, &delayMS)
		time.Sleep(time.Duration(delayMS) * time.Millisecond)
		w.WriteHeader(code)
	}))
	defer srv.Close()

	codes := []int{200, 404, 201, 202, 418}
	urls := make([]string, len(codes))
	for i, code := range codes {
		delayMS := (len(codes) - i) * 20 // earlier index -> longer delay
		urls[i] = fmt.Sprintf("%s/%d/%d", srv.URL, code, delayMS)
	}

	c := newTestChecker(WithTimeout(2 * time.Second))
	results := c.CheckAll(context.Background(), urls)

	for i := range urls {
		if results[i].URL != urls[i] {
			t.Errorf("results[%d].URL = %q, want %q", i, results[i].URL, urls[i])
		}
		if results[i].StatusCode != codes[i] {
			t.Errorf("results[%d].StatusCode = %d, want %d", i, results[i].StatusCode, codes[i])
		}
	}
}

// TestCheckAll_ContextCancellation cancels mid-flight and asserts a prompt
// return with all results marked down.
func TestCheckAll_ContextCancellation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	urls := make([]string, 5)
	for i := range urls {
		urls[i] = srv.URL
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(50 * time.Millisecond)
		cancel()
	}()

	c := newTestChecker(WithTimeout(5 * time.Second))
	start := time.Now()
	results := c.CheckAll(ctx, urls)
	elapsed := time.Since(start)

	if elapsed > 1*time.Second {
		t.Errorf("CheckAll took %v after cancellation; expected a prompt return", elapsed)
	}
	for i, r := range results {
		if r.Up {
			t.Errorf("result[%d] Up=true, want down after cancellation", i)
		}
		if !strings.Contains(r.Error, "cancel") && !strings.Contains(r.Error, "timeout") {
			t.Errorf("result[%d] Error=%q, want a cancellation/timeout reason", i, r.Error)
		}
	}
}

// TestClassifyError hermetically covers the transport-error classification
// branches without needing real network failures.
func TestClassifyError(t *testing.T) {
	c := newTestChecker()
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"deadline", context.DeadlineExceeded, "timeout after"},
		{"canceled", context.Canceled, "canceled"},
		{"dns", &url.Error{Op: "Get", URL: "http://x", Err: errors.New("dial tcp: lookup x: no such host")}, "dns lookup failed"},
		{"refused", &url.Error{Op: "Get", URL: "http://x", Err: errors.New("dial tcp 1.2.3.4:80: connect: connection refused")}, "connection refused"},
		{"tls", &url.Error{Op: "Get", URL: "https://x", Err: errors.New("x509: certificate signed by unknown authority")}, "tls error"},
		{"blocked", &url.Error{Op: "Get", URL: "http://127.0.0.1", Err: errBlockedAddress}, "blocked private address"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := c.classifyError(tt.err); !strings.Contains(got, tt.want) {
				t.Errorf("classifyError(%v) = %q, want substring %q", tt.err, got, tt.want)
			}
		})
	}
}

// TestCheckOne_BlocksPrivateByDefault verifies the SSRF guard refuses internal
// targets when allowPrivate is false (the default).
func TestCheckOne_BlocksPrivateByDefault(t *testing.T) {
	c := New(WithTimeout(2 * time.Second)) // default: allowPrivate=false
	targets := []string{
		"http://127.0.0.1:9/",
		"http://169.254.169.254/latest/meta-data/", // cloud metadata endpoint
		"http://10.0.0.1/",
	}
	for _, target := range targets {
		got := c.CheckOne(context.Background(), target)
		if got.Up {
			t.Errorf("CheckOne(%q) Up=true, want blocked/down", target)
		}
		if !strings.Contains(got.Error, "blocked") {
			t.Errorf("CheckOne(%q) Error=%q, want 'blocked'", target, got.Error)
		}
	}
}

// TestCheckAll_CancellationBailBranch forces all but the first check to wait at
// the semaphore (maxConcurrency=1), so cancellation exercises the
// canceledResult bail branch rather than an in-flight HTTP cancellation.
func TestCheckAll_CancellationBailBranch(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(2 * time.Second)
		w.WriteHeader(200)
	}))
	defer srv.Close()

	urls := make([]string, 5)
	for i := range urls {
		urls[i] = srv.URL
	}

	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(60 * time.Millisecond); cancel() }()

	c := newTestChecker(WithTimeout(5*time.Second), WithMaxConcurrency(1))
	results := c.CheckAll(ctx, urls)
	for i, r := range results {
		if r.Up {
			t.Errorf("result[%d] Up=true, want down", i)
		}
		if !strings.Contains(r.Error, "cancel") {
			t.Errorf("result[%d] Error=%q, want 'cancel'", i, r.Error)
		}
	}
}

// TestCheckAll_NoGoroutineLeak checks the goroutine count returns to baseline,
// proving CheckAll does not leak workers.
func TestCheckAll_NoGoroutineLeak(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	defer srv.Close()

	urls := make([]string, 30)
	for i := range urls {
		urls[i] = srv.URL
	}

	c := newTestChecker()
	c.CheckAll(context.Background(), urls) // warm up idle connections/goroutines

	before := runtime.NumGoroutine()
	for i := 0; i < 5; i++ {
		c.CheckAll(context.Background(), urls)
	}
	time.Sleep(100 * time.Millisecond) // let idle conns/timers wind down
	after := runtime.NumGoroutine()

	if after > before+10 {
		t.Errorf("goroutines grew from %d to %d; possible leak", before, after)
	}
}
