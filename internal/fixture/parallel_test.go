package fixture_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imperial-messenger/teratlas/internal/fixture"
	"github.com/imperial-messenger/teratlas/internal/scan"
)

// httpRunPar は、httpRun と同じ流し方（64KiB ごとの流し読み）を、範囲読みを parallel 本並べた取り寄せで行う。
// parallel が 1 以下なら、1本ずつ。
func httpRunPar(t *testing.T, srv *fixtureServer, img fixture.Image, cfg scan.FetchConfig, parallel int, after func(src *scan.HTTPSource)) (scan.Result, *scan.HTTPSource) {
	t.Helper()
	cfg.Parallel = parallel
	h := scan.NewHTTPSource(context.Background(), srv.URL(1), img.Size(), cfg)
	var src scan.Source = h
	if parallel > 1 {
		ps := scan.NewParallelSource(h, 64<<10, parallel)
		t.Cleanup(ps.Close)
		src = ps
	}
	if after != nil {
		go after(h)
	}
	return runScan(t, src, h.Requests), h
}

type fixtureServer = fixture.Server

// bytesImage は、手元の中身を、擬似の R2 で返せる Image にする。
type bytesImage []byte

func (b bytesImage) Size() int64        { return int64(len(b)) }
func (b bytesImage) Info() fixture.Info { return fixture.Info{} }
func (b bytesImage) ReadAt(p []byte, off int64) (int, error) {
	return memSrc(b).ReadAt(p, off)
}

func sameOutcome(t *testing.T, name string, a, b scan.Result) {
	t.Helper()
	if a.Result != b.Result || a.Detection != b.Detection || a.Reason != b.Reason || a.ErrorKind != b.ErrorKind ||
		a.Stats.Members != b.Stats.Members || a.Stats.ExpandedBytes != b.Stats.ExpandedBytes || a.Stats.Depth != b.Stats.Depth ||
		(a.ScannedBytes == nil) != (b.ScannedBytes == nil) || (a.ScannedBytes != nil && *a.ScannedBytes != *b.ScannedBytes) {
		t.Fatalf("%s：並べると結果が変わった\n  1本ずつ: %+v\n  並べた : %+v", name, a, b)
	}
}

// 遅れのある擬似の R2 で、並べると速い。結果は変わらない。
func TestParallelFetchFasterThroughDelayedServer(t *testing.T) {
	for _, tc := range []struct {
		format string
		delay  time.Duration
	}{{"tar", 5 * time.Millisecond}, {"tar", 20 * time.Millisecond}, {"zip", 20 * time.Millisecond}} {
		img := mustNew(t, fixture.Spec{Format: tc.format, Members: 6, MemberSize: 700_000, MarkerMember: 5, MarkerAt: 700_000 - int64(len(fixture.DefaultMarker))})
		var took [2]time.Duration
		var res [2]scan.Result
		for i, par := range []int{1, 8} {
			srv, _ := startServer(t, img, fixture.ServerOptions{Delay: tc.delay})
			start := time.Now()
			res[i], _ = httpRunPar(t, srv, img, fastFetch(), par, nil)
			took[i] = time.Since(start)
		}
		t.Logf("%s・遅れ %v・約 %d KiB：1本ずつ %v・8本並べ %v（%.1f 倍速い）", tc.format, tc.delay, img.Size()>>10,
			took[0].Round(time.Millisecond), took[1].Round(time.Millisecond), float64(took[0])/float64(took[1]))
		if res[0].Result != scan.ResultInfected {
			t.Fatalf("目印を見つけない（1本ずつ）: %+v", res[0])
		}
		sameOutcome(t, tc.format, res[0], res[1])
		if took[1]*2 > took[0] {
			t.Fatalf("%s・遅れ %v：並べても速くならない（1本ずつ %v・並べ %v）", tc.format, tc.delay, took[0], took[1])
		}
	}
}

