package fixture_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imperial-messenger/teratlas/internal/clamd"
	"github.com/imperial-messenger/teratlas/internal/fixture"
	"github.com/imperial-messenger/teratlas/internal/scan"
	"github.com/imperial-messenger/teratlas/internal/testutil"
)

func runScan(t *testing.T, src scan.Source, requests func() int64) scan.Result {
	t.Helper()
	f := testutil.StartFakeClamd(t)
	return scan.Run(context.Background(), scan.Config{
		Source:     src,
		Engine:     clamd.New(f.Socket(), clamd.Options{ChunkBytes: 4096}),
		ChunkBytes: 4096,
		RangeBytes: 64 << 10,
		Requests:   requests,
	})
}

// TerAtlas が、まねの入れ物を最後まで読む：目印が無ければ clean・あれば infected。
func TestTerAtlasReadsFixtureImages(t *testing.T) {
	for _, format := range []string{"tar", "zip"} {
		for _, marker := range []int64{-1, 0, 3} {
			spec := fixture.Spec{Format: format, Members: 4, MemberSize: 100_000, Fill: "random", MarkerMember: marker, MarkerAt: 100_000 - int64(len(fixture.DefaultMarker))}
			img := mustNew(t, spec)
			res := runScan(t, img, nil)
			if marker < 0 {
				if res.Result != scan.ResultClean || res.Stats.Members != 4 || res.Stats.ExpandedBytes != 400_000 {
					t.Fatalf("%s 目印なし: %+v", format, res)
				}
				if res.ScannedBytes == nil || *res.ScannedBytes != img.Size() {
					t.Fatalf("%s：入れ物の大きさ分を読んだことになっていない", format)
				}
			} else if res.Result != scan.ResultInfected {
				t.Fatalf("%s marker=%d：目印を見つけない: %+v", format, marker, res)
			}
		}
	}
}

// 圧縮した形（emit で作る）も、TerAtlas が読める。
func TestTerAtlasReadsEmittedCompressedImages(t *testing.T) {
	for _, format := range []string{"targz", "zipdeflate"} {
		for _, fill := range []string{"random", "zero"} {
			for _, marker := range []int64{-1, 2} {
				spec := fixture.Spec{Format: format, Members: 3, MemberSize: 200_000, Fill: fill, MarkerMember: marker, MarkerAt: 200_000 - int64(len(fixture.DefaultMarker))}
				var sb strings.Builder
				if err := fixture.Emit(&sb, spec, 1); err != nil {
					t.Fatal(err)
				}
				res := runScan(t, memSrc([]byte(sb.String())), nil)
				if marker < 0 && (res.Result != scan.ResultClean || res.Stats.Members != 3 || res.Stats.ExpandedBytes != 600_000) {
					t.Fatalf("%s/%s 目印なし: %+v", format, fill, res)
				}
				if marker >= 0 && res.Result != scan.ResultInfected {
					t.Fatalf("%s/%s：目印を見つけない: %+v", format, fill, res)
				}
			}
		}
	}
}

type memSrc []byte

