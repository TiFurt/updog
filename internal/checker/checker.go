// Package checker performs concurrent uptime checks against a list of URLs.
//
// The headline property is that checking N URLs takes about as long as the
// single slowest check, not the sum: every URL is probed in its own goroutine,
// bounded only by a counting semaphore that exists as a safety valve against a
// pathologically large input. See CheckAll for the concurrency details.
package checker

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Result is the outcome of probing a single URL.
type Result struct {
	URL        string        `json:"url"`
	Up         bool          `json:"up"`
	StatusCode int           `json:"statusCode"` // 0 when the request never completed
	Latency    time.Duration `json:"-"`          // canonical value; LatencyMS is the wire form
	LatencyMS  int64         `json:"latencyMs"`  // Latency in ms, for JSON and templates
	Error      string        `json:"error,omitempty"`
	CheckedAt  time.Time     `json:"checkedAt"`
}

// Checker probes URLs concurrently. It is safe for concurrent use; build one
// with New and reuse it for the lifetime of the process so its HTTP connection
// pool is shared across checks.
type Checker struct {
	client         *http.Client
	timeout        time.Duration
	maxConcurrency int
	userAgent      string
	allowPrivate   bool             // when false, refuse to dial private/loopback/link-local IPs (SSRF guard)
	now            func() time.Time // injectable clock for deterministic tests
}

// Option configures a Checker in New.
type Option func(*Checker)

// Defaults applied by New before options run.
const (
	defaultTimeout        = 5 * time.Second
	defaultMaxConcurrency = 50
	defaultUserAgent      = "UpDog/1.0 (+https://up-dog.furtado.dev.br)"
	maxRedirects          = 5
	maxDrainBytes         = 32 << 10 // cap the body drain so a hostile target can't stream forever
)

// errBlockedAddress is returned by the dial Control hook when a check targets a
// private, loopback or link-local address while allowPrivate is false.
var errBlockedAddress = errors.New("blocked private, loopback or link-local address")

// New builds a Checker with sensible defaults, then applies opts.
func New(opts ...Option) *Checker {
	c := &Checker{
		timeout:        defaultTimeout,
		maxConcurrency: defaultMaxConcurrency,
		userAgent:      defaultUserAgent,
		now:            time.Now,
	}
	for _, opt := range opts {
		opt(c)
	}
	if c.maxConcurrency < 1 {
		c.maxConcurrency = 1
	}
	if c.client == nil {
		c.client = defaultClient(c.allowPrivate)
	}
	return c
}

// WithTimeout sets the per-request timeout applied to each individual check.
func WithTimeout(d time.Duration) Option {
	return func(c *Checker) {
		if d > 0 {
			c.timeout = d
		}
	}
}

// WithMaxConcurrency caps the number of checks running at once.
func WithMaxConcurrency(n int) Option {
	return func(c *Checker) { c.maxConcurrency = n }
}

// WithUserAgent overrides the User-Agent header sent with each request.
func WithUserAgent(ua string) Option {
	return func(c *Checker) {
		if ua != "" {
			c.userAgent = ua
		}
	}
}

// WithAllowPrivate, when true, permits checks against private, loopback and
// link-local addresses. It defaults to false so a public deployment can't be
// turned into a probe of internal hosts or the cloud metadata endpoint.
func WithAllowPrivate(allow bool) Option {
	return func(c *Checker) { c.allowPrivate = allow }
}

// WithHTTPClient injects a custom HTTP client. Mainly a test seam; production
// uses the tuned client built by New.
func WithHTTPClient(client *http.Client) Option {
	return func(c *Checker) { c.client = client }
}

// WithClock injects the clock used to stamp Result.CheckedAt. Test seam.
func WithClock(now func() time.Time) Option {
	return func(c *Checker) {
		if now != nil {
			c.now = now
		}
	}
}

