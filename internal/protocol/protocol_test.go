package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

const (
	uid = "9b2e6c0f7a1d4e53b8c6a0f1d2e3b4c5"
	sid = "1c7d5a90e2f34b68a9d0c1b2e3f4a5b6"
)

var now = time.UnixMilli(1798020065000)

func lookup(k string) (string, bool) { return "demo", k == "pk" }

func body(over map[string]any, events ...string) []byte {
	m := map[string]any{"v": 1, "key": "pk", "uid": uid, "sid": sid, "t0": 1798020000000, "sent": now.UnixMilli(), "av": "1", "sv": "1"}
	m["ev"] = json.RawMessage("[" + strings.Join(events, ",") + "]")
	for k, v := range over {
		if v == nil {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return b
}

func ev(q int, t int64, p string) string {
	return fmt.Sprintf(`{"q":%d,"n":"level_start","t":%d,"a":5,"p":%s}`, q, t, p)
}

func rows(t *testing.T, b []byte) (out []map[string]any) {
	t.Helper()
	for line := range strings.Lines(string(b)) {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func parse(t *testing.T, b []byte) *Batch {
	t.Helper()
	got, err := Parse(b, now, "NG", lookup)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestEnvelope(t *testing.T) {
	many := make([]string, 501)
	for i := range many {
		many[i] = "1"
	}
	for name, c := range map[string]struct {
		body []byte
		want error
	}{
		"valid":          {body(nil), nil},
		"unknown field":  {body(map[string]any{"future": []int{1}}), nil},
		"bad optionals":  {body(map[string]any{"eph": "x", "dropped": "x", "ctx": []int{1}}), nil},
		"not json":       {[]byte("{"), ErrMalformed},
		"empty":          {nil, ErrMalformed},
		"version 2":      {body(map[string]any{"v": 2}), ErrMalformed},
		"no sent":        {body(map[string]any{"sent": nil}), ErrMalformed},
		"no events key":  {body(map[string]any{"ev": nil}), ErrMalformed},
		"short uid":      {body(map[string]any{"uid": "abc"}), ErrMalformed},
		"unknown key":    {body(map[string]any{"key": "nope"}), ErrUnknownKey},
		"500 events":     {body(nil, many[:500]...), nil},
		"501 events":     {body(nil, many...), ErrTooMany},
		"numeric string": {body(map[string]any{"t0": "1"}), ErrMalformed},
	} {
		if _, err := Parse(c.body, now, "", lookup); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", name, err, c.want)
		}
	}
}

func TestEventValidation(t *testing.T) {
	props := func(n int) string {
		var kv []string
		for i := range n {
			kv = append(kv, fmt.Sprintf(`"p%d":1`, i))
		}
		return "{" + strings.Join(kv, ",") + "}"
	}
	for _, c := range []struct{ event, reason string }{
		{ev(1, 1, `{}`), ""},
		{`{"q":1,"n":"x","t":1,"a":0}`, ""},
		{ev(1, 1, props(32)), ""},
		{ev(1, 1, `{"s":"`+strings.Repeat("é", 256)+`"}`), ""},
		{ev(1, 1, `{"a":1,"a":2}`), ""}, // duplicate keys would break ClickHouse
		{`7`, "bad_type"},
		{`{"q":"1","n":"x","t":1,"a":0}`, "bad_type"},
		{`{"q":1,"n":"x","t":1e999,"a":0}`, "bad_type"},
		{`{"q":1,"n":"x","a":0}`, "missing_field"},
		{`null`, "missing_field"},
		{ev(0, 1, `{}`), "bad_seq"},
		{`{"q":1.5,"n":"x","t":1,"a":0}`, "bad_seq"},
		{`{"q":4294967296,"n":"x","t":1,"a":0}`, "bad_seq"},
		{`{"q":1,"n":"Level","t":1,"a":0}`, "bad_name"},
		{`{"q":1,"n":"x","t":1,"a":-1}`, "bad_active"},
		{ev(1, 1, props(33)), "too_many_props"},
		{ev(1, 1, `{"a.b":1}`), "bad_prop_name"},
		{ev(1, 1, `{"a":null}`), "bad_prop_value"},
		{ev(1, 1, `{"a":{}}`), "bad_prop_value"},
		{ev(1, 1, `{"a":1e999}`), "bad_prop_value"},
		{ev(1, 1, `{"s":"`+strings.Repeat("é", 257)+`"}`), "bad_prop_value"},
	} {
		b := parse(t, body(nil, c.event, ev(2, 1, `{}`)))
		if c.reason == "" {
			if b.Accepted != 2 {
				t.Errorf("%.60s: rejected %v", c.event, b.Rejected)
			}
			continue
		}
		if b.Accepted != 1 || b.Rejected[c.reason] != 1 {
			t.Errorf("%.60s: accepted %d, rejected %v, want %s", c.event, b.Accepted, b.Rejected, c.reason)
		}
		if r := rows(t, b.Rejects); len(r) != 1 || r[0]["reason"] != c.reason {
			t.Errorf("%.60s: reject row %v", c.event, r)
		}
	}
}

func TestTimeCorrection(t *testing.T) {
	const min = 60_000
	recv := now.UnixMilli()
	for _, c := range []struct {
		name          string
		sent, t, want int64
	}{
		{"small skew ignored", recv - min, recv - 2*min, recv - 2*min},
		{"slow clock", recv - 60*min, recv - 62*min, recv - 2*min},
		{"fast clock", recv + 60*min, recv + 58*min, recv - 2*min},
		{"never in the future", recv, recv + 30_000, recv},
		{"clock at 1970", 5000, 1000, recv - 4000},
	} {
		b := parse(t, body(map[string]any{"sent": c.sent}, ev(1, c.t, `{}`)))
		r := rows(t, b.Events)[0]
		if want := stamp(float64(c.want)); r["event_time"] != want {
			t.Errorf("%s: got %v, want %v", c.name, r["event_time"], want)
		}
		if want := stamp(float64(c.t)); r["client_time"] != want {
			t.Errorf("%s: client_time %v, want %v", c.name, r["client_time"], want)
		}
	}
	// Absurd clocks are clamped, not refused: a 400 would delete the player's data.
	b := parse(t, body(map[string]any{"t0": 1e300, "sent": -1e300}, ev(1, 1, `{}`)))
	if r := rows(t, b.Events)[0]; r["session_day"] != "2299-12-31" {
		t.Errorf("session_day %v", r["session_day"])
	}
}

func TestDroppedIsCountedOnce(t *testing.T) {
	b := parse(t, body(map[string]any{"dropped": 7}, `null`, ev(2, 1, `{}`), ev(3, 1, `{}`)))
	r := rows(t, b.Events)
	if r[0]["dropped"] != 7.0 || r[1]["dropped"] != 0.0 {
		t.Errorf("dropped: %v, %v", r[0]["dropped"], r[1]["dropped"])
	}
}

func TestCtxIsBounded(t *testing.T) {
	if got := string(cleanCtx([]byte(`{"lang":"en","Bad":1,"n":{"a":1},"mem":0.5}`))); got != `{"lang":"en","mem":0.5}` {
		t.Error(got)
	}
	big := map[string]string{}
	for i := range 16 {
		big[fmt.Sprintf("k%d", i)] = strings.Repeat("x", 200)
	}
	raw, _ := json.Marshal(big)
	if got := string(cleanCtx(raw)); got != `{}` {
		t.Errorf("%d bytes kept", len(got))
	}
}

func TestHugeIntegersBecomeFloats(t *testing.T) {
	b := parse(t, body(nil, ev(1, 1, `{"a":9223372036854775807,"b":18446744073709551616,"c":2.5}`)))
	if want := `"props":{"a":9223372036854775807,"b":1.8446744073709552e+19,"c":2.5}`; !strings.Contains(string(b.Events), want) {
		t.Errorf("%s lacks %s", b.Events, want)
	}
}

func FuzzParse(f *testing.F) {
	f.Add(body(map[string]any{"ctx": map[string]any{"lang": "en"}}, ev(1, 1, `{"a":1.5,"b":"x"}`), `{"q":`+"1}"))
	f.Fuzz(func(t *testing.T, in []byte) {
		b, err := Parse(in, now, "", lookup)
		if err != nil {
			return
		}
		if n := len(rows(t, b.Events)); n != b.Accepted {
			t.Fatalf("%d rows for %d events", n, b.Accepted)
		}
		rows(t, b.Rejects)
	})
}
