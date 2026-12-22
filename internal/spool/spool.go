// Package spool is an append-only, crash-safe queue of segments on local disk.
//
// A frame is [payload length u32][CRC-32C u32][kind byte][payload], little endian;
// the checksum covers kind and payload. Append returns only after fsync. After any
// write error the segment is abandoned, so nothing acknowledged ever follows a
// damaged frame.
package spool

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	KindEvents  byte = 'E'
	KindRejects byte = 'R'

	headerSize = 9
	maxFrame   = 64 << 20
	groupBytes = 4 << 20 // stop collecting requests for one fsync beyond this
	suffix     = ".seg"
	failedDir  = "failed"
)

var (
	ErrFull   = errors.New("spool is full")
	ErrClosed = errors.New("spool is closed")

	castagnoli = crc32.MakeTable(crc32.Castagnoli)
)

type Options struct {
	Dir          string
	MaxBytes     int64         // Append fails with ErrFull at this size
	SegmentBytes int64         // default 8 MB
	SegmentAge   time.Duration // default 5 s
}

// Segment is a sealed segment. ID is unique forever and never reused, because
// ClickHouse silently skips an insert whose token it has already seen.
type Segment struct {
	ID    string
	Bytes int64

	recovered bool // left by an earlier process, so its end may be torn
}

// Created is the time encoded in the segment ID.
func (s Segment) Created() time.Time {
	var ns int64
	fmt.Sscanf(s.ID, "%d-", &ns)
	return time.Unix(0, ns)
}

type Stats struct {
	Bytes  int64
	Sealed int
	Failed int
	Oldest time.Time // zero when nothing is waiting
	Err    error     // result of the most recent write
}

type request struct {
	data []byte
	done chan error
}

type Spool struct {
	opt    Options
	lock   *os.File
	reqs   chan request
	quit   chan struct{}
	done   chan struct{}
	notify chan struct{}
	once   sync.Once

	mu       sync.Mutex
	sealed   []Segment
	sealedSz int64
	curSz    int64
	failed   int
	err      error

	// Owned by the writer goroutine.
	cur    *os.File
	curSeg Segment
	lastNS int64
}

// Open locks dir and recovers every segment left by an earlier process.
func Open(opt Options) (*Spool, error) {
	if opt.SegmentBytes == 0 {
		opt.SegmentBytes = 8 << 20
	}
	if opt.SegmentAge == 0 {
		opt.SegmentAge = 5 * time.Second
	}
	if err := os.MkdirAll(filepath.Join(opt.Dir, failedDir), 0o750); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(opt.Dir, "lock"), os.O_CREATE|os.O_RDWR, 0o640)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("spool %s is in use by another process: %w", opt.Dir, err)
	}
	s := &Spool{
		opt: opt, lock: lock,
		reqs: make(chan request), quit: make(chan struct{}), done: make(chan struct{}),
		notify: make(chan struct{}, 1),
	}
	if err := s.recover(); err != nil {
		lock.Close()
		return nil, err
	}
	go s.run()
	return s, nil
}

func (s *Spool) recover() error {
	entries, err := os.ReadDir(s.opt.Dir) // sorted by name, so by creation time
	if err != nil {
		return err
	}
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), suffix)
		if !ok {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		s.sealed = append(s.sealed, Segment{ID: id, Bytes: info.Size(), recovered: true})
		s.sealedSz += info.Size()
	}
	failed, err := os.ReadDir(filepath.Join(s.opt.Dir, failedDir))
	s.failed = len(failed)
	if len(s.sealed) > 0 {
		s.wake()
	}
	return err
}

