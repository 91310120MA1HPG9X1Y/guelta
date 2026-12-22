//go:build e2e

// End-to-end tests against the real binary and a real ClickHouse in Docker.
//
//	go test -tags e2e ./test -run 'Crash|Outage|Replay|Refused' -v
//	go test -tags e2e ./test -run Load -v
package test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"guelta/internal/protocol"
	"guelta/internal/spool"
)

const image = "clickhouse/clickhouse-server:25.8"

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "guelta")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "gueltad")
	if out, err := exec.Command("go", "build", "-o", binary, "../cmd/gueltad").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type env struct {
	t                 *testing.T
	container         string
	ch, public, admin int
	dir, spool        string
	proc              *exec.Cmd
	client            *http.Client
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func setup(t *testing.T) *env {
	e := &env{t: t, ch: freePort(t), public: freePort(t), admin: freePort(t), dir: t.TempDir()}
	e.spool = filepath.Join(e.dir, "spool")
	e.container = fmt.Sprintf("guelta-e2e-%d", e.ch)
	e.client = &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: 256}}
	t.Cleanup(func() {
		if e.proc != nil {
			e.kill()
		}
		exec.Command("docker", "rm", "-f", "-v", e.container).Run()
	})
	e.docker("run", "-d", "--name", e.container, "--memory", "2g", "-e", "CLICKHOUSE_PASSWORD=test",
		"-p", fmt.Sprintf("127.0.0.1:%d:8123", e.ch), image)
	e.waitCH()
	schema, err := os.ReadFile("../schema/001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("docker", "exec", "-i", e.container, "clickhouse-client", "--password", "test", "--multiquery")
	cmd.Stdin = bytes.NewReader(schema)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("schema: %s", out)
	}
	cfg, _ := json.Marshal(map[string]any{
		"listen": fmt.Sprintf("127.0.0.1:%d", e.public), "admin_listen": fmt.Sprintf("127.0.0.1:%d", e.admin), "prefix": "/g",
		"clickhouse": map[string]any{"url": fmt.Sprintf("http://127.0.0.1:%d/", e.ch), "user": "default", "password": "test"},
		"spool":      map[string]any{"dir": e.spool},
		"limits":     map[string]any{"ip_per_second": 1e6, "ip_burst": 1e6, "app_per_second": 1e6, "app_burst": 1e6},
		"apps":       []any{map[string]any{"id": "demo", "key": "pk"}},
	})
	if err := os.WriteFile(filepath.Join(e.dir, "c.json"), cfg, 0o600); err != nil {
		t.Fatal(err)
	}
	return e
}

func (e *env) docker(args ...string) {
	if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
		e.t.Fatalf("docker %v: %s", args, out)
	}
}

func (e *env) waitCH() {
	e.wait("ClickHouse", func() bool { s, err := e.query("SELECT 1"); return err == nil && s == "1" })
}

func (e *env) wait(what string, ok func() bool) {
	e.t.Helper()
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if ok() {
			return
		}
	}
	e.t.Fatalf("timed out waiting for %s", what)
}

func (e *env) query(q string) (string, error) {
	res, err := e.client.Post(fmt.Sprintf("http://127.0.0.1:%d/?user=default&password=test", e.ch), "", strings.NewReader(q))
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err == nil && res.StatusCode != 200 {
		err = fmt.Errorf("%s", b)
	}
	return strings.TrimSpace(string(b)), err
}

func (e *env) want(q, want string) {
	e.t.Helper()
	if got, err := e.query(q); err != nil || got != want {
		e.t.Errorf("%s\n got %q %v\nwant %q", q, got, err, want)
	}
}

