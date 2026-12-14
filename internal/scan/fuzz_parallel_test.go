package scan_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imperial-messenger/teratlas/internal/scan"
)

// inProcess は、HTTP の要求を、ネットワークを通さずに、同じプロセスの中の handler に渡す。
type inProcess struct{ h http.Handler }

func (p inProcess) RoundTrip(req *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	p.h.ServeHTTP(rec, req)
	return rec.Result(), nil
}

// FuzzParallelScan は、壊れた zip・tar・gz を、範囲読みを並べて先読みする取り寄せで読んでも、
// メモリー上で読んだときと同じ結果になる（結果・理由・目印・数え）ことを確かめる。
func FuzzParallelScan(f *testing.F) {
	for _, m := range []bool{false, true} {
		for _, d := range retryFormats(f, m) {
			f.Add(d)
			f.Add(d[:len(d)/2])
		}
	}
	for _, mk := range extraFuzzSeeds {
		f.Add(mk(f))
	}
	// ネットワークは使わない（毎回つなぐと、1秒に数千回の実行で接続の番号が尽きる）。同じプロセスの中で Range に答える。
	var cur atomic.Pointer[[]byte]
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d := cur.Load()
		w.Header().Set("ETag", `"fz"`)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(*d))
	})
	rt := inProcess{handler}
	var mu sync.Mutex
	lim := scan.Limits{MaxMembers: 50, MaxExpandedBytes: 1 << 20, MaxMemberBytes: 1 << 16, OverallMs: 5000}
	cfg := scan.Config{Limits: lim, Engine: memEngine{}, ChunkBytes: 512, RangeBytes: 700, ProgressEvery: time.Hour}
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		wd := time.AfterFunc(15*time.Second, func() { panic("全体の時間の上限を過ぎても終わらない入力") })
		defer wd.Stop()
		cur.Store(&data)

		c1 := cfg
		c1.Source = newMem(data)
		want := scan.Run(context.Background(), c1)

		fc := fastFetch()
		fc.Parallel = 4
		h := scan.NewHTTPSource(context.Background(), "http://fuzz.invalid/obj", int64(len(data)), fc)
		scan.SetTransport(h, rt)
		ps := scan.NewParallelSource(h, 200, 4)
		defer ps.Close()
		c2 := cfg
		c2.Source = scan.NewCachedSource(ps, 256, 4)
		got := scan.Run(context.Background(), c2)

		if want.ErrorKind == scan.ErrInternal || got.ErrorKind == scan.ErrInternal {
			t.Fatalf("想定外の失敗（パニック）")
		}
		sameResult(t, "ファジング", want, got)
	})
}