func defaultClient(allowPrivate bool) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	if !allowPrivate {
		// Control runs on the post-DNS resolved address for every dial,
		// including redirect targets, so it also closes the DNS-rebinding gap a
		// parse-time hostname check would leave open. This is a demo-grade SSRF
		// guard, not a substitute for a real network egress policy.
		dialer.Control = func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if ip := net.ParseIP(host); ip != nil && (ip.IsLoopback() || ip.IsPrivate() ||
				ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified()) {
				return errBlockedAddress
			}
			return nil
		}
	}
	return &http.Client{
		// No Client.Timeout on purpose: each check uses a context deadline
		// derived from the caller's context (see CheckOne), so cancellation
		// composes with server shutdown and client disconnects. Client.Timeout
		// would not compose that way.
		Transport: &http.Transport{
			DialContext:         dialer.DialContext,
			MaxIdleConns:        100,
			MaxIdleConnsPerHost: 4,
			IdleConnTimeout:     90 * time.Second,
			ForceAttemptHTTP2:   true,
		},
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return http.ErrUseLastResponse // stop following; report what we landed on
			}
			return nil
		},
	}
}

// CheckAll probes every URL concurrently and returns the results in the same
// order as the input. The returned slice always has len(urls) entries.
//
// Concurrency is bounded by a counting semaphore. For typical inputs the cap
// is at least len(urls), so every check runs at once and the call takes about
// as long as the slowest single check rather than the sum. Cancelling ctx
// short-circuits any not-yet-started check into a down result.
func (c *Checker) CheckAll(ctx context.Context, urls []string) []Result {
	// Preallocate so each goroutine writes its own distinct index. Distinct
	// indices are independent memory locations, so there is no data race and no
	// need for a results channel or a reordering step — input order is kept.
	results := make([]Result, len(urls))
	sem := make(chan struct{}, c.maxConcurrency) // counting semaphore; never closed
	var wg sync.WaitGroup

	for i, u := range urls {
		wg.Add(1)
		go func(i int, u string) {
			defer wg.Done()

			// Acquire a semaphore slot, or bail out if the context is already
			// done so a cancelled batch returns promptly.
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				results[i] = c.canceledResult(u, ctx.Err())
				return
			}

			results[i] = c.CheckOne(ctx, u)
		}(i, u)
	}

	wg.Wait() // synchronous: no goroutine outlives this call
	return results
}

// CheckOne probes a single URL and classifies the outcome.
//
// A check is "up" when the server responds with a status code below 500: the
// host is alive and answering, even if it returns 404 or 401. A 5xx, a
// transport error (DNS, connection refused, TLS), a timeout, or a malformed
// URL all count as "down".
func (c *Checker) CheckOne(ctx context.Context, rawURL string) Result {
	res := Result{URL: rawURL, CheckedAt: c.now()}

	reqCtx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		res.Error = "invalid URL: " + err.Error()
		return res
	}
	req.Header.Set("User-Agent", c.userAgent)

	start := time.Now()
	resp, err := c.client.Do(req)
	res.Latency = time.Since(start)
	res.LatencyMS = res.Latency.Milliseconds()

	if err != nil {
		res.Error = c.classifyError(err)
		return res
	}
	defer resp.Body.Close()
	// Drain (a bounded prefix of) the body so the keep-alive connection returns
	// to the pool. We use GET (not HEAD) because HEAD is handled inconsistently
	// across servers; the cap stops a hostile target from streaming forever,
	// since we only care about the status code, not the body.
	_, _ = io.CopyN(io.Discard, resp.Body, maxDrainBytes)

	res.StatusCode = resp.StatusCode
	res.Up = resp.StatusCode < 500
	if !res.Up {
		res.Error = http.StatusText(resp.StatusCode)
	}
	return res
}

// canceledResult builds a down result for a check that never started because
// the context was cancelled before a semaphore slot was free.
func (c *Checker) canceledResult(rawURL string, err error) Result {
	res := Result{URL: rawURL, CheckedAt: c.now()}
	if errors.Is(err, context.DeadlineExceeded) {
		res.Error = "timeout after " + c.timeout.String()
	} else {
		res.Error = "canceled"
	}
	return res
}

// classifyError turns a transport error into a short, human-readable message.
func (c *Checker) classifyError(err error) string {
	switch {
	case errors.Is(err, errBlockedAddress):
		return "blocked private address"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout after " + c.timeout.String()
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return "timeout after " + c.timeout.String()
	}
	msg := err.Error()
	switch {
	case strings.Contains(msg, "no such host"):
		return "dns lookup failed"
	case strings.Contains(msg, "connection refused"):
		return "connection refused"
	case strings.Contains(msg, "certificate"), strings.Contains(msg, "x509"):
		return "tls error"
	}
	// Strip the noisy "Get \"url\":" prefix that url.Error adds, keep the cause.
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		return urlErr.Err.Error()
	}
	return msg
}
