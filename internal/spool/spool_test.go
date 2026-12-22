package spool

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func open(t *testing.T, opt Options) *Spool {
	t.Helper()
	if opt.MaxBytes == 0 {
		opt.MaxBytes = 1 << 30
	}
	s, err := Open(opt)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func TestConcurrentAppendsSurviveReopen(t *testing.T) {
	dir := t.TempDir()
	s := open(t, Options{Dir: dir, SegmentBytes: 4096})
	var wg sync.WaitGroup
	for i := range 500 {
		wg.Go(func() {
			if err := s.Append(fmt.Appendf(nil, "e%d\n", i), fmt.Appendf(nil, "r%d\n", i)); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	s.Close()
	if err := s.Append([]byte("x"), nil); !errors.Is(err, ErrClosed) {
		t.Errorf("append after close: %v", err)
	}

	s = open(t, Options{Dir: dir})
	var events, rejects string
	for _, seg := range s.Sealed() {
		c, err := s.Read(seg)
		if err != nil || c.Damaged {
			t.Fatal(err, c.Damaged)
		}
		events += string(c.Events)
		rejects += string(c.Rejects)
		if age := time.Since(seg.Created()); age < 0 || age > time.Minute {
			t.Errorf("segment age %v", age)
		}
		if err := s.Remove(seg); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 500 {
		if strings.Count("\n"+events, fmt.Sprintf("\ne%d\n", i)) != 1 || strings.Count("\n"+rejects, fmt.Sprintf("\nr%d\n", i)) != 1 {
			t.Errorf("record %d is not present exactly once", i)
		}
	}
	if st := s.Stats(); st.Bytes != 0 || st.Sealed != 0 {
		t.Errorf("after removal: %+v", st)
	}
}

// A crash can cut the file anywhere; every complete frame before the cut must be read.
func TestTornTailAtEveryOffset(t *testing.T) {
	var data []byte
	var ends []int
	for i := range 5 {
		data = appendFrame(data, KindEvents, fmt.Appendf(nil, "record %d\n", i))
		ends = append(ends, len(data))
	}
	for cut := range len(data) + 1 {
		want := 0
		for _, e := range ends {
			if e <= cut {
				want++
			}
		}
		for _, tail := range [][]byte{nil, make([]byte, 64)} { // cut off, or zero-filled
			c := decode(append(data[:cut:cut], tail...))
			if got := strings.Count(string(c.Events), "\n"); got != want || c.Damaged {
				t.Fatalf("cut at %d: %d records, damaged %v, want %d", cut, got, c.Damaged, want)
			}
		}
	}
}

func TestCorruptionInTheMiddleIsReported(t *testing.T) {
	data := appendFrame(nil, KindEvents, []byte("one\n"))
	at := len(data) + headerSize
	data = appendFrame(data, KindEvents, []byte("two\n"))
	data = appendFrame(data, KindEvents, []byte("three\n"))
	data[at] ^= 1
	if c := decode(data); string(c.Events) != "one\nthree\n" || !c.Damaged {
		t.Errorf("%q damaged=%v", c.Events, c.Damaged)
	}
}

func TestCorruptLengthLosesOnlyItsFrame(t *testing.T) {
	data := appendFrame(nil, KindEvents, []byte("one\n"))
	at := len(data)
	data = appendFrame(data, KindEvents, []byte("two\n"))
	data = appendFrame(data, KindRejects, []byte("three\n"))
	for bit := range 32 {
		bad := append([]byte(nil), data...)
		bad[at+bit/8] ^= 1 << (bit % 8)
		if c := decode(bad); string(c.Events) != "one\n" || string(c.Rejects) != "three\n" || !c.Damaged {
			t.Errorf("bit %d: %q %q damaged=%v", bit, c.Events, c.Rejects, c.Damaged)
		}
	}
}

// Only a segment from an earlier process may have a torn end.
func TestUnreadableEnd(t *testing.T) {
	dir := t.TempDir()
	s := open(t, Options{Dir: dir, SegmentBytes: 1})
	if err := s.Append([]byte("one\n"), []byte("two\n")); err != nil {
		t.Fatal(err)
	}
	<-s.Notify()
	seg := s.Sealed()[0]
	data, err := os.ReadFile(s.path(seg.ID))
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	for _, d := range [][]byte{data, data[:len(data)-3]} {
		if err := os.WriteFile(s.path(seg.ID), d, 0o640); err != nil {
			t.Fatal(err)
		}
		if c, err := s.Read(seg); err != nil || string(c.Events) != "one\n" || !c.Damaged {
			t.Errorf("sealed here: %+v %v", c, err)
		}
	}
	s.Close()
	s = open(t, Options{Dir: dir})
	if c, err := s.Read(s.Sealed()[0]); err != nil || string(c.Events) != "one\n" || c.Damaged || c.Unread == 0 {
		t.Errorf("recovered: %+v %v", c, err)
	}
}

func TestFullThenDrained(t *testing.T) {
	s := open(t, Options{Dir: t.TempDir(), MaxBytes: 100, SegmentBytes: 1})
	if err := s.Append(make([]byte, 200), nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Append([]byte("x"), nil); !errors.Is(err, ErrFull) || s.Stats().Err == nil {
		t.Fatalf("want ErrFull, got %v", err)
	}
	<-s.Notify()
	if err := s.Remove(s.Sealed()[0]); err != nil {
		t.Fatal(err)
	}
	if err := s.Append([]byte("x"), nil); err != nil || s.Stats().Err != nil {
		t.Fatal(err)
	}
}

func TestWriteErrorAbandonsSegment(t *testing.T) {
	s := open(t, Options{Dir: t.TempDir()})
	if err := s.Append([]byte("good\n"), nil); err != nil {
		t.Fatal(err)
	}
	s.cur.Close() // the writer is idle; the next write fails
	if err := s.Append([]byte("lost\n"), nil); err == nil || s.Stats().Err == nil {
		t.Fatal("write to a closed file was acknowledged")
	}
	if err := s.Append([]byte("later\n"), nil); err != nil {
		t.Fatal(err)
	}
	s.Close()
	var all string
	for _, seg := range s.Sealed() {
		c, _ := s.Read(seg)
		all += string(c.Events)
	}
	if all != "good\nlater\n" || len(s.Sealed()) != 2 {
		t.Errorf("%q in %d segments", all, len(s.Sealed()))
	}
}

func TestSealByAgeLockAndQuarantine(t *testing.T) {
	dir := t.TempDir()
	s := open(t, Options{Dir: dir, SegmentAge: 10 * time.Millisecond})
	if _, err := Open(Options{Dir: dir}); err == nil {
		t.Error("a second process could open the spool")
	}
	if err := s.Append([]byte("x"), nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Notify():
	case <-time.After(5 * time.Second):
		t.Fatal("segment was not sealed by age")
	}
	seg := s.Sealed()[0]
	if err := s.Quarantine(seg); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, failedDir, seg.ID+suffix)); err != nil || s.Stats().Failed != 1 {
		t.Error(err, s.Stats())
	}
}