// 切る・503・遅れ・目印の位置・壊れた入れ物、どれでも、並べたときの結果は1本ずつのときと同じ。
func TestParallelFetchSameOutcomeThroughServerCutsErrorsAndDelay(t *testing.T) {
	for _, marker := range []int64{-1, 0, 2, 4} {
		img := mustNew(t, fixture.Spec{Format: "tar", Members: 5, MemberSize: 300_000, MarkerMember: marker, MarkerAt: 300_000 - int64(len(fixture.DefaultMarker))})
		for name, o := range map[string]fixture.ServerOptions{
			"plain":  {},
			"cut":    {CutEvery: 3},
			"5xx":    {ErrorEvery: 4},
			"delay":  {Delay: 2 * time.Millisecond},
			"cut+5x": {CutEvery: 5, ErrorEvery: 7},
		} {
			srvA, _ := startServer(t, img, o)
			a, _ := httpRunPar(t, srvA, img, fastFetch(), 1, nil)
			srvB, _ := startServer(t, img, o)
			b, hb := httpRunPar(t, srvB, img, fastFetch(), 6, nil)
			sameOutcome(t, name, a, b)
			if marker >= 0 && b.Result != scan.ResultInfected {
				t.Fatalf("%s marker=%d：目印を見つけない: %+v", name, marker, b)
			}
			if marker < 0 && (b.Result != scan.ResultClean || b.Stats.Members != 5) {
				t.Fatalf("%s：clean にならない: %+v", name, b)
			}
			st := srvB.Stats()
			if hb.Requests() == 0 || st.Ranges == 0 {
				t.Fatalf("%s：要求が数えられていない", name)
			}
			if o.CutEvery > 0 && st.Cuts == 0 || o.ErrorEvery > 0 && st.Errors5xx == 0 {
				t.Fatalf("%s：切る・503 が1回も起きていない: %+v", name, st)
			}
		}
	}
	// 壊れた入れ物（途中で終わる）は、並べても「調べきれず」「error」のまま、clean にならない。
	img := mustNew(t, fixture.Spec{Format: "zip", Members: 4, MemberSize: 200_000, MarkerMember: -1})
	all := readAll(t, img)
	for _, cut := range []int{len(all) / 3, len(all) / 2, len(all) - 100} {
		a := runScan(t, memSrc(all[:cut]), nil)
		b := runParallelOn(t, all[:cut])
		sameOutcome(t, "壊れた zip", a, b)
		if b.Result == scan.ResultClean {
			t.Fatalf("壊れた zip が clean になった: %+v", b)
		}
	}
}

// runParallelOn は、手元の中身を、遅れのない擬似の R2 経由で、並べて読む。
func runParallelOn(t *testing.T, data []byte) scan.Result {
	t.Helper()
	img := bytesImage(data)
	srv, _ := startServer(t, img, fixture.ServerOptions{})
	res, _ := httpRunPar(t, srv, img, fastFetch(), 6, nil)
	return res
}

// 期限が来ると、並べた要求がそろって 403 になる。新しい URL を渡せば全部が続き、渡さなければ error（url_expired）。
func TestParallelFetchThroughServerExpiry(t *testing.T) {
	img := mustNew(t, fixture.Spec{Format: "tar", Members: 40, MemberSize: 200_000, MarkerMember: -1})
	srv, _ := startServer(t, img, fixture.ServerOptions{ExpireAfter: 60 * time.Millisecond, Delay: 8 * time.Millisecond})
	var renewed atomic.Int64
	stop := make(chan struct{})
	defer close(stop)
	res, _ := httpRunPar(t, srv, img, fastFetch(), 6, func(src *scan.HTTPSource) {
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

	srv2, _ := startServer(t, img, fixture.ServerOptions{ExpireAfter: 30 * time.Millisecond, Delay: 8 * time.Millisecond})
	cfg := fastFetch()
	cfg.URLWait = 100 * time.Millisecond
	res2, _ := httpRunPar(t, srv2, img, cfg, 6, nil)
	if res2.Result != scan.ResultError || res2.ErrorKind != scan.ErrURLExpired {
		t.Fatalf("新しい URL が来ないのに error(url_expired) でない: %+v", res2)
	}
}
