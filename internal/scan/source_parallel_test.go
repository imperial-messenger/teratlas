package scan_test

import (
	"bytes"
	"context"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imperial-messenger/teratlas/internal/scan"
)

// noise は、圧縮されにくい（決まった並びの）バイト列。
func noise(n int, seed int64) []byte {
	b := make([]byte, n)
	rand.New(rand.NewSource(seed)).Read(b)
	return b
}

// scanWith は、同じ設定で1件流して結果を返す（検査エンジンは、目印を見つけたら infected を返す物）。
func scanWith(src scan.Source) scan.Result {
	return scan.Run(context.Background(), scan.Config{
		Source: src, Engine: memEngine{}, ChunkBytes: 1000, RangeBytes: 1024, ProgressEvery: time.Hour,
	})
}

func sameResult(t *testing.T, name string, serial, par scan.Result) {
	t.Helper()
	a, b := serial, par
	a.Stats.Ms, b.Stats.Ms = 0, 0
	a.Stats.Requests, b.Stats.Requests = 0, 0
	if a.Result != b.Result || a.Detection != b.Detection || a.Reason != b.Reason || a.ErrorKind != b.ErrorKind ||
		a.Stats != b.Stats || (a.ScannedBytes == nil) != (b.ScannedBytes == nil) ||
		(a.ScannedBytes != nil && *a.ScannedBytes != *b.ScannedBytes) {
		t.Fatalf("%s：並べると結果が変わった\n  1本ずつ: %+v\n  並べた : %+v", name, serial, par)
	}
}

// 並べても、結果・目印の検出・壊れた物の扱いは、1本ずつのときと同じ（いろいろな入れ物・目印の有無・壊れ方）。
func TestParallelFetchSameResultAsSerial(t *testing.T) {
	for _, marker := range []bool{false, true} {
		for name, data := range retryFormats(t, marker) {
			variants := map[string][]byte{"そのまま": data}
			for _, f := range []struct {
				name string
				cut  int
			}{{"1/3 で切れた", len(data) / 3}, {"半分で切れた", len(data) / 2}, {"終わりの10バイトが無い", len(data) - 10}, {"終わりの1バイトが無い", len(data) - 1}} {
				if f.cut > 0 {
					variants[f.name] = data[:f.cut]
				}
			}
			flipped := append([]byte(nil), data...)
			flipped[len(flipped)/2] ^= 0xff
			variants["真ん中の1バイトが違う"] = flipped
			keys := make([]string, 0, len(variants))
			for k := range variants {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				d := variants[k]
				label := name + "／" + k
				srv := httptest.NewServer(&rangeServer{data: d})
				serial := scanWith(scan.NewHTTPSource(context.Background(), srv.URL, int64(len(d)), fastFetch()))
				cfg := fastFetch()
				cfg.Parallel = 4
				h := scan.NewHTTPSource(context.Background(), srv.URL, int64(len(d)), cfg)
				ps := scan.NewParallelSource(h, 256, 4)
				par := scanWith(ps)
				ps.Close()
				srv.Close()
				sameResult(t, label, serial, par)
				if marker && k == "そのまま" && par.Result != scan.ResultInfected {
					t.Fatalf("%s：目印を見つけない: %+v", label, par)
				}
			}
		}
	}
}

// 並べる取り寄せ（目次を飛んで読む所は、CachedSource のとおり）で、zip も同じ結果になる。
func TestParallelFetchWithCachedSourceLikeJob(t *testing.T) {
	data := makeZip(t, []ent{{"a", noise(30000, 1), false}, {"b", withMarker(5000, 3000), true}, {"c", noise(20000, 2), true}})
	srv := httptest.NewServer(&rangeServer{data: data})
	defer srv.Close()
	cfg := fastFetch()
	cfg.Parallel = 4
	h := scan.NewHTTPSource(context.Background(), srv.URL, int64(len(data)), cfg)
	ps := scan.NewParallelSource(h, 512, 4)
	defer ps.Close()
	res := scanWith(scan.NewCachedSource(ps, 4096, 8))
	wantResult(t, res, scan.ResultInfected, "")
}

func parallelCfg() scan.FetchConfig {
	c := fastFetch()
	c.Parallel = 4
	return c
}