func (m memSrc) Size() int64 { return int64(len(m)) }
func (m memSrc) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(m)) {
		return 0, io.EOF
	}
	n := copy(p, m[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func startServer(t *testing.T, img fixture.Image, o fixture.ServerOptions) (*fixture.Server, *httptest.Server) {
	t.Helper()
	o.Image = img
	srv := fixture.NewServer(o)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	srv.Base = ts.URL
	return srv, ts
}

func fastFetch() scan.FetchConfig {
	return scan.FetchConfig{Retries: 5, Backoff: []time.Duration{time.Millisecond}, URLWait: 10 * time.Second, AttemptTimeout: 10 * time.Second}
}

// Range の返事が正しい（206・範囲・全体の大きさ・版の印）。
func TestServerRangeReply(t *testing.T) {
	img := mustNew(t, fixture.Spec{Format: "tar", Members: 3, MemberSize: 5000, MarkerMember: -1})
	srv, _ := startServer(t, img, fixture.ServerOptions{})
	all := readAll(t, img)
	for _, c := range []struct {
		rng  string
		a, b int64
	}{
		{"bytes=0-0", 0, 0}, {"bytes=10-1033", 10, 1033}, {"bytes=100-", 100, img.Size() - 1},
		{"bytes=" + itoa(img.Size()-5) + "-" + itoa(img.Size()+99), img.Size() - 5, img.Size() - 1},
	} {
		req, _ := http.NewRequest("GET", srv.URL(1), nil)
		req.Header.Set("Range", c.rng)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 206 || resp.Header.Get("Content-Range") != "bytes "+itoa(c.a)+"-"+itoa(c.b)+"/"+itoa(img.Size()) ||
			resp.Header.Get("ETag") == "" || string(body) != string(all[c.a:c.b+1]) {
			t.Fatalf("%s：返事が違う: %d %q 長さ %d", c.rng, resp.StatusCode, resp.Header.Get("Content-Range"), len(body))
		}
	}
	for _, rng := range []string{"bytes=" + itoa(img.Size()) + "-", "bytes=5-2", "items=0-1", "bytes=-5"} {
		req, _ := http.NewRequest("GET", srv.URL(1), nil)
		req.Header.Set("Range", rng)
		resp, _ := http.DefaultClient.Do(req)
		resp.Body.Close()
		if resp.StatusCode != 416 {
			t.Fatalf("%s：416 でない: %d", rng, resp.StatusCode)
		}
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func httpRun(t *testing.T, srv *fixture.Server, img fixture.Image, after func(src *scan.HTTPSource)) (scan.Result, *scan.HTTPSource) {
	t.Helper()
	src := scan.NewHTTPSource(context.Background(), srv.URL(1), img.Size(), fastFetch())
	if after != nil {
		go after(src)
	}
	// 要求の数を増やすため、覚え（CachedSource）は付けず、64KiB ごとの流し読みをそのまま出す。
	return runScan(t, src, src.Requests), src
}

// 途中で切る・503 を返す・遅れがある、どれでも、結果は同じ（切れた位置から続ける）。
func TestTerAtlasThroughServerCutsErrorsAndDelay(t *testing.T) {
	img := mustNew(t, fixture.Spec{Format: "tar", Members: 5, MemberSize: 300_000, MarkerMember: 4, MarkerAt: 300_000 - int64(len(fixture.DefaultMarker))})
	for name, o := range map[string]fixture.ServerOptions{
		"plain":  {},
		"cut":    {CutEvery: 3},
		"5xx":    {ErrorEvery: 4},
		"delay":  {Delay: 2 * time.Millisecond},
		"cut+5x": {CutEvery: 5, ErrorEvery: 7},
	} {
		srv, _ := startServer(t, img, o)
		res, src := httpRun(t, srv, img, nil)
		if res.Result != scan.ResultInfected {
			t.Fatalf("%s：目印を見つけない: %+v", name, res)
		}
		st := srv.Stats()
		if src.Requests() == 0 || st.Ranges == 0 {
			t.Fatalf("%s：要求が数えられていない", name)
		}
		if o.CutEvery > 0 && st.Cuts == 0 || o.ErrorEvery > 0 && st.Errors5xx == 0 {
			t.Fatalf("%s：切る・503 が1回も起きていない: %+v", name, st)
		}
	}
}

// 期限が来ると 403 になり、新しい URL を渡すと続く。渡さなければ error（url_expired）。
func TestTerAtlasThroughServerExpiry(t *testing.T) {
	img := mustNew(t, fixture.Spec{Format: "tar", Members: 40, MemberSize: 200_000, MarkerMember: -1})
	srv, _ := startServer(t, img, fixture.ServerOptions{ExpireAfter: 150 * time.Millisecond, Delay: 3 * time.Millisecond})
	var renewed atomic.Int64
	stop := make(chan struct{})
	defer close(stop)
	res, _ := httpRun(t, srv, img, func(src *scan.HTTPSource) {
		// 403 が増えるたびに、新しい URL（そのときは期限内）を TerAtlas の入口に渡す。
		var seen int64
		for {
			select {
			case <-stop:
				return
			case <-time.After(2 * time.Millisecond):
			}
			if f := srv.Stats().Forbidden; f > seen {
				seen = f
				resp, err := http.Get(srv.Base + "/renew")
				if err != nil {
					return
				}
				b, _ := io.ReadAll(resp.Body)
				resp.Body.Close()
				s := string(b)
				src.SetURL(s[strings.Index(s, "http"):strings.LastIndex(s, `"`)])
				renewed.Add(1)
			}
		}
	})
	if renewed.Load() == 0 || srv.Stats().Forbidden == 0 {
		t.Fatalf("403 も新しい URL も起きていない: %+v", srv.Stats())
	}
	if res.Result != scan.ResultClean || res.Stats.Members != 40 {
		t.Fatalf("新しい URL で続けて最後まで読めていない: %+v", res)
	}

	// 渡さない：待ちの上限を短くして、url_expired になる。
	srv2, _ := startServer(t, img, fixture.ServerOptions{ExpireAfter: 50 * time.Millisecond, Delay: 3 * time.Millisecond})
	cfg := fastFetch()
	cfg.URLWait = 100 * time.Millisecond
	src := scan.NewHTTPSource(context.Background(), srv2.URL(1), img.Size(), cfg)
	res2 := runScan(t, src, src.Requests)
	if res2.Result != scan.ResultError || res2.ErrorKind != scan.ErrURLExpired {
		t.Fatalf("新しい URL が来ないのに error(url_expired) でない: %+v", res2)
	}
}

// 4GB を超える入れ物（位置・大きさ）を、TerAtlas がディスクに置かずに最後まで読む。時間がかかるので、
// TERATLAS_FIXTURE_BIG=1 のときだけ流す。
func TestTerAtlasReadsBeyond4GB(t *testing.T) {
	if os.Getenv("TERATLAS_FIXTURE_BIG") != "1" {
		t.Skip("TERATLAS_FIXTURE_BIG=1 のときだけ流す")
	}
	for _, spec := range []fixture.Spec{
		{Format: "zip", Members: 5, MemberSize: 1_100_000_000, MarkerMember: 4, MarkerAt: 1_100_000_000 - int64(len(fixture.DefaultMarker))},
		{Format: "tar", Members: 5, MemberSize: 1_100_000_000, MarkerMember: -1},
	} {
		img := mustNew(t, spec)
		start := time.Now()
		res := runScan(t, img, nil)
		t.Logf("%s %d バイト：%v・%+v", spec.Format, img.Size(), time.Since(start).Round(time.Millisecond), res)
		if spec.MarkerMember >= 0 && res.Result != scan.ResultInfected {
			t.Fatalf("%s：目印を見つけない: %+v", spec.Format, res)
		}
		if spec.MarkerMember < 0 && (res.Result != scan.ResultClean || res.Stats.Members != spec.Members) {
			t.Fatalf("%s：clean にならない: %+v", spec.Format, res)
		}
	}
}

// 知らない URL は 403。
func TestServerRefusesUnknownURL(t *testing.T) {
	img := mustNew(t, fixture.Spec{Format: "zip", Members: 1, MemberSize: 10, MarkerMember: -1})
	srv, _ := startServer(t, img, fixture.ServerOptions{})
	resp, err := http.Get(srv.Base + "/img/99")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 403 {
		t.Fatalf("知らない URL が 403 でない: %d", resp.StatusCode)
	}
}
