// Package protocol validates wire protocol v1 batches and turns them into
// strictly typed ClickHouse rows. See docs/protocol.md.
package protocol

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxBody   = 64 << 10
	MaxEvents = 500

	maxProps       = 32
	maxValueChars  = 256
	maxVersionLen  = 64
	maxCtxEntries  = 16
	maxCtxBytes    = 1024 // ctx is repeated on every row, so it must stay small
	maxRejectBytes = 4096
	skewTolerance  = 60_000

	// Latest instant that both Date32 and DateTime64(3) can hold.
	maxMillis = 10_413_791_999_999 // 2299-12-31 23:59:59.999
)

var (
	ErrMalformed  = errors.New("malformed envelope")
	ErrUnknownKey = errors.New("unknown key")
	ErrTooMany    = errors.New("too many events")
)

// Batch is a validated batch. Events and Rejects are JSONEachRow bodies.
type Batch struct {
	App      string
	Events   []byte
	Rejects  []byte
	Accepted int
	Rejected map[string]int // count by reason
	Dropped  int            // reported by the client
}

type envelope struct {
	V       *float64          `json:"v"`
	Key     *string           `json:"key"`
	UID     *string           `json:"uid"`
	SID     *string           `json:"sid"`
	T0      *float64          `json:"t0"`
	Sent    *float64          `json:"sent"`
	AV      *string           `json:"av"`
	SV      *string           `json:"sv"`
	Eph     json.RawMessage   `json:"eph"`
	Dropped json.RawMessage   `json:"dropped"`
	Ctx     json.RawMessage   `json:"ctx"`
	Ev      []json.RawMessage `json:"ev"`
}

type event struct {
	Q *float64       `json:"q"`
	N *string        `json:"n"`
	T *float64       `json:"t"`
	A *float64       `json:"a"`
	P map[string]any `json:"p"`
}

type row struct {
	App        string          `json:"app"`
	Name       string          `json:"name"`
	UID        string          `json:"uid"`
	SID        string          `json:"sid"`
	Seq        uint32          `json:"seq"`
	SessionDay string          `json:"session_day"`
	EventTime  string          `json:"event_time"`
	ClientTime string          `json:"client_time"`
	ReceivedAt string          `json:"received_at"`
	ActiveMS   uint32          `json:"active_ms"`
	AppVersion string          `json:"app_version"`
	SDKVersion string          `json:"sdk_version"`
	Country    string          `json:"country"`
	Ephemeral  bool            `json:"ephemeral"`
	Dropped    uint32          `json:"dropped"`
	Ctx        json.RawMessage `json:"ctx"`
	Props      map[string]any  `json:"props"`
}

type reject struct {
	ReceivedAt string `json:"received_at"`
	App        string `json:"app"`
	Reason     string `json:"reason"`
	Raw        string `json:"raw"`
}

// Parse validates body. lookup maps a write key to an app ID.
func Parse(body []byte, received time.Time, country string, lookup func(key string) (string, bool)) (*Batch, error) {
	var e envelope
	if json.Unmarshal(body, &e) != nil || e.V == nil || *e.V != 1 || e.Key == nil {
		return nil, ErrMalformed
	}
	app, ok := lookup(*e.Key)
	if !ok {
		return nil, ErrUnknownKey
	}
	if e.UID == nil || e.SID == nil || e.T0 == nil || e.Sent == nil || e.AV == nil || e.SV == nil || e.Ev == nil {
		return nil, ErrMalformed
	}
	uid, sid := strings.ToLower(*e.UID), strings.ToLower(*e.SID)
	if !isID(uid) || !isID(sid) {
		return nil, ErrMalformed
	}
	if len(e.Ev) > MaxEvents {
		return nil, ErrTooMany
	}

	recv := float64(received.UnixMilli())
	skew := recv - *e.Sent
	if math.Abs(skew) <= skewTolerance {
		skew = 0
	}
	// Optional fields never invalidate a batch: a 400 makes the client delete it.
	var eph bool
	_ = json.Unmarshal(e.Eph, &eph)
	var dropped float64
	_ = json.Unmarshal(e.Dropped, &dropped)

	b := &Batch{App: app, Rejected: map[string]int{}, Dropped: int(clampU32(dropped))}
	r := row{
		App: app, UID: uid, SID: sid,
		SessionDay: toTime(*e.T0).Format(time.DateOnly),
		ReceivedAt: stamp(recv),
		AppVersion: truncate(*e.AV, maxVersionLen),
		SDKVersion: truncate(*e.SV, maxVersionLen),
		Country:    country,
		Ephemeral:  eph,
		Dropped:    clampU32(dropped),
		Ctx:        cleanCtx(e.Ctx),
	}

	var events, rejects bytes.Buffer
	eventEnc, rejectEnc := json.NewEncoder(&events), json.NewEncoder(&rejects)
	eventEnc.SetEscapeHTML(false)
	rejectEnc.SetEscapeHTML(false)
	for _, raw := range e.Ev {
		ev, reason := parseEvent(raw)
		if reason != "" {
			b.Rejected[reason]++
			rec := reject{r.ReceivedAt, app, reason, strings.ToValidUTF8(string(raw[:min(len(raw), maxRejectBytes)]), "\uFFFD")}
			if err := rejectEnc.Encode(rec); err != nil {
				return nil, err
			}
			continue
		}
		r.Name, r.Seq, r.ActiveMS, r.Props = *ev.N, uint32(*ev.Q), clampU32(*ev.A), ev.P
		r.ClientTime = stamp(*ev.T)
		r.EventTime = stamp(min(*ev.T+skew, recv))
		if err := eventEnc.Encode(r); err != nil {
			return nil, err
		}
		b.Accepted++
		r.Dropped = 0 // only on the first row of a batch, so sum(dropped) is meaningful
	}
	b.Events, b.Rejects = events.Bytes(), rejects.Bytes()
	return b, nil
}

