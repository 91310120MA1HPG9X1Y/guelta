package server

import (
	"bytes"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"guelta/internal/appkey"
	"guelta/internal/metrics"
	"guelta/internal/spool"
)

const good = `{"v":1,"key":"pk","uid":"9b2e6c0f7a1d4e53b8c6a0f1d2e3b4c5","sid":"1c7d5a90e2f34b68a9d0c1b2e3f4a5b6","t0":1,"sent":1,"av":"1","sv":"1","ev":[{"q":1,"n":"x","t":1,"a":0}]}`

func setup(t *testing.T, maxBytes int64, lim Limits) *Server {
	t.Helper()
	sp, err := spool.Open(spool.Options{Dir: t.TempDir(), MaxBytes: maxBytes})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sp.Close)
	return New(Config{Prefix: "/g", Apps: map[string]string{"pk": "demo"}, Limits: lim}, sp, &metrics.Registry{}, slog.New(slog.DiscardHandler))
}

func post(s *Server, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	s.Public().ServeHTTP(w, httptest.NewRequest("POST", "/g/v1/b", strings.NewReader(body)))
	return w
}

func TestStatusCodes(t *testing.T) {
	s := setup(t, 1<<20, Limits{1000, 1000, 1000, 1000})
	for name, c := range map[string]struct {
		body string
		want int
	}{
		"ok":          {good, 204},
		"malformed":   {"{", 400},
		"unknown key": {strings.Replace(good, `"pk"`, `"no"`, 1), 403},
		"at limit":    {good + strings.Repeat(" ", 64<<10-len(good)), 204},
		"over limit":  {good + strings.Repeat(" ", 64<<10-len(good)+1), 413},
	} {
		w := post(s, c.body)
		if w.Code != c.want || w.Body.Len() != 0 || w.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Errorf("%s: %d %q %v, want %d", name, w.Code, w.Body, w.Header(), c.want)
		}
	}
}

func TestIssuedKeyNeedsNoConfiguration(t *testing.T) {
	s := setup(t, 1<<20, Limits{1000, 1000, 1000, 1000})
	secret := strings.Repeat("s", appkey.MinSecret)
	key, err := appkey.Issue(secret, "new-game")
	if err != nil {
		t.Fatal(err)
	}
	issued := strings.Replace(good, `"pk"`, `"`+key+`"`, 1)
	if c := post(s, issued).Code; c != 503 { // a 403 would make players delete their events
		t.Error("without a secret:", c)
	}
	s.cfg.KeySecret = secret
	for body, want := range map[string]int{issued: 204, good: 204, strings.Replace(issued, "new-game", "other", 1): 403} {
		if c := post(s, body).Code; c != want {
			t.Errorf("%d, want %d: %s", c, want, body)
		}
	}
	w := httptest.NewRecorder()
	s.Private().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if !strings.Contains(w.Body.String(), `guelta_events_total{app="new-game"} 1`) {
		t.Error(w.Body)
	}
}

func TestRefusedIssuedKeyIsLogged(t *testing.T) {
	s := setup(t, 1<<20, Limits{1000, 1000, 1000, 1000})
	var out bytes.Buffer
	s.log = slog.New(slog.NewTextHandler(&out, nil))
	s.cfg.KeySecret = strings.Repeat("s", appkey.MinSecret)
	key, _ := appkey.Issue(strings.Repeat("x", appkey.MinSecret), "my-game")

	post(s, strings.Replace(good, `"pk"`, `"nonsense"`, 1))
	if out.Len() != 0 {
		t.Error("logged a key that was never issued:", out.String())
	}
	for range 3 {
		if c := post(s, strings.Replace(good, `"pk"`, `"`+key+`"`, 1)).Code; c != 403 {
			t.Error(c)
		}
	}
	if got := out.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "claimed_app=my-game") || strings.Contains(got, key) {
		t.Errorf("want one line without the key: %q", got)
	}
}