// Append durably stores the non-empty payloads. A nil error means they are on disk.
func (s *Spool) Append(events, rejects []byte) error {
	s.mu.Lock()
	full := s.sealedSz+s.curSz >= s.opt.MaxBytes
	s.mu.Unlock()
	if full {
		return ErrFull
	}
	var data []byte
	if len(events) > 0 {
		data = appendFrame(data, KindEvents, events)
	}
	if len(rejects) > 0 {
		data = appendFrame(data, KindRejects, rejects)
	}
	if len(data) == 0 {
		return nil
	}
	r := request{data, make(chan error, 1)}
	select {
	case s.reqs <- r: // unbuffered: once received, the writer always answers
		return <-r.done
	case <-s.quit:
		return ErrClosed
	}
}

func appendFrame(dst []byte, kind byte, payload []byte) []byte {
	crc := crc32.Update(crc32.Checksum([]byte{kind}, castagnoli), castagnoli, payload)
	dst = binary.LittleEndian.AppendUint32(dst, uint32(len(payload)))
	dst = binary.LittleEndian.AppendUint32(dst, crc)
	dst = append(dst, kind)
	return append(dst, payload...)
}

func (s *Spool) run() {
	defer close(s.done)
	age := time.NewTimer(time.Hour)
	age.Stop()
	for {
		select {
		case r := <-s.reqs:
			fresh := s.cur == nil
			s.commit(s.collect(r))
			if s.cur != nil && s.curSeg.Bytes >= s.opt.SegmentBytes {
				s.seal()
			} else if s.cur != nil && fresh {
				age.Reset(s.opt.SegmentAge)
			}
		case <-age.C:
			s.seal()
		case <-s.quit:
			s.seal()
			return
		}
	}
}

// collect gathers the requests already waiting so that they share one fsync.
func (s *Spool) collect(first request) []request {
	group, size := []request{first}, len(first.data)
	for size < groupBytes {
		select {
		case r := <-s.reqs:
			group = append(group, r)
			size += len(r.data)
		default:
			return group
		}
	}
	return group
}

func (s *Spool) commit(group []request) {
	var buf []byte
	for _, r := range group {
		buf = append(buf, r.data...)
	}
	err := s.write(buf)
	if err != nil && s.cur != nil {
		// Best effort: drop the unacknowledged tail, then never touch this file again.
		_ = s.cur.Truncate(s.curSeg.Bytes)
		s.seal()
	}
	s.mu.Lock()
	s.err = err
	s.curSz = s.curSeg.Bytes
	s.mu.Unlock()
	for _, r := range group {
		r.done <- err
	}
}

func (s *Spool) write(buf []byte) error {
	if s.cur == nil {
		s.lastNS = max(s.lastNS+1, time.Now().UnixNano())
		var salt [4]byte
		rand.Read(salt[:])
		id := fmt.Sprintf("%020d-%s", s.lastNS, hex.EncodeToString(salt[:]))
		f, err := os.OpenFile(s.path(id), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
		if err != nil {
			return err
		}
		s.cur, s.curSeg = f, Segment{ID: id}
		if err := syncDir(s.opt.Dir); err != nil {
			return err
		}
	}
	if _, err := s.cur.Write(buf); err != nil {
		return err
	}
	if err := s.cur.Sync(); err != nil {
		return err
	}
	s.curSeg.Bytes += int64(len(buf))
	return nil
}

func (s *Spool) seal() {
	if s.cur == nil {
		return
	}
	s.cur.Close() // already synced
	seg := s.curSeg
	s.cur, s.curSeg = nil, Segment{}
	if seg.Bytes == 0 {
		os.Remove(s.path(seg.ID))
		return
	}
	s.mu.Lock()
	s.sealed = append(s.sealed, seg)
	s.sealedSz += seg.Bytes
	s.curSz = 0
	s.mu.Unlock()
	s.wake()
}

func (s *Spool) wake() {
	select {
	case s.notify <- struct{}{}:
	default:
	}
}

// Notify receives a value after segments are sealed.
func (s *Spool) Notify() <-chan struct{} { return s.notify }

// Sealed lists the segments ready to load, oldest first.
func (s *Spool) Sealed() []Segment {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sealed)
}