func bigTarGz(t *testing.T, marker bool) []byte {
	third := noise(40000, 3)
	if marker {
		third = append(third, withMarker(10, 10)...)
	}
	return makeGz(t, makeTar(t, []ent{{"a", noise(40000, 1), false}, {"b", noise(40000, 2), false}, {"c", third, false}}))
}

// 切れても、切れた所から続けて、最後まで読める。
func TestParallelFetchRetriesFromCutPosition(t *testing.T) {
	data := bigTarGz(t, true)
	rs := &rangeServer{data: data}
	rs.abortN.Store(5) // 最初の5回の要求は、10バイトで切れる
	rs.cutBytes = 10
	srv := httptest.NewServer(rs)
	defer srv.Close()
	h := scan.NewHTTPSource(context.Background(), srv.URL, int64(len(data)), parallelCfg())
	ps := scan.NewParallelSource(h, 8192, 4)
	defer ps.Close()
	res := scanWith(ps)
	wantResult(t, res, scan.ResultInfected, "")
	if rs.requests.Load() < 6 {
		t.Fatalf("やり直しの要求が出ていない: %d", rs.requests.Load())
	}
}

// 503 が続いても、やり直して最後まで読める。やり直しの回数を超えれば download_failed。
func TestParallelFetch503(t *testing.T) {
	data := bigTarGz(t, false)
	var n atomic.Int64
	rs := &rangeServer{data: data, gate: func(*http.Request) int {
		if n.Add(1)%3 == 0 {
			return http.StatusServiceUnavailable
		}
		return 0
	}}
	srv := httptest.NewServer(rs)
	defer srv.Close()
	cfg := parallelCfg()
	cfg.Retries = 8 // 並べた要求の数え方が混ざっても、続けて 503 に当たりきらないように
	h := scan.NewHTTPSource(context.Background(), srv.URL, int64(len(data)), cfg)
	ps := scan.NewParallelSource(h, 8192, 4)
	defer ps.Close()
	wantResult(t, scanWith(ps), scan.ResultClean, "")

	rs2 := &rangeServer{data: data, gate: func(r *http.Request) int {
		if r.Header.Get("Range") != "bytes=0-8191" { // 先頭の塊だけが読めるあと、ほかは 503
			return http.StatusServiceUnavailable
		}
		return 0
	}}
	srv2 := httptest.NewServer(rs2)
	defer srv2.Close()
	h2 := scan.NewHTTPSource(context.Background(), srv2.URL, int64(len(data)), parallelCfg())
	ps2 := scan.NewParallelSource(h2, 8192, 4)
	defer ps2.Close()
	wantResult(t, scanWith(ps2), scan.ResultError, scan.ErrDownloadFailed)
}

// 404・416・大きさが違う・ETag が変わる、は 1本ずつのときと同じ種類の error。
func TestParallelFetchErrorKinds(t *testing.T) {
	data := bigTarGz(t, false)
	for code, kind := range map[int]string{http.StatusNotFound: scan.ErrNotFound, http.StatusGone: scan.ErrNotFound} {
		srv := httptest.NewServer(&rangeServer{data: data, gate: func(*http.Request) int { return code }})
		h := scan.NewHTTPSource(context.Background(), srv.URL, int64(len(data)), parallelCfg())
		ps := scan.NewParallelSource(h, 8192, 4)
		res := scanWith(ps)
		ps.Close()
		srv.Close()
		wantResult(t, res, scan.ResultError, kind)
	}
	// 言われた大きさと、実物の大きさが違う。
	srv := httptest.NewServer(&rangeServer{data: data})
	defer srv.Close()
	h := scan.NewHTTPSource(context.Background(), srv.URL, int64(len(data))-100, parallelCfg())
	ps := scan.NewParallelSource(h, 8192, 4)
	defer ps.Close()
	wantResult(t, scanWith(ps), scan.ResultError, scan.ErrSizeMismatch)
}

