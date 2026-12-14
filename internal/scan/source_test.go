package scan_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imperial-messenger/teratlas/internal/clamd"
	"github.com/imperial-messenger/teratlas/internal/scan"
	"github.com/imperial-messenger/teratlas/internal/testutil"
)

// rangeServer は、Range を返す小さな HTTP サーバー。ふるまいは、試験から変えられる。
type rangeServer struct {
	data     []byte
	requests atomic.Int64
	abortN   atomic.Int64              // 先頭からこの数の要求は、途中で切る
	cutBytes int                       // 切るまでに返すバイト数
	gate     func(r *http.Request) int // 0 以外なら、その状態コードを返す
}

// cutWriter は、決めたバイト数を書いたら、接続を切る。
type cutWriter struct {
	http.ResponseWriter
	left int
}

func (c *cutWriter) Write(p []byte) (int, error) {
	if len(p) > c.left {
		if c.left > 0 {
			_, _ = c.ResponseWriter.Write(p[:c.left])
			c.ResponseWriter.(http.Flusher).Flush()
		}
		panic(http.ErrAbortHandler)
	}
	c.left -= len(p)
	return c.ResponseWriter.Write(p)
}

func (s *rangeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	n := s.requests.Add(1)
	if s.gate != nil {
		if code := s.gate(r); code != 0 {
			w.WriteHeader(code)
			return
		}
	}
	w.Header().Set("ETag", `"v1"`)
	if n <= s.abortN.Load() {
		w = &cutWriter{ResponseWriter: w, left: s.cutBytes}
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(s.data))
}

func scanURL(t *testing.T, src scan.Source, f *testutil.FakeClamd) scan.Result {
	t.Helper()
	return scan.Run(context.Background(), scan.Config{
		Source: src,
		Engine: clamd.New(f.Socket(), clamd.Options{}),
	})
}

func fastFetch() scan.FetchConfig {
	return scan.FetchConfig{Retries: 3, Backoff: []time.Duration{time.Millisecond}, URLWait: 2 * time.Second, AttemptTimeout: 5 * time.Second}
}

func TestURLSourceFindsMarkerWithRanges(t *testing.T) {
	data := makeZip(t, []ent{{"a", fill(3000), false}, {"b", withMarker(5000, 100), false}})
	rs := &rangeServer{data: data}
	srv := httptest.NewServer(rs)
	defer srv.Close()
	f := testutil.StartFakeClamd(t)
	src := scan.NewHTTPSource(context.Background(), srv.URL+"/obj", int64(len(data)), fastFetch())
	res := scanURL(t, scan.NewCachedSource(src, 4096, 8), f)
	wantResult(t, res, scan.ResultInfected, "")
	if src.Requests() == 0 {
		t.Fatal("要求が出ていない")
	}
}

func TestURLSourceRetriesFromCutPosition(t *testing.T) {
	data := makeGz(t, makeTar(t, []ent{{"a", fill(4000), false}}))
	rs := &rangeServer{data: data}
	rs.abortN.Store(2) // 最初の2回の要求は、10バイトで切れる
	rs.cutBytes = 10
	srv := httptest.NewServer(rs)
	defer srv.Close()
	f := testutil.StartFakeClamd(t)
	src := scan.NewHTTPSource(context.Background(), srv.URL, int64(len(data)), fastFetch())
	res := scanURL(t, src, f)
	wantResult(t, res, scan.ResultClean, "")
	if rs.requests.Load() < 3 {
		t.Fatalf("やり直しの要求が出ていない: %d", rs.requests.Load())
	}
}

func TestURLSourceGivesUpAfterRetries(t *testing.T) {
	data := fill(5000)
	rs := &rangeServer{data: data}
	rs.abortN.Store(1000)
	srv := httptest.NewServer(rs)
	defer srv.Close()
	f := testutil.StartFakeClamd(t)
	src := scan.NewHTTPSource(context.Background(), srv.URL, int64(len(data)), fastFetch())
	res := scanURL(t, src, f)
	wantResult(t, res, scan.ResultError, scan.ErrDownloadFailed)
}

