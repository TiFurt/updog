# UpDog 🐶 — a concurrent website uptime monitor

Paste a list of URLs and UpDog checks them **all at the same time**, then shows a
live dashboard: each site's status (up / down), HTTP code, and response time —
with a **Check now** button.

The point of the project is to show off Go's superpower — concurrency. Every URL
is probed in its own goroutine, bounded by a counting semaphore, so checking 20
sites takes about as long as the **single slowest** one, not the sum.

Built entirely on the **Go standard library** — `net/http` (server *and* client),
goroutines, `context` for timeouts, `html/template` for the UI, `embed` to ship a
single self-contained binary. No framework, no third-party dependencies.

**Live:** https://up-dog.furtado.dev.br · part of [furtado.dev.br](https://furtado.dev.br)

---

## Quick start

```bash
go run .
# open http://localhost:8080
```

Build a single static binary:

```bash
go build -o updog .
./updog
```

Run the tests (including the concurrency proof) under the race detector:

```bash
go test -race ./...
```

---

## How it works

```
config ──> checker ──> server ──> main
            (core)     (HTTP)     (wiring + graceful shutdown)
```

- **`internal/checker`** — the concurrency core. `CheckAll` fans out one
  goroutine per URL, bounded by a counting semaphore, and writes each result to
  its own slice index so order is preserved with no shared mutable state.
- **`internal/server`** — `net/http` handlers: a server-rendered dashboard, a
  no-JavaScript form fallback, a JSON API, and a health check.
- **`internal/config`** — environment configuration with sane defaults.
- **`web`** — HTML template + CSS/JS, embedded into the binary via `go:embed`.

### The concurrency core, annotated

```go
func (c *Checker) CheckAll(ctx context.Context, urls []string) []Result {
    results := make([]Result, len(urls))         // each goroutine owns one index
    sem := make(chan struct{}, c.maxConcurrency) // counting semaphore (never closed)
    var wg sync.WaitGroup

    for i, u := range urls {
        wg.Add(1)
        go func(i int, u string) {
            defer wg.Done()
            select {
            case sem <- struct{}{}:               // acquire a slot...
                defer func() { <-sem }()          // ...release it when done
            case <-ctx.Done():                    // ...or bail if cancelled
                results[i] = c.canceledResult(u, ctx.Err())
                return
            }
            results[i] = c.CheckOne(ctx, u)
        }(i, u)
    }

    wg.Wait()                                     // synchronous: no leaked goroutines
    return results
}
```

### Design decisions (the interview cheat sheet)

1. **Counting semaphore, not a worker pool.** The product's defining property is
   *latency = max(checks)*, not throughput. A small worker pool would serialize
   N URLs into waves and break "as fast as the slowest." The semaphore caps
   concurrency only as a safety valve against a pathologically large paste; for
   typical input every check runs at once.
2. **No results channel.** Each goroutine writes its own distinct slice index —
   independent memory locations, so there's no data race (verified with
   `go test -race`) and input order is preserved without a reordering step.
