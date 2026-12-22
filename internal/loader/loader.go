// Package loader moves sealed spool segments into ClickHouse.
package loader

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"guelta/internal/metrics"
	"guelta/internal/spool"
)

const (
	maxBackoff = 15 * time.Second
	// A segment that keeps failing for an unrecognised reason is quarantined only once
	// this many attempts have failed and other segments are loading normally.
	suspectAttempts = 5
	// Stop a pass after this many unexplained failures in a row: ClickHouse itself is
	// probably at fault (missing table, wrong password, read-only).
	maxConsecutive = 3
	// Beyond this many bad rows a segment is quarantined whole rather than taken apart.
	maxBadRows = 50
)

// dataErrors are ClickHouse error codes that blame the rows, so retrying cannot help.
var dataErrors = map[int]bool{
	6:   true, // CANNOT_PARSE_TEXT
	26:  true, // CANNOT_PARSE_QUOTED_STRING
	27:  true, // CANNOT_PARSE_INPUT_ASSERTION_FAILED
	38:  true, // CANNOT_PARSE_DATE
	41:  true, // CANNOT_PARSE_DATETIME
	53:  true, // TYPE_MISMATCH
	69:  true, // ARGUMENT_OUT_OF_BOUND
	72:  true, // CANNOT_PARSE_NUMBER
	117: true, // INCORRECT_DATA
}

// errUnreachable marks failures to talk to ClickHouse, as opposed to its refusals and
// to local errors, which concern one segment.
var errUnreachable = errors.New("clickhouse is unreachable")

type Config struct {
	URL      string
	User     string
	Password string
}

type Loader struct {
	cfg      Config
	spool    *spool.Spool
	client   *http.Client
	log      *slog.Logger
	attempts map[string]int

	inserts, errors, badRows *metrics.Counter
}

func New(cfg Config, sp *spool.Spool, reg *metrics.Registry, log *slog.Logger) *Loader {
	return &Loader{
		cfg: cfg, spool: sp, log: log,
		client:   &http.Client{Timeout: 60 * time.Second},
		attempts: map[string]int{},
		inserts:  reg.Counter("guelta_segments_loaded_total"),
		errors:   reg.Counter("guelta_load_errors_total"),
		badRows:  reg.Counter("guelta_rows_refused_total"),
	}
}