// 期限切れ：並べた全部の要求が 403 になっても、新しい URL を1回渡せば、全部が続く。
func TestParallelFetchContinuesWithNewURLAfterExpiry(t *testing.T) {
	data := bigTarGz(t, true)
	var expired atomic.Bool
	rs := &rangeServer{data: data}
	rs.gate = func(r *http.Request) int {
		if r.URL.Path == "/old" && expired.Load() {
			return http.StatusForbidden
		}
		if r.URL.Path == "/old" && rs.requests.Load() >= 6 {
			expired.Store(true)
			return http.StatusForbidden
		}
		return 0
	}
	srv := httptest.NewServer(rs)
	defer srv.Close()
	h := scan.NewHTTPSource(context.Background(), srv.URL+"/old", int64(len(data)), parallelCfg())
	ps := scan.NewParallelSource(h, 4096, 4)
	defer ps.Close()
	go func() {
		for !expired.Load() {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond) // 並べた要求が、そろって 403 になってから渡す
		h.SetURL(srv.URL + "/new")
	}()
	start := time.Now()
	res := scanWith(ps)
	wantResult(t, res, scan.ResultInfected, "")
	if !expired.Load() {
		t.Fatal("期限切れを起こせていない")
	}
	if d := time.Since(start); d > 1500*time.Millisecond {
		t.Fatalf("待っている全部が新しい URL で続くはず（待ちが長い）: %v", d)
	}
}

// 期限切れで新しい URL が来なければ、url_expired（待ちの上限で）。
func TestParallelFetchExpiredWithoutNewURLIsError(t *testing.T) {
	data := bigTarGz(t, false)
	srv := httptest.NewServer(&rangeServer{data: data, gate: func(*http.Request) int { return http.StatusForbidden }})
	defer srv.Close()
	cfg := parallelCfg()
	cfg.URLWait = 100 * time.Millisecond
	h := scan.NewHTTPSource(context.Background(), srv.URL, int64(len(data)), cfg)
	ps := scan.NewParallelSource(h, 8192, 4)
	defer ps.Close()
	start := time.Now()
	wantResult(t, scanWith(ps), scan.ResultError, scan.ErrURLExpired)
	if time.Since(start) > 3*time.Second {
		t.Fatalf("待ちが長すぎる")
	}
}

// 止まれの合図（ctx）で、並べた要求も止まる。
func TestParallelFetchStopsOnCancel(t *testing.T) {
	data := bigTarGz(t, false)
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-block:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(block)
	ctx, cancel := context.WithCancel(context.Background())
	h := scan.NewHTTPSource(ctx, srv.URL, int64(len(data)), parallelCfg())
	ps := scan.NewParallelSource(h, 8192, 4)
	defer ps.Close()
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	done := make(chan struct{})
	go func() {
		buf := make([]byte, 8192)
		_, err := ps.ReadAt(buf, 0)
		if err == nil {
			t.Error("止められたのに読めた")
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("止まれの合図で止まらない")
	}
}

// 位置・長さのいろいろな読みが、1本ずつのときと同じ中身・同じ終わり方になる。
func TestParallelSourceReadAtMatchesData(t *testing.T) {
	data := noise(300_000, 7)
	srv := httptest.NewServer(&rangeServer{data: data})
	defer srv.Close()
	h := scan.NewHTTPSource(context.Background(), srv.URL, int64(len(data)), parallelCfg())
	ps := scan.NewParallelSource(h, 4096, 4)
	defer ps.Close()
	rnd := rand.New(rand.NewSource(1))
	check := func(off int64, n int) {
		t.Helper()
		buf := make([]byte, n)
		got, err := ps.ReadAt(buf, off)
		wantN := n
		if off+int64(n) > int64(len(data)) {
			wantN = int(int64(len(data)) - off)
		}
		if got != wantN || !bytes.Equal(buf[:got], data[off:off+int64(got)]) {
			t.Fatalf("off=%d n=%d：中身が違う（got %d want %d）", off, n, got, wantN)
		}
		if (wantN < n) != (err == io.EOF) || (wantN == n && err != nil) {
			t.Fatalf("off=%d n=%d：終わり方が違う %v", off, n, err)
		}
	}
	// 先頭から続けて（流し読み）
	for off := int64(0); off < int64(len(data)); off += 20_000 {
		check(off, 20_000)
	}
	// 飛ぶ・戻る・小さい・大きい・終わりをまたぐ
	for i := 0; i < 300; i++ {
		off := int64(rnd.Intn(len(data) + 10))
		if off >= int64(len(data)) {
			if _, err := ps.ReadAt(make([]byte, 5), off); err != io.EOF {
				t.Fatalf("終わりの先は EOF のはず: %v", err)
			}
			continue
		}
		check(off, 1+rnd.Intn(60_000))
	}
}