func TestURLSourceStatusCodes(t *testing.T) {
	cases := map[int]string{
		http.StatusNotFound:  scan.ErrNotFound,
		http.StatusGone:      scan.ErrNotFound,
		http.StatusForbidden: scan.ErrURLExpired,
	}
	for code, kind := range cases {
		rs := &rangeServer{data: fill(100), gate: func(*http.Request) int { return code }}
		srv := httptest.NewServer(rs)
		f := testutil.StartFakeClamd(t)
		cfg := fastFetch()
		cfg.URLWait = 50 * time.Millisecond
		src := scan.NewHTTPSource(context.Background(), srv.URL, 100, cfg)
		res := scanURL(t, src, f)
		srv.Close()
		wantResult(t, res, scan.ResultError, kind)
	}
}

func TestURLSourceSizeMismatch(t *testing.T) {
	// 言われた大きさと、実物の大きさが違う。
	rs := &rangeServer{data: fill(5000)}
	srv := httptest.NewServer(rs)
	defer srv.Close()
	f := testutil.StartFakeClamd(t)
	src := scan.NewHTTPSource(context.Background(), srv.URL, 4000, fastFetch())
	res := scanURL(t, src, f)
	wantResult(t, res, scan.ResultError, scan.ErrSizeMismatch)
}

func TestURLSourceContinuesWithNewURLAfterExpiry(t *testing.T) {
	data := makeZip(t, []ent{{"a", fill(2000), true}, {"b", fill(2000), true}, {"c", withMarker(10, 10), true}})
	var expired atomic.Bool
	rs := &rangeServer{data: data}
	rs.gate = func(r *http.Request) int {
		if r.URL.Path == "/old" && expired.Load() {
			return http.StatusForbidden
		}
		if r.URL.Path == "/old" && rs.requests.Load() >= 3 {
			expired.Store(true)
			return http.StatusForbidden
		}
		return 0
	}
	srv := httptest.NewServer(rs)
	defer srv.Close()
	f := testutil.StartFakeClamd(t)
	src := scan.NewHTTPSource(context.Background(), srv.URL+"/old", int64(len(data)), fastFetch())
	go func() {
		for !expired.Load() {
			time.Sleep(time.Millisecond)
		}
		src.SetURL(srv.URL + "/new")
	}()
	res := scanURL(t, src, f)
	wantResult(t, res, scan.ResultInfected, "")
	if !expired.Load() {
		t.Fatal("期限切れを起こせていない")
	}
}

func TestURLExpiredWithoutNewURLIsError(t *testing.T) {
	rs := &rangeServer{data: fill(5000), gate: func(*http.Request) int { return http.StatusForbidden }}
	srv := httptest.NewServer(rs)
	defer srv.Close()
	f := testutil.StartFakeClamd(t)
	cfg := fastFetch()
	cfg.URLWait = 100 * time.Millisecond
	src := scan.NewHTTPSource(context.Background(), srv.URL, 5000, cfg)
	start := time.Now()
	res := scanURL(t, src, f)
	wantResult(t, res, scan.ResultError, scan.ErrURLExpired)
	if time.Since(start) > 3*time.Second {
		t.Fatalf("待ちが長すぎる")
	}
}

func TestCachedSourceReducesRequests(t *testing.T) {
	data := fill(100000)
	rs := &rangeServer{data: data}
	srv := httptest.NewServer(rs)
	defer srv.Close()
	src := scan.NewHTTPSource(context.Background(), srv.URL, int64(len(data)), fastFetch())
	c := scan.NewCachedSource(src, 16384, 4)
	buf := make([]byte, 100)
	for i := 0; i < 20; i++ {
		if _, err := c.ReadAt(buf, int64(100+i*50)); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(buf, data[100+19*50:100+19*50+100]) {
		t.Fatal("読んだ中身が違う")
	}
	if src.Requests() != 1 {
		t.Fatalf("同じブロックの小さい読みは1回の要求で足りるはず: %d", src.Requests())
	}
}