// Run loads segments until ctx ends. Interrupting an insert is safe: the segment
// stays in the spool and is replayed under the same deduplication token.
func (l *Loader) Run(ctx context.Context) {
	backoff := time.Duration(0)
	for {
		if l.pass(ctx) {
			backoff = 0
			select {
			case <-ctx.Done():
				return
			case <-l.spool.Notify():
			}
			continue
		}
		backoff = min(max(2*backoff, 500*time.Millisecond), maxBackoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
	}
}

// pass tries every sealed segment once and reports whether none is left to retry.
func (l *Loader) pass(ctx context.Context) bool {
	segs := l.spool.Sealed()
	// Untried segments go first, so a stuck one never blocks the rest.
	slices.SortStableFunc(segs, func(a, b spool.Segment) int {
		return cmp.Compare(l.attempts[a.ID], l.attempts[b.ID])
	})
	clean, healthy, consecutive := true, false, 0
	for _, seg := range segs {
		err := l.load(ctx, seg)
		if ctx.Err() != nil {
			return false
		}
		if err == nil {
			delete(l.attempts, seg.ID)
			l.inserts.Add("", 1)
			healthy, consecutive = true, 0
			continue
		}
		ce, _ := err.(*chError)
		l.errors.Add(fmt.Sprintf(`code="%d"`, codeOf(ce)), 1)
		l.log.Warn("segment not loaded", "segment", seg.ID, "attempt", l.attempts[seg.ID]+1, "error", err)
		if errors.Is(err, errUnreachable) {
			return false // the other segments would fail too
		}
		if dataErrors[codeOf(ce)] || (healthy && l.attempts[seg.ID] >= suspectAttempts) {
			if err := l.spool.Quarantine(seg); err != nil {
				l.log.Error("cannot quarantine segment", "segment", seg.ID, "error", err)
				clean = false
				continue
			}
			delete(l.attempts, seg.ID)
			l.log.Error("segment moved to failed/", "segment", seg.ID)
			continue
		}
		l.attempts[seg.ID]++
		clean = false
		if consecutive++; consecutive >= maxConsecutive {
			return false
		}
	}
	return clean
}

func (l *Loader) load(ctx context.Context, seg spool.Segment) error {
	c, err := l.spool.Read(seg)
	if err != nil {
		return err
	}
	if c.Unread > 0 && !c.Damaged {
		l.log.Warn("ignored the unreadable end of a segment, normally a write cut off by a crash", "segment", seg.ID, "bytes", c.Unread)
	}
	rows := bytes.SplitAfter(bytes.TrimSuffix(c.Events, []byte("\n")), []byte("\n"))
	bad, err := l.insertRows(ctx, seg.ID+"-e", rows, maxBadRows)
	if err != nil {
		return err
	}
	if len(bad) > 0 {
		l.log.Error("rows refused by ClickHouse moved to guelta.rejects", "segment", seg.ID, "rows", len(bad))
		l.badRows.Add("", len(bad))
		if err := l.insert(ctx, "guelta.rejects", seg.ID+"-b", refused(bad)); err != nil {
			return err
		}
	}
	if err := l.insert(ctx, "guelta.rejects", seg.ID+"-r", c.Rejects); err != nil {
		return err
	}
	if c.Damaged {
		l.log.Error("segment is damaged; its readable part was loaded", "segment", seg.ID)
		return l.spool.Quarantine(seg)
	}
	return l.spool.Remove(seg)
}

// insertRows inserts rows as one block. If ClickHouse blames the data, it halves the
// block until the bad rows are isolated, and returns them. The split depends only on
// the rows, so a replay repeats the same blocks and tokens.
func (l *Loader) insertRows(ctx context.Context, token string, rows [][]byte, budget int) (bad [][]byte, err error) {
	err = l.insert(ctx, "guelta.events_raw", token, bytes.Join(rows, nil))
	if ce, ok := err.(*chError); !ok || !dataErrors[ce.code] {
		return nil, err
	}
	if budget == 0 {
		return nil, err
	}
	if len(rows) == 1 {
		return rows, nil
	}
	half := len(rows) / 2
	for i, part := range [][][]byte{rows[:half], rows[half:]} {
		b, err := l.insertRows(ctx, fmt.Sprintf("%s%d", token, i), part, budget-len(bad))
		if err != nil {
			return nil, err
		}
		bad = append(bad, b...)
	}
	return bad, nil
}

// refused turns event rows into rows for guelta.rejects, where any text is valid.
func refused(rows [][]byte) []byte {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	for _, raw := range rows {
		var r struct {
			App        string `json:"app"`
			ReceivedAt string `json:"received_at"`
		}
		_ = json.Unmarshal(raw, &r)
		_ = enc.Encode(map[string]string{ // strings always encode
			"app": r.App, "received_at": r.ReceivedAt, "reason": "refused_by_clickhouse", "raw": string(raw),
		})
	}
	return out.Bytes()
}

type chError struct {
	code int // 0 when the server gave none
	msg  string
}

func (e *chError) Error() string { return e.msg }

func codeOf(e *chError) int {
	if e == nil {
		return -1 // network or local error
	}
	return e.code
}

func (l *Loader) insert(ctx context.Context, table, token string, rows []byte) error {
	if len(rows) == 0 {
		return nil
	}
	q := url.Values{
		"query":                      {"INSERT INTO " + table + " FORMAT JSONEachRow"},
		"insert_deduplicate":         {"1"},
		"insert_deduplication_token": {token},
		"async_insert":               {"0"},
		"wait_end_of_query":          {"1"}, // report late errors in the status code
		// One block per segment, so that a replay always produces the same blocks.
		"input_format_parallel_parsing": {"0"},
		// Keep text properties as text, even when they look like dates.
		"input_format_try_infer_dates":     {"0"},
		"input_format_try_infer_datetimes": {"0"},
	}
	sep := "?"
	if strings.Contains(l.cfg.URL, "?") {
		sep = "&"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, l.cfg.URL+sep+q.Encode(), bytes.NewReader(rows))
	if err != nil {
		return err
	}
	if l.cfg.User != "" {
		req.Header.Set("X-ClickHouse-User", l.cfg.User)
		req.Header.Set("X-ClickHouse-Key", l.cfg.Password)
	}
	res, err := l.client.Do(req)
	if err != nil {
		return fmt.Errorf("%w: %w", errUnreachable, err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	header := res.Header.Get("X-ClickHouse-Exception-Code")
	if res.StatusCode == http.StatusOK && header == "" {
		if err != nil {
			return fmt.Errorf("%w: %w", errUnreachable, err)
		}
		return nil
	}
	code, _ := strconv.Atoi(header)
	msg := strings.TrimSpace(string(body))
	return &chError{code, fmt.Sprintf("clickhouse: HTTP %d: %s", res.StatusCode, msg[:min(len(msg), 300)])}
}