func TestFullSpoolIs503(t *testing.T) {
	s := setup(t, 1, Limits{1000, 1000, 1000, 1000})
	if c := post(s, good).Code; c != 204 {
		t.Fatal(c)
	}
	if c := post(s, good).Code; c != 503 {
		t.Error(c)
	}
	w := httptest.NewRecorder()
	s.Private().ServeHTTP(w, httptest.NewRequest("GET", "/healthz", nil))
	if w.Code != 503 {
		t.Error("healthz", w.Code)
	}
	w = httptest.NewRecorder()
	s.Private().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	for _, want := range []string{`guelta_requests_total{status="503"} 1`, `guelta_events_total{app="demo"} 1`, "guelta_spool_bytes "} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("metrics lack %s:\n%s", want, w.Body)
		}
	}
}

func TestRateLimits(t *testing.T) {
	for name, lim := range map[string]Limits{"ip": {1, 2, 1000, 1000}, "app": {1000, 1000, 1, 2}} {
		s := setup(t, 1<<20, lim)
		var got []int
		for range 3 {
			got = append(got, post(s, good).Code)
		}
		if fmt.Sprint(got) != "[204 204 429]" {
			t.Errorf("%s: %v", name, got)
		}
	}
	l, now := newLimiter[int](1, 1), time.Now()
	l.now = func() time.Time { return now }
	if !l.allow(1) || l.allow(1) || !l.allow(2) {
		t.Error("buckets are not independent")
	}
	now = now.Add(2 * time.Minute)
	if !l.allow(1) || len(l.buckets) != 1 {
		t.Error("bucket did not refill, or stale buckets were kept:", len(l.buckets))
	}
}

func TestClientIP(t *testing.T) {
	trusted := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	for _, c := range []struct {
		remote, xff, want string
		via               bool
	}{
		{"1.2.3.4:5", "9.9.9.9", "1.2.3.4", false}, // spoofed header from outside
		{"10.0.0.1:5", "9.9.9.9, 1.2.3.4", "1.2.3.4", true},
		{"10.0.0.1:5", "1.2.3.4, 10.0.0.2", "1.2.3.4", true},
		{"10.0.0.1:5", "", "10.0.0.1", true},
		{"[::ffff:1.2.3.4]:5", "", "1.2.3.4", false},
	} {
		r := httptest.NewRequest("POST", "/", nil)
		r.RemoteAddr = c.remote
		r.Header.Set("X-Forwarded-For", c.xff)
		if ip, via := clientIP(r, trusted); ip.String() != c.want || via != c.via {
			t.Errorf("%+v: got %v %v", c, ip, via)
		}
	}
	if limitKey(netip.MustParseAddr("2001:db8::1")) != limitKey(netip.MustParseAddr("2001:db8::ffff")) {
		t.Error("one IPv6 /64 has several buckets")
	}
}

func TestHealthRecoversWithoutTraffic(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := t.TempDir()
	sp, err := spool.Open(spool.Options{Dir: dir, MaxBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sp.Close)
	s := New(Config{Prefix: "/g", Apps: map[string]string{"pk": "demo"}, Limits: Limits{1000, 1000, 1000, 1000}}, sp, &metrics.Registry{}, slog.New(slog.DiscardHandler))
	health := func() int {
		w := httptest.NewRecorder()
		s.Private().ServeHTTP(w, httptest.NewRequest("GET", "/healthz", nil))
		return w.Code
	}
	if err := os.Chmod(dir, 0o550); err != nil {
		t.Fatal(err)
	}
	if c := post(s, good).Code; c != 503 || health() != 503 {
		t.Errorf("post %d, health %d on a broken disk", c, health())
	}
	if err := os.Chmod(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	if c := health(); c != 200 {
		t.Errorf("health %d after the disk recovered", c)
	}
	if left, _ := os.ReadDir(dir); len(left) != 2 { // lock and failed/
		t.Errorf("health check left files behind: %v", left)
	}
}