3. **`context.WithTimeout` per request, derived from the caller's context.** A
   client disconnect, a server shutdown, and the per-check deadline all compose
   into one cancellation tree. (`http.Client.Timeout` would *not* compose that
   way, so it's deliberately omitted.)
4. **GET, then drain the body to `io.Discard`.** HEAD is handled inconsistently
   across servers and gives false negatives; draining the body returns the
   keep-alive connection to the pool for reuse.
5. **`statusCode < 500` means up.** One memorable predicate: a 404 or 401 means
   the server is alive and answering (the code is surfaced to the user), while a
   5xx, a timeout, or a transport error (DNS / refused / TLS) means down.
6. **`html/template`** gives contextual auto-escaping — user-pasted URLs are
   XSS-safe by construction.
7. **Graceful shutdown on SIGTERM** (what Render sends on redeploy), with
   `WriteTimeout > check timeout` so a slow batch isn't cut off mid-flight.
8. **`distroless/static-debian12:nonroot`, `CGO_ENABLED=0`** — a static binary
   that still ships CA certificates (so HTTPS checks work) and runs as a
   non-root user.
9. **Security hardening** — because the service fetches user-supplied URLs, a
   dial `Control` hook refuses private/loopback/link-local targets (an SSRF
   guard that covers the cloud metadata endpoint and runs post-DNS, so it also
   closes the rebinding gap); the body drain is capped; and every response
   carries a strict Content-Security-Policy plus the usual security headers.
   Set `UPDOG_ALLOW_PRIVATE=true` to check internal hosts locally.

The tests in `internal/checker/checker_test.go` *prove* the headline property:
20 checks against a server that sleeps 100 ms each complete far below the
2-second serial sum.

---

## Configuration

All optional — UpDog runs with zero config.

| Env var | Default | Purpose |
|---|---|---|
| `PORT` | `8080` | HTTP listen port (Render injects this). |
| `UPDOG_TIMEOUT` | `5s` | Per-request check timeout (`time.ParseDuration`). |
| `UPDOG_MAX_CONCURRENCY` | `50` | Cap on simultaneous checks. |
| `UPDOG_MAX_URLS` | `50` | Max URLs accepted from the textarea (abuse guard). |
| `UPDOG_DEFAULT_URLS` | — | Comma/newline list to prefill the textarea. |
| `UPDOG_USER_AGENT` | `UpDog/1.0 (+…)` | User-Agent sent with each check. |
| `UPDOG_ALLOW_PRIVATE` | `false` | Allow checks against private/loopback/link-local hosts. Off by default (SSRF guard); set `true` to monitor internal hosts. |

---

## HTTP API

```bash
# JSON body (used by the live "Check now" button)
curl -X POST https://up-dog.furtado.dev.br/api/check \
  -H 'Content-Type: application/json' \
  -d '{"urls":["https://example.com","https://github.com"]}'

# Or a plain query, handy from a terminal
curl "https://up-dog.furtado.dev.br/api/check?url=https://example.com"
```

| Route | Purpose |
|---|---|
| `GET /` | Dashboard (server-rendered, works without JS). |
| `POST /check` | No-JS form fallback; re-renders the page with results. |
| `GET\|POST /api/check` | JSON API: `{"results":[...],"rejected":[...]}`. |
| `GET /healthz` | Liveness probe → `{"status":"ok"}`. |

---

## Docker

```bash
docker build -t updog .
docker run --rm -p 8080:8080 -e PORT=8080 updog
# open http://localhost:8080
```

The image is a multi-stage build: a static binary copied into
`gcr.io/distroless/static-debian12:nonroot`.

---

## Deploy for free (Render + Cloudflare)

UpDog is a long-running Go server, so it needs a host that runs a container —
**[Render](https://render.com)**'s free web-service tier fits (no credit card,
750 hours/month; it sleeps after 15 min idle and cold-starts in ~30–60 s).

1. **Push to GitHub** (`TiFurt/updog`).
2. **Render → New → Blueprint**, pick the repo. The committed `render.yaml`
   configures a Docker web service with health check `/healthz`. Deploy — it
   comes up at `https://updog.onrender.com`.
3. **Custom domain:** Render → service → Settings → Custom Domains → add
   `up-dog.furtado.dev.br`. Render shows a CNAME target.
4. **Cloudflare DNS:** add a `CNAME` record `up-dog` → that target, **Proxied
   (orange cloud)**, with SSL/TLS mode **Full (strict)**. If Render's domain
   verification stalls behind the proxy, set the record to **DNS-only** until the
   certificate issues, then re-enable the proxy.
5. Visit **https://up-dog.furtado.dev.br** 🎉

> Other free options that work the same way: **Google Cloud Run** (scales to
> zero, 2M requests/month free) or **Koyeb** (free instance, ~1–5 s cold start).
> Cloudflare Workers can't host a native Go server — it's only used here for DNS.

---

## Possible extensions

- **Background checks** — re-probe every 60 s with a `time.Ticker` + an in-memory
  store, and push updates to the dashboard.
- **Response-time history** — a small sparkline per site.
- **Down alerts** — email/Slack webhook when a site goes down (note: this needs
  an external service, so it steps outside the standard-library-only constraint).

---

Built by [Tiago Furtado](https://furtado.dev.br).
