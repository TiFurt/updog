package server

import (
	"bytes"
	"encoding/json"
	"html/template"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/TiFurt/updog/internal/checker"
)

// maxJSONBody caps the request body the JSON API will read, to bound memory.
const maxJSONBody = 1 << 20 // 1 MiB

// Server wires the HTTP handlers to a checker and the embedded assets.
type Server struct {
	checker  *checker.Checker
	tmpl     *template.Template
	static   http.Handler
	maxURLs  int
	defaults []string
	log      *slog.Logger
}

// viewModel is the data passed to index.html.
type viewModel struct {
	URLsText string
	Results  []checker.Result
	Rejected []Rejection
	MaxURLs  int
}

// apiResponse is the JSON shape returned by /api/check.
type apiResponse struct {
	Results  []checker.Result `json:"results"`
	Rejected []Rejection      `json:"rejected,omitempty"`
}

// New builds a Server. tmplFS and staticFS are injected as fs.FS so tests can
// supply in-memory fixtures instead of the embedded production assets.
func New(c *checker.Checker, tmplFS, staticFS fs.FS, maxURLs int, defaults []string, log *slog.Logger) (*Server, error) {
	tmpl, err := template.New("updog").Funcs(templateFuncs()).ParseFS(tmplFS, "*.html")
	if err != nil {
		return nil, err
	}
	if log == nil {
		log = slog.Default()
	}
	return &Server{
		checker:  c,
		tmpl:     tmpl,
		static:   http.StripPrefix("/static/", http.FileServer(http.FS(staticFS))),
		maxURLs:  maxURLs,
		defaults: defaults,
		log:      log,
	}, nil
}

func templateFuncs() template.FuncMap {
	return template.FuncMap{
		"statusClass": func(r checker.Result) string {
			if r.Up {
				return "up"
			}
			return "down"
		},
	}
}

// Handler returns the fully-wired HTTP handler, wrapped in logging and
// panic-recovery middleware.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("POST /check", s.handleCheckForm)
	mux.HandleFunc("GET /api/check", s.handleAPICheck)
	mux.HandleFunc("POST /api/check", s.handleAPICheck)
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.Handle("GET /static/", s.static)
	return s.recoverer(s.securityHeaders(s.logger(mux)))
}

// securityHeaders adds defensive headers to every response. The CSP allows the
// Google Fonts CDN the dashboard uses and inline style attributes (the latency
// bars), but otherwise locks the page down to same-origin assets.
func (s *Server) securityHeaders(next http.Handler) http.Handler {
	const csp = "default-src 'self'; " +
		"style-src 'self' 'unsafe-inline' https://fonts.googleapis.com; " +
		"font-src 'self' https://fonts.gstatic.com; " +
		"img-src 'self' data:; script-src 'self'; base-uri 'none'; frame-ancestors 'none'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Content-Security-Policy", csp)
		next.ServeHTTP(w, r)
	})
}

// handleIndex renders the dashboard. The "GET /" pattern is a catch-all, so we
// return 404 for any path other than the root.
func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	s.render(w, viewModel{
		URLsText: strings.Join(s.defaults, "\n"),
		MaxURLs:  s.maxURLs,
	})
}

// handleCheckForm is the no-JavaScript fallback: it parses the textarea, runs
// the checks, and re-renders the full page with the results.
func (s *Server) handleCheckForm(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	raw := r.FormValue("urls")
	clean, rejected := ParseURLs(raw, s.maxURLs)
	results := s.checker.CheckAll(r.Context(), clean)
	s.render(w, viewModel{
		URLsText: raw,
		Results:  results,
		Rejected: rejected,
		MaxURLs:  s.maxURLs,
	})
}

// handleAPICheck is the JSON API used by app.js. It accepts a JSON body
// {"urls":[...]}, a form field, or repeated ?url= query parameters.
func (s *Server) handleAPICheck(w http.ResponseWriter, r *http.Request) {
	var raw string
	switch {
	case r.Method == http.MethodGet:
		q := r.URL.Query()
		if urls, ok := q["url"]; ok {
			raw = strings.Join(urls, "\n")
		} else {
			raw = q.Get("urls")
		}
	case strings.HasPrefix(r.Header.Get("Content-Type"), "application/json"):
		var body struct {
			URLs []string `json:"urls"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, maxJSONBody)).Decode(&body); err != nil {
			s.writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
			return
		}
		raw = strings.Join(body.URLs, "\n")
	default:
		if err := r.ParseForm(); err == nil {
			raw = r.FormValue("urls")
		}
	}

	clean, rejected := ParseURLs(raw, s.maxURLs)
	results := s.checker.CheckAll(r.Context(), clean)
	s.writeJSON(w, http.StatusOK, apiResponse{Results: results, Rejected: rejected})
}

// handleHealthz is a dependency-free liveness probe for Render's health check.
func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// render executes index.html into a buffer first, so a template error becomes a
// clean 500 rather than a half-written response.
func (s *Server) render(w http.ResponseWriter, vm viewModel) {
	var buf bytes.Buffer
	if err := s.tmpl.ExecuteTemplate(&buf, "index.html", vm); err != nil {
		s.log.Error("template render failed", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = buf.WriteTo(w)
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		s.log.Error("json encode failed", "err", err)
	}
}

// logger records method, path, status and duration for each request.
func (s *Server) logger(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		s.log.Info("request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", sw.status,
			"dur", time.Since(start).String(),
		)
	})
}

// recoverer turns a handler panic into a 500 instead of crashing the process.
func (s *Server) recoverer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if rec := recover(); rec != nil {
				s.log.Error("panic recovered", "err", rec, "path", r.URL.Path)
				http.Error(w, "internal error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// statusWriter captures the response status code for logging.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}