// Contents is the readable part of a segment.
type Contents struct {
	Events, Rejects []byte
	// Damaged is set when acknowledged frames may be missing: valid frames follow an
	// unreadable part, or a segment sealed by this process cannot be read completely.
	Damaged bool
	// Unread counts the bytes after the last valid frame. In a recovered segment they
	// are normally a write that a crash cut off, which was never acknowledged.
	Unread int
}

func (s *Spool) Read(seg Segment) (Contents, error) {
	data, err := os.ReadFile(s.path(seg.ID))
	if err != nil {
		return Contents{}, err
	}
	if seg.recovered {
		return decode(data), nil
	}
	// Bytes covers exactly the acknowledged frames; a failed write may have left more.
	c := decode(data[:min(int64(len(data)), seg.Bytes)])
	c.Damaged = c.Damaged || c.Unread > 0 || int64(len(data)) < seg.Bytes
	return c, nil
}

// decode reads every valid frame. After an unreadable part it searches for the next one.
func decode(data []byte) (c Contents) {
	for len(data) > 0 {
		body := frame(data)
		if body == nil {
			c.Unread++
			data = data[1:]
			continue
		}
		c.Damaged = c.Damaged || c.Unread > 0
		c.Unread = 0
		if body[0] == KindEvents {
			c.Events = append(c.Events, body[1:]...)
		} else {
			c.Rejects = append(c.Rejects, body[1:]...)
		}
		data = data[headerSize-1+len(body):]
	}
	return c
}

// frame returns the kind byte and payload of the frame data starts with, or nil.
func frame(data []byte) []byte {
	if len(data) < headerSize || (data[8] != KindEvents && data[8] != KindRejects) {
		return nil
	}
	n := int(binary.LittleEndian.Uint32(data))
	if n == 0 || n > maxFrame || len(data) < headerSize+n {
		return nil
	}
	body := data[8 : headerSize+n]
	if crc32.Checksum(body, castagnoli) != binary.LittleEndian.Uint32(data[4:]) {
		return nil
	}
	return body
}

// Remove deletes a loaded segment.
func (s *Spool) Remove(seg Segment) error {
	return s.drop(seg, os.Remove(s.path(seg.ID)), 0)
}

// Quarantine moves a segment to failed/ for inspection.
func (s *Spool) Quarantine(seg Segment) error {
	err := os.Rename(s.path(seg.ID), filepath.Join(s.opt.Dir, failedDir, seg.ID+suffix))
	return s.drop(seg, err, 1)
}

func (s *Spool) drop(seg Segment, err error, failed int) error {
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.sealed, seg); i >= 0 {
		s.sealed = slices.Delete(s.sealed, i, i+1)
		s.sealedSz -= seg.Bytes
		s.failed += failed
	}
	return nil
}

func (s *Spool) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := Stats{Bytes: s.sealedSz + s.curSz, Sealed: len(s.sealed), Failed: s.failed, Err: s.err}
	if len(s.sealed) > 0 {
		st.Oldest = s.sealed[0].Created()
	}
	if st.Err == nil && st.Bytes >= s.opt.MaxBytes {
		st.Err = ErrFull
	}
	return st
}

// Check reports whether the spool can accept data. After a failed write it tries the
// disk again, because without traffic nothing else would notice a recovery.
func (s *Spool) Check() error {
	err := s.Stats().Err
	if err == nil || errors.Is(err, ErrFull) {
		return err
	}
	f, err := os.CreateTemp(s.opt.Dir, "check-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(make([]byte, 64<<10)); err != nil {
		return err
	}
	return f.Sync()
}

// Close seals the current segment and releases the directory.
func (s *Spool) Close() {
	s.once.Do(func() {
		close(s.quit)
		<-s.done
		s.lock.Close()
	})
}

func (s *Spool) path(id string) string { return filepath.Join(s.opt.Dir, id+suffix) }

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
