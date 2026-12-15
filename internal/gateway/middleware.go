package gateway

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"golang.org/x/time/rate"

	"github.com/quangnhut/goshop/internal/platform/auth"
)

var httpDuration = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "goshop_http_request_duration_seconds",
	Help:    "Duration of HTTP requests.",
	Buckets: prometheus.DefBuckets,
}, []string{"route", "status"})

type ctxKey int

const (
	requestIDKey ctxKey = iota
	identityKey
)

func requestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey).(string)
	return id
}

// identity returns the user stored by requireUser.
func identity(ctx context.Context) auth.Identity {
	id, _ := ctx.Value(identityKey).(auth.Identity)
	return id
}

// statusRecorder remembers the response status.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the real writer.
func (s *statusRecorder) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// requestIDs from clients end up in logs, so only harmless ones are kept.
var validRequestID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// route adds tracing, a request ID, logging, metrics and panic recovery. It knows the route
// pattern, so metrics have one series per route and not one per URL.
func (g *Gateway) route(pattern string, h handlerFunc) http.Handler {
	return otelhttp.NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		id := r.Header.Get("X-Request-ID")
		if !validRequestID.MatchString(id) {
			id = uuid.NewString()
		}
		r = r.WithContext(context.WithValue(r.Context(), requestIDKey, id))
		w.Header().Set("X-Request-ID", id)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		rec := &statusRecorder{ResponseWriter: w}
		defer func() {
			p := recover()
			if p == http.ErrAbortHandler { //nolint:errorlint // panic value, never wrapped
				panic(p) // net/http closes the connection
			}
			if p != nil {
				slog.ErrorContext(r.Context(), "panic", "panic", p, "request_id", id, "stack", string(debug.Stack()))
				if rec.status == 0 {
					writeError(rec, r, fmt.Errorf("panic: %v", p))
				}
			}
			took := time.Since(start)
			httpDuration.WithLabelValues(pattern, strconv.Itoa(rec.status)).Observe(took.Seconds())
			slog.InfoContext(r.Context(), "request", "method", r.Method, "path", r.URL.Path, "status", rec.status,
				"duration_ms", took.Milliseconds(), "ip", g.clientIP(r), "request_id", id)
		}()
		if err := h(rec, r); err != nil {
			writeError(rec, r, err)
		}
	}), pattern)
}

func (g *Gateway) requireUser(next handlerFunc) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !ok {
			return errUnauthorized
		}
		id, err := g.verifier.Verify(token)
		if err != nil {
			return errUnauthorized
		}
		return next(w, r.WithContext(context.WithValue(r.Context(), identityKey, id)))
	}
}

func (g *Gateway) requireAdmin(next handlerFunc) handlerFunc {
	return g.requireUser(func(w http.ResponseWriter, r *http.Request) error {
		if identity(r.Context()).Role != auth.RoleAdmin {
			return errForbidden
		}
		return next(w, r)
	})
}

func (g *Gateway) rateLimit(next handlerFunc) handlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		if !g.limiter.allow(g.clientIP(r), time.Now()) {
			w.Header().Set("Retry-After", "60")
			return errRateLimited
		}
		return next(w, r)
	}
}

// cors answers preflight requests and marks responses that browsers may read.
func (g *Gateway) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		w.Header().Add("Vary", "Origin")
		if origin != "" && (slices.Contains(g.cfg.AllowedOrigins, origin) || slices.Contains(g.cfg.AllowedOrigins, "*")) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Expose-Headers", "X-Request-ID")
			if r.Method == http.MethodOptions && r.Header.Get("Access-Control-Request-Method") != "" {
				w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE")
				w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key, X-Request-ID")
				w.Header().Set("Access-Control-Max-Age", "600")
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// clientIP returns the address the outermost trusted proxy saw. Entries further left in
// X-Forwarded-For come from the client and may be forged.
func (g *Gateway) clientIP(r *http.Request) string {
	if n := g.cfg.TrustedProxies; n > 0 {
		hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
		if len(hops) >= n {
			if ip := strings.TrimSpace(hops[len(hops)-n]); net.ParseIP(ip) != nil {
				return ip
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// limiterIdle is how long an unused bucket is kept. By then it is full again.
const limiterIdle = 10 * time.Minute

// ipLimiter keeps one token bucket per IP. Buckets are local to this replica.
type ipLimiter struct {
	mu        sync.Mutex
	perMinute int
	buckets   map[string]*bucket
	lastSweep time.Time
}

type bucket struct {
	*rate.Limiter
	seen time.Time
}

func newIPLimiter(perMinute int) *ipLimiter {
	return &ipLimiter{perMinute: perMinute, buckets: map[string]*bucket{}}
}

func (l *ipLimiter) allow(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now.Sub(l.lastSweep) > limiterIdle {
		l.lastSweep = now
		for k, b := range l.buckets {
			if now.Sub(b.seen) > limiterIdle {
				delete(l.buckets, k)
			}
		}
	}
	b, ok := l.buckets[ip]
	if !ok {
		b = &bucket{Limiter: rate.NewLimiter(rate.Limit(float64(l.perMinute)/60), l.perMinute)}
		l.buckets[ip] = b
	}
	b.seen = now
	return b.AllowN(now, 1)
}