func (e *env) start() {
	log, err := os.OpenFile(filepath.Join(e.dir, "log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		e.t.Fatal(err)
	}
	defer log.Close()
	e.proc = exec.Command(binary, "-config", filepath.Join(e.dir, "c.json"))
	e.proc.Stderr = log
	if err := e.proc.Start(); err != nil {
		e.t.Fatal(err)
	}
	e.wait("gueltad", func() bool {
		res, err := e.client.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", e.admin))
		if err == nil {
			res.Body.Close()
		}
		return err == nil
	})
}

func (e *env) kill() { e.proc.Process.Kill(); e.proc.Wait() }

func (e *env) segments(dir string) int {
	m, _ := filepath.Glob(filepath.Join(dir, "*.seg"))
	return len(m)
}

// drain waits for an empty spool and checks that nothing was quarantined.
func (e *env) drain() {
	e.t.Helper()
	e.wait("the spool to drain", func() bool { return e.segments(e.spool) == 0 })
	if n := e.segments(filepath.Join(e.spool, "failed")); n != 0 {
		log, _ := os.ReadFile(filepath.Join(e.dir, "log"))
		e.t.Errorf("%d segments quarantined\n%s", n, log)
	}
}

func (e *env) post(body []byte) (int, error) {
	res, err := e.client.Post(fmt.Sprintf("http://127.0.0.1:%d/g/v1/b", e.public), "text/plain", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	io.Copy(io.Discard, res.Body)
	res.Body.Close()
	return res.StatusCode, nil
}

func hexID() string { return fmt.Sprintf("%016x%016x", rand.Uint64(), rand.Uint64()) }

func batch(uid, sid string, t0 int64, firstSeq, n int) []byte {
	var ev []string
	for i := range n {
		q := firstSeq + i
		ev = append(ev, fmt.Sprintf(`{"q":%d,"n":"level_start","t":%d,"a":%d,"p":{"level":%d,"attempt":1,"placement":"continue"}}`, q, t0+int64(q), q, q*7))
	}
	return fmt.Appendf(nil, `{"v":1,"key":"pk","uid":%q,"sid":%q,"t0":%d,"sent":%d,"av":"1.4.0","sv":"0.1.0","ctx":{"lang":"en","tz":60,"sw":360,"sh":800,"dpr":2,"mem":2,"net":"3g"},"ev":[%s]}`,
		uid, sid, t0, time.Now().UnixMilli(), strings.Join(ev, ","))
}

const perBatch = 10

// traffic runs clients that retry every batch until it is acknowledged, and now and
// then resend one that already was. It returns the number of distinct events once
// stop is closed and every client has finished.
func (e *env) traffic(clients int, stop <-chan struct{}) int {
	var total, retries atomic.Int64
	var wg sync.WaitGroup
	for range clients {
		wg.Go(func() {
			uid := hexID()
			for {
				sid, t0 := hexID(), time.Now().UnixMilli()
				for b := range 5 {
					select {
					case <-stop:
						return
					default:
					}
					for {
						status, err := e.post(batch(uid, sid, t0, b*perBatch+1, perBatch))
						if err == nil && status == 204 {
							if rand.IntN(20) == 0 {
								continue // pretend the response was lost
							}
							break
						}
						if err == nil && status != 503 {
							e.t.Errorf("status %d", status)
							return
						}
						retries.Add(1)
						time.Sleep(50 * time.Millisecond)
					}
					total.Add(perBatch)
					time.Sleep(time.Duration(rand.IntN(20)) * time.Millisecond)
				}
			}
		})
	}
	wg.Wait()
	e.t.Logf("%d events acknowledged, %d failed attempts retried", total.Load(), retries.Load())
	return int(total.Load())
}

func (e *env) verify(events int) {
	e.t.Helper()
	e.drain()
	e.want("SELECT count(), uniqExact(sid, seq), countIf(props.level.:Int64 != seq * 7 OR active_ms != seq) FROM guelta.events",
		fmt.Sprintf("%d\t%d\t0", events, events))
	raw, _ := e.query("SELECT count() FROM guelta.events_raw")
	e.t.Logf("raw rows %s, view rows %d", raw, events)
}

func TestCrash(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.start()
	stop := make(chan struct{})
	go func() {
		defer close(stop)
		for range 12 {
			time.Sleep(time.Duration(300+rand.IntN(1500)) * time.Millisecond)
			e.kill()
			e.start()
		}
	}()
	e.verify(e.traffic(20, stop))
}

func TestOutage(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.start()
	stop := make(chan struct{})
	go func() {
		defer close(stop)
		for range 2 {
			time.Sleep(6 * time.Second) // long enough for a segment to be loading
			e.docker("kill", e.container)
			time.Sleep(6 * time.Second)
			e.docker("start", e.container)
			e.waitCH()
		}
	}()
	e.verify(e.traffic(20, stop))
}

// Replays a whole spool that ClickHouse has already loaded, as after a crash between
// INSERT and delete, and checks that awkward but valid values survive the round trip.
func TestReplay(t *testing.T) {
	t.Parallel()
	e := setup(t)
	e.docker("pause", e.container)
	e.start()
	for i := range 5 {
		if s, err := e.post(batch(hexID(), hexID(), time.Now().UnixMilli(), 1, 10+i)); s != 204 {
			t.Fatal(s, err)
		}
	}
	odd := strings.Replace(string(batch(hexID(), hexID(), 1000, 1, 1)), `"level":7,`,
		`"level":7,"date":"2026-12-22","when":"2026-12-22 10:00:00","num":"42","nul":"a\u0000b","text":"\ud83d\ude00\"\\\n","null":true,"tiny":1e-300,"huge":1e300,"big":18446744073709551616,"neg":-0,`, 1)
	odd = strings.Replace(odd, `"ev":[`, `"dropped":3,"ev":[{"q":9,"n":"Bad"},`, 1)
	if s, err := e.post([]byte(odd)); s != 204 {
		t.Fatal(s, err)
	}
	e.kill()
	backup := filepath.Join(e.dir, "backup")
	if err := os.CopyFS(backup, os.DirFS(e.spool)); err != nil {
		t.Fatal(err)
	}
	if e.segments(backup) == 0 {
		t.Fatal("nothing was spooled")
	}
	e.docker("unpause", e.container)
	const counts = "SELECT (SELECT count() FROM guelta.events_raw), (SELECT count() FROM guelta.rejects), (SELECT sum(dropped) FROM guelta.events)"
	for range 2 {
		e.start()
		e.drain()
		e.want(counts, "61\t1\t3")
		e.kill()
		if err := os.RemoveAll(e.spool); err != nil {
			t.Fatal(err)
		}
		if err := os.CopyFS(e.spool, os.DirFS(backup)); err != nil {
			t.Fatal(err)
		}
	}
	e.want(`SELECT toString(props.date), toString(props.when), props.num.:String, length(props.nul.:String), props.text.:String = '😀"\\\n', props.null.:Bool, props.tiny.:Float64, props.huge.:Float64 FROM guelta.events WHERE session_day = '1970-01-01'`,
		"2026-12-22\t2026-12-22 10:00:00\t42\t3\t1\ttrue\t1e-300\t1e300")
}

// Validation should make this impossible, but if ClickHouse refuses one row the rest
// of its segment must still load.
func TestRefusedRow(t *testing.T) {
	t.Parallel()
	e := setup(t)
	good, err := protocol.Parse(batch(hexID(), hexID(), time.Now().UnixMilli(), 1, 100), time.Now(), "", func(string) (string, bool) { return "demo", true })
	if err != nil {
		t.Fatal(err)
	}
	sp, err := spool.Open(spool.Options{Dir: e.spool, MaxBytes: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	if err := sp.Append(bytes.Replace(good.Events, []byte(`"level":350,`), []byte(`"level":99999999999999999999,`), 1), nil); err != nil {
		t.Fatal(err)
	}
	sp.Close()
	e.start()
	e.drain()
	e.want("SELECT count(), (SELECT count() FROM guelta.rejects WHERE app = 'demo' AND reason = 'refused_by_clickhouse' AND raw LIKE '%99999999999999999999%') FROM guelta.events", "99\t1")
}

func TestLoad(t *testing.T) {
	e := setup(t)
	e.start()
	const events = 40
	sent := 0
	report := func(name string, took time.Duration, lat []time.Duration) {
		slices.Sort(lat)
		p := func(q float64) time.Duration { return lat[int(q*float64(len(lat)-1))].Round(10 * time.Microsecond) }
		t.Logf("%s: %.0f requests/s, %.0f events/s, p50 %v, p99 %v, max %v", name,
			float64(len(lat))/took.Seconds(), float64(len(lat)*events)/took.Seconds(), p(.5), p(.99), p(1))
		sent += len(lat) * events
	}
	run := func(name string, workers, rate int, length time.Duration) {
		var mu sync.Mutex
		var lat []time.Duration
		var wg sync.WaitGroup
		var ticket atomic.Int64
		begin := time.Now()
		for range workers {
			wg.Go(func() {
				var mine []time.Duration
				for time.Since(begin) < length {
					due := time.Now()
					if rate > 0 { // open loop: latency counts from the scheduled time
						due = begin.Add(time.Duration(ticket.Add(1)) * time.Second / time.Duration(rate))
						time.Sleep(time.Until(due))
					}
					if s, err := e.post(batch(hexID(), hexID(), time.Now().UnixMilli(), 1, events)); s != 204 {
						t.Errorf("status %d %v", s, err)
						return
					}
					mine = append(mine, time.Since(due))
				}
				mu.Lock()
				lat = append(lat, mine...)
				mu.Unlock()
			})
		}
		wg.Wait()
		report(name, time.Since(begin), lat)
	}
	run("steady 500/s", 128, 500, 20*time.Second)
	run("as fast as possible", 64, 0, 8*time.Second)
	begin := time.Now()
	e.drain()
	t.Logf("backlog drained %v after the load stopped", time.Since(begin).Round(100*time.Millisecond))
	rss, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", e.proc.Process.Pid))
	for l := range strings.Lines(string(rss)) {
		if strings.HasPrefix(l, "VmHWM") {
			t.Log("gueltad peak memory:", strings.TrimSpace(strings.TrimPrefix(l, "VmHWM:")))
		}
	}
	e.want("SELECT count(), uniqExact(sid, seq) FROM guelta.events_raw", fmt.Sprintf("%d\t%d", sent, sent))
}
