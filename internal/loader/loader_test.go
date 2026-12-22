package loader

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"guelta/internal/metrics"
	"guelta/internal/spool"
)

// setup spools one segment per payload and serves ClickHouse with reply, which
// returns an exception code for a request body (0 means success).
func setup(t *testing.T, reply func(body string) int, payloads ...string) (*Loader, *spool.Spool, *[]string) {
	t.Helper()
	sp, err := spool.Open(spool.Options{Dir: t.TempDir(), MaxBytes: 1 << 20, SegmentBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sp.Close)
	for _, p := range payloads {
		if err := sp.Append([]byte(p), nil); err != nil {
			t.Fatal(err)
		}
	}
	for len(sp.Sealed()) < len(payloads) {
		time.Sleep(time.Millisecond)
	}
	var tokens []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokens = append(tokens, r.URL.Query().Get("insert_deduplication_token"))
		body, _ := io.ReadAll(r.Body)
		if code := reply(string(body)); code != 0 {
			w.Header().Set("X-ClickHouse-Exception-Code", strconv.Itoa(code))
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(ts.Close)
	return New(Config{URL: ts.URL}, sp, &metrics.Registry{}, slog.New(slog.DiscardHandler)), sp, &tokens
}

func TestBadRowsAreIsolated(t *testing.T) {
	var events, rejects []string
	reply := func(b string) int {
		if strings.Contains(b, "refused_by_clickhouse") {
			rejects = append(rejects, strings.Split(strings.TrimSpace(b), "\n")...)
			return 0
		}
		if strings.Contains(b, "bad") {
			return 117
		}
		events = append(events, strings.Fields(b)...)
		return 0
	}
	many := strings.Repeat("bad\n", 200)
	l, sp, tokens := setup(t, reply, "a\nb\nbad1\nc\nd\ne\nbad2\n", many, "f\n")
	if !l.pass(context.Background()) {
		t.Error("pass left work behind")
	}
	if got := strings.Join(events, " "); got != "a b c d e f" {
		t.Errorf("loaded %q", got)
	}
	if len(rejects) != 2 || !strings.Contains(rejects[0], "bad1") || !strings.Contains(rejects[1], "bad2") {
		t.Errorf("rejects %q", rejects)
	}
	// A segment that is bad throughout is set aside instead of being picked apart.
	if st := sp.Stats(); st.Sealed != 0 || st.Failed != 1 || len(*tokens) > 200 {
		t.Errorf("%+v after %d inserts", st, len(*tokens))
	}
	seen := map[string]bool{}
	for _, tok := range *tokens {
		if seen[tok] {
			t.Errorf("token %s used for two different blocks", tok)
		}
		seen[tok] = true
	}
}

func TestOutageKeepsEverythingAndReusesTokens(t *testing.T) {
	down := true
	l, sp, tokens := setup(t, func(string) int {
		if down {
			return 60 // UNKNOWN_TABLE: every segment fails, none is to blame
		}
		return 0
	}, "a", "b", "c", "d")
	for range 20 {
		if l.pass(context.Background()) {
			t.Fatal("pass reported success during an outage")
		}
	}
	if st := sp.Stats(); st.Sealed != 4 || st.Failed != 0 {
		t.Fatalf("%+v", st)
	}
	seen := map[string]bool{}
	for _, tok := range *tokens {
		seen[tok] = true
	}
	if len(seen) != 4 {
		t.Errorf("%d distinct tokens for 4 segments", len(seen))
	}
	down = false
	if !l.pass(context.Background()) || sp.Stats().Sealed != 0 {
		t.Error("backlog did not drain after recovery")
	}
}

func TestUnexplainedFailureNeverBlocksOthers(t *testing.T) {
	l, sp, _ := setup(t, func(b string) int {
		if strings.Contains(b, "odd") {
			return 9999
		}
		return 0
	}, "odd1", "odd2", "odd3", "odd4", "ok")
	for range 2 {
		l.pass(context.Background())
	}
	if n := len(sp.Sealed()); n != 4 {
		t.Fatalf("%d segments left, want the 4 odd ones", n)
	}
	// They are quarantined only while other segments prove that ClickHouse works.
	for range 20 {
		if err := sp.Append([]byte("ok"), nil); err != nil {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
		l.pass(context.Background())
	}
	if st := sp.Stats(); st.Sealed != 0 || st.Failed != 4 {
		t.Errorf("%+v", st)
	}
}

func TestUnreadableSegmentNeverBlocksOthers(t *testing.T) {
	dir := t.TempDir()
	sp, err := spool.Open(spool.Options{Dir: dir, MaxBytes: 1 << 20, SegmentBytes: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sp.Close)
	ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(ts.Close)
	l := New(Config{URL: ts.URL}, sp, &metrics.Registry{}, slog.New(slog.DiscardHandler))
	add := func(n int) {
		t.Helper()
		if err := sp.Append([]byte("x\n"), nil); err != nil {
			t.Fatal(err)
		}
		for len(sp.Sealed()) < n {
			time.Sleep(time.Millisecond)
		}
	}
	add(1)
	add(2)
	// Reading a directory fails for every user, root included.
	path := filepath.Join(dir, sp.Sealed()[0].ID+".seg")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o750); err != nil {
		t.Fatal(err)
	}
	if l.pass(context.Background()); len(sp.Sealed()) != 1 {
		t.Fatalf("%d segments left, want only the unreadable one", len(sp.Sealed()))
	}
	for range 10 {
		l.pass(context.Background())
	}
	if st := sp.Stats(); st.Failed != 0 {
		t.Error("quarantined without proof that other segments load")
	}
	add(2)
	l.pass(context.Background())
	if st := sp.Stats(); st.Sealed != 0 || st.Failed != 1 {
		t.Errorf("%+v", st)
	}
}
