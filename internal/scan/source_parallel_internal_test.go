package scan

import (
	"bytes"
	"context"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// delayServer は、返事を始める前に delay だけ遅れる Range のサーバー。同時に動いている要求の数の最大を数える。
type delayServer struct {
	data     []byte
	delay    time.Duration
	inflight atomic.Int64
	maxSeen  atomic.Int64
	requests atomic.Int64
}

func (s *delayServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	cur := s.inflight.Add(1)
	defer s.inflight.Add(-1)
	for {
		m := s.maxSeen.Load()
		if cur <= m || s.maxSeen.CompareAndSwap(m, cur) {
			break
		}
	}
	time.Sleep(s.delay)
	w.Header().Set("ETag", `"v1"`)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(s.data))
}

func testFetch() FetchConfig {
	return FetchConfig{Retries: 3, Backoff: []time.Duration{time.Millisecond}, URLWait: time.Second, AttemptTimeout: 5 * time.Second}
}

func randBytes(n int, seed int64) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(b)
	return b
}

// 先読みで持つ塊は並べる数まで・同時に動く要求も並べる数まで・中身は先頭から順（食い違いなし）。
func TestParallelSourceBounds(t *testing.T) {
	const chunk, par = 64 << 10, 4
	ds := &delayServer{data: randBytes(3<<20, 1), delay: 5 * time.Millisecond}
	srv := httptest.NewServer(ds)
	defer srv.Close()
	cfg := testFetch()
	cfg.Parallel = par
	h := NewHTTPSource(context.Background(), srv.URL, int64(len(ds.data)), cfg)
	ps := NewParallelSource(h, chunk, par)
	defer ps.Close()
	buf := make([]byte, 256<<10)
	for off := int64(0); off < int64(len(ds.data)); off += int64(len(buf)) {
		n, err := ps.ReadAt(buf, off)
		if err != nil {
			t.Fatalf("off=%d: %v", off, err)
		}
		if !bytes.Equal(buf[:n], ds.data[off:off+int64(n)]) {
			t.Fatalf("off=%d：中身が違う", off)
		}
		if got := ps.held(); got > par {
			t.Fatalf("持っている塊が並べる数を超えた: %d > %d", got, par)
		}
	}
	if m := ds.maxSeen.Load(); m > par {
		t.Fatalf("同時の要求が並べる数を超えた: %d > %d", m, par)
	} else if m < 2 {
		t.Fatalf("並んでいない（同時の要求の最大 %d）", m)
	}
	if len(ps.free) > par {
		t.Fatalf("使い回しの入れ物が多すぎる: %d", len(ps.free))
	}
}

// 並べないとき（1本ずつ）より、遅れのあるサーバーで速い。
func TestParallelSourceFasterThanSerial(t *testing.T) {
	const chunk = 64 << 10
	data := randBytes(2<<20, 2)
	run := func(par int) time.Duration {
		ds := &delayServer{data: data, delay: 10 * time.Millisecond}
		srv := httptest.NewServer(ds)
		defer srv.Close()
		cfg := testFetch()
		cfg.Parallel = par
		h := NewHTTPSource(context.Background(), srv.URL, int64(len(data)), cfg)
		var src Source = h
		if par > 1 {
			ps := NewParallelSource(h, chunk, par)
			defer ps.Close()
			src = ps
		}
		buf := make([]byte, chunk)
		start := time.Now()
		for off := int64(0); off < int64(len(data)); off += chunk {
			if n, err := src.ReadAt(buf, off); err != nil || !bytes.Equal(buf[:n], data[off:off+int64(n)]) {
				t.Fatalf("par=%d off=%d: %v", par, off, err)
			}
		}
		return time.Since(start)
	}
	serial, parallel := run(1), run(8)
	t.Logf("遅れ 10ms・64KiB×32回：1本ずつ %v・8本並べ %v", serial.Round(time.Millisecond), parallel.Round(time.Millisecond))
	if parallel*2 > serial {
		t.Fatalf("並べても速くならない: 1本ずつ %v・並べ %v", serial, parallel)
	}
}

// 流れから飛ぶ・戻ると、先読みは捨てて、新しい位置から読み直す（持つ量は上限の中のまま）。
func TestParallelSourceJumpsDropReadAhead(t *testing.T) {
	const chunk, par = 32 << 10, 3
	ds := &delayServer{data: randBytes(1<<20, 3), delay: time.Millisecond}
	srv := httptest.NewServer(ds)
	defer srv.Close()
	cfg := testFetch()
	cfg.Parallel = par
	h := NewHTTPSource(context.Background(), srv.URL, int64(len(ds.data)), cfg)
	ps := NewParallelSource(h, chunk, par)
	defer ps.Close()
	buf := make([]byte, 100<<10)
	for _, off := range []int64{0, 100 << 10, 700 << 10, 10 << 10, 900 << 10, 0, 333333, 334000, 500 << 10} {
		n, err := ps.ReadAt(buf, off)
		if err != nil && n == len(buf) {
			t.Fatalf("off=%d: %v", off, err)
		}
		if !bytes.Equal(buf[:n], ds.data[off:off+int64(n)]) {
			t.Fatalf("off=%d：中身が違う", off)
		}
		if got := ps.held(); got > par {
			t.Fatalf("off=%d：持っている塊が並べる数を超えた: %d", off, got)
		}
	}
	// 小さい読み（塊より小さい）は、先読みを使わず、流れも壊さない。
	before := ds.requests.Load()
	small := make([]byte, 100)
	if _, err := ps.ReadAt(small, 777); err != nil || !bytes.Equal(small, ds.data[777:877]) {
		t.Fatalf("小さい読みが違う: %v", err)
	}
	if ds.requests.Load() == before {
		t.Fatalf("小さい読みが取り寄せに出ていない")
	}
}
