// Package server is the HTTP side of gueltad.
package server

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	"guelta/internal/metrics"
	"guelta/internal/protocol"
	"guelta/internal/spool"
)

type Limits struct {
	IPPerSecond  float64 `json:"ip_per_second"`
	IPBurst      float64 `json:"ip_burst"`
	AppPerSecond float64 `json:"app_per_second"`
	AppBurst     float64 `json:"app_burst"`
}

type Config struct {
	Prefix         string
	Apps           map[string]string // write key to app ID
	TrustedProxies []netip.Prefix
	CountryHeader  string
	Limits         Limits
}

type Server struct {
	cfg   Config
	spool *spool.Spool
	reg   *metrics.Registry
	now   func() time.Time
	byIP  *limiter[netip.Addr]
	byApp *limiter[string]

	requests, events, rejects, dropped *metrics.Counter
}

func New(cfg Config, sp *spool.Spool, reg *metrics.Registry) *Server {
	s := &Server{
		cfg: cfg, spool: sp, reg: reg, now: time.Now,
		byIP:     newLimiter[netip.Addr](cfg.Limits.IPPerSecond, cfg.Limits.IPBurst),
		byApp:    newLimiter[string](cfg.Limits.AppPerSecond, cfg.Limits.AppBurst),
		requests: reg.Counter("guelta_requests_total"),
		events:   reg.Counter("guelta_events_total"),
		rejects:  reg.Counter("guelta_rejects_total"),
		dropped:  reg.Counter("guelta_client_dropped_total"),
	}
	reg.Gauge("guelta_spool_bytes", func() float64 { return float64(sp.Stats().Bytes) })
	reg.Gauge("guelta_spool_segments", func() float64 { return float64(sp.Stats().Sealed) })
	reg.Gauge("guelta_spool_failed_segments", func() float64 { return float64(sp.Stats().Failed) })
	reg.Gauge("guelta_spool_oldest_seconds", func() float64 {
		if t := sp.Stats().Oldest; !t.IsZero() {
			return time.Since(t).Seconds()
		}
		return 0
	})
	return s
}

// Public returns the handler for the internet-facing listener.
func (s *Server) Public() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+s.cfg.Prefix+"/v1/b", func(w http.ResponseWriter, r *http.Request) {
		status := s.ingest(w, r)
		s.requests.Add(fmt.Sprintf(`status="%d"`, status), 1)
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(status)
	})
	return mux
}

// Private returns the handler for the operator listener.
func (s *Server) Private() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		if err := s.spool.Stats().Err; err != nil {
			http.Error(w, err.Error(), http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ok")
	})
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		s.reg.Write(w)
	})
	return mux
}

func (s *Server) ingest(w http.ResponseWriter, r *http.Request) int {
	// Taken before the body arrives: `sent` is when the client started the attempt, so
	// a slow upload must not look like clock skew.
	received := s.now()
	ip, viaProxy := clientIP(r, s.cfg.TrustedProxies)
	if !s.byIP.allow(limitKey(ip)) {
		return http.StatusTooManyRequests
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, protocol.MaxBody))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			return http.StatusRequestEntityTooLarge
		}
		if errors.Is(err, os.ErrDeadlineExceeded) || errors.Is(err, io.ErrUnexpectedEOF) {
			return http.StatusRequestTimeout
		}
		return http.StatusServiceUnavailable // never a 400: the client would delete its data
	}
	var country string
	if viaProxy && s.cfg.CountryHeader != "" {
		country = countryCode(r.Header.Get(s.cfg.CountryHeader))
	}
	b, err := protocol.Parse(body, received, country, func(key string) (string, bool) {
		app, ok := s.cfg.Apps[key]
		return app, ok
	})
	switch {
	case errors.Is(err, protocol.ErrUnknownKey):
		return http.StatusForbidden
	case errors.Is(err, protocol.ErrTooMany):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, protocol.ErrMalformed):
		return http.StatusBadRequest
	case err != nil:
		return http.StatusInternalServerError
	}
	if !s.byApp.allow(b.App) {
		return http.StatusTooManyRequests
	}
	if err := s.spool.Append(b.Events, b.Rejects); err != nil {
		return http.StatusServiceUnavailable
	}
	app := fmt.Sprintf("app=%q", b.App)
	s.events.Add(app, b.Accepted)
	s.dropped.Add(app, b.Dropped)
	for reason, n := range b.Rejected {
		s.rejects.Add(fmt.Sprintf("%s,reason=%q", app, reason), n)
	}
	return http.StatusNoContent
}

// clientIP returns the nearest address that is not a trusted proxy, and whether the
// request came through one. X-Forwarded-For is ignored from anyone else.
func clientIP(r *http.Request, trusted []netip.Prefix) (ip netip.Addr, viaProxy bool) {
	isTrusted := func(a netip.Addr) bool {
		for _, p := range trusted {
			if p.Contains(a) {
				return true
			}
		}
		return false
	}
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, false
	}
	ip = ap.Addr().Unmap()
	if !isTrusted(ip) {
		return ip, false
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		hop, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		ip = hop.Unmap()
		if !isTrusted(ip) {
			break
		}
	}
	return ip, true
}

func countryCode(s string) string {
	if len(s) == 2 && s[0] >= 'A' && s[0] <= 'Z' && s[1] >= 'A' && s[1] <= 'Z' {
		return s
	}
	return ""
}