func parseEvent(raw []byte) (ev event, reason string) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&ev) != nil {
		return ev, "bad_type"
	}
	switch {
	case ev.Q == nil || ev.N == nil || ev.T == nil || ev.A == nil:
		return ev, "missing_field"
	case *ev.Q < 1 || *ev.Q > math.MaxUint32 || *ev.Q != math.Trunc(*ev.Q):
		return ev, "bad_seq"
	case !isName(*ev.N, 64):
		return ev, "bad_name"
	case *ev.A < 0:
		return ev, "bad_active"
	case len(ev.P) > maxProps:
		return ev, "too_many_props"
	}
	if ev.P == nil {
		ev.P = map[string]any{}
	}
	for k, v := range ev.P {
		if !isName(k, 40) {
			return ev, "bad_prop_name"
		}
		clean, ok := scalar(v)
		if !ok {
			return ev, "bad_prop_value"
		}
		ev.P[k] = clean
	}
	return ev, ""
}

// scalar returns a value ClickHouse's JSON type always accepts.
func scalar(v any) (any, bool) {
	switch v := v.(type) {
	case bool:
		return v, true
	case string:
		return v, utf8.RuneCountInString(v) <= maxValueChars
	case json.Number:
		if i, err := strconv.ParseInt(string(v), 10, 64); err == nil {
			return i, true
		}
		f, err := strconv.ParseFloat(string(v), 64)
		if err != nil {
			return nil, false
		}
		if math.Abs(f) >= 1<<63 {
			// ClickHouse rejects integer literals beyond 64 bits; an exponent makes it a float.
			return json.RawMessage(strconv.FormatFloat(f, 'e', -1, 64)), true
		}
		return f, true
	}
	return nil, false
}

// cleanCtx keeps the valid entries of ctx and ignores the rest.
func cleanCtx(raw []byte) json.RawMessage {
	in, out := map[string]any{}, map[string]any{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&in) == nil && len(in) <= maxCtxEntries {
		for k, v := range in {
			if clean, ok := scalar(v); ok && isName(k, 40) {
				out[k] = clean
			}
		}
	}
	enc, err := json.Marshal(out)
	if err != nil || len(enc) > maxCtxBytes {
		return json.RawMessage("{}")
	}
	return enc
}

func isID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for i := range len(s) {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// isName reports whether s matches ^[a-z][a-z0-9_]*$ within maxLen bytes.
func isName(s string, maxLen int) bool {
	if s == "" || len(s) > maxLen || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := range len(s) {
		if c := s[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

func clampU32(f float64) uint32 { return uint32(min(max(f, 0), math.MaxUint32)) }

func toTime(ms float64) time.Time {
	return time.UnixMilli(int64(min(max(ms, 0), maxMillis))).UTC()
}

func stamp(ms float64) string { return toTime(ms).Format("2006-01-02 15:04:05.000") }

func truncate(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
