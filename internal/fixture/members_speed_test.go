package fixture_test

import (
	"context"
	"testing"
	"time"

	"github.com/imperial-messenger/teratlas/internal/clamd"
	"github.com/imperial-messenger/teratlas/internal/fixture"
	"github.com/imperial-messenger/teratlas/internal/scan"
	"github.com/imperial-messenger/teratlas/internal/testutil"
)

// 中身が1個・2個・10個の無圧縮 zip を、同じ全体の大きさ・同じ擬似の回線の上限で読んで、かかった時間を比べる。
//
// 🚨 これは擬似の条件の上の数字で、実際の速さではない。
//   - 擬似の回線：全部の接続を合わせて 1 秒に 20MiB まで（並べても合計は増えない）。
//   - 全体 40MiB（先読みの窓は全体の約 5%）に縮めている。
//   - 擬似の clamd は、流れを受け終えてから、受けた大きさに比例して待って答える（ScanPerMiB）。
//     本物の clamd が、流れを受け終えてから調べる動きの模擬（その間、読み手は答えを待つ）。本物の調べる速さは、ここでは分からない。
const (
	speedTotal     = 40 << 20
	speedBandwidth = 20 << 20
	speedChunk     = 256 << 10
	speedParallel  = 8
	speedRange     = 1 << 20
	speedBlock     = 64 << 10
)

type speedRun struct {
	took time.Duration
	res  scan.Result
}

// runSpeed は、実際の動き（internal/job）と同じ組み立て（HTTPSource → ParallelSource → CachedSource → scan.Run）で、1回読む。
func runSpeed(t *testing.T, members int64, scanPerMiB time.Duration, parallel int, chunk int64) speedRun {
	t.Helper()
	img := mustNew(t, fixture.Spec{Format: "zip", Members: members, MemberSize: speedTotal / members, Fill: "zero", MarkerMember: -1})
	srv, _ := startServer(t, img, fixture.ServerOptions{BytesPerSec: speedBandwidth})
	clam := testutil.StartFakeClamd(t)
	clam.ScanPerMiB = scanPerMiB

	ctx := context.Background()
	fc := fastFetch()
	fc.Parallel, fc.ChunkBytes = parallel, chunk
	h := scan.NewHTTPSource(ctx, srv.URL(1), img.Size(), fc)
	var base scan.Source = h
	if parallel > 1 {
		ps := scan.NewParallelSource(h, chunk, parallel)
		t.Cleanup(ps.Close)
		base = ps
	}
	src := scan.NewCachedSource(base, speedBlock, 8)

	start := time.Now()
	res := scan.Run(ctx, scan.Config{
		Source:     src,
		Engine:     clamd.New(clam.Socket(), clamd.Options{ChunkBytes: 16 << 10}),
		ChunkBytes: 16 << 10,
		RangeBytes: speedRange,
		Requests:   h.Requests,
	})
	return speedRun{took: time.Since(start), res: res}
}

// 中身の数が増えても、取り寄せだけの速さ（clamd を待たせない）は落ちない。境目で先読みを捨てて読み直す、などの損が無いことの確かめ。
func TestMembersSpeedFetchOnly(t *testing.T) {
	if testing.Short() {
		t.Skip("時間がかかる（擬似の回線で数秒）")
	}
	ideal := time.Duration(float64(speedTotal) / float64(speedBandwidth) * float64(time.Second))
	var took [3]time.Duration
	for i, n := range []int64{1, 2, 10} {
		r := runSpeed(t, n, 0, speedParallel, speedChunk)
		if r.res.Result != scan.ResultClean || r.res.Stats.Members != n {
			t.Fatalf("中身 %d 個：clean にならない: %+v", n, r.res)
		}
		took[i] = r.took
		t.Logf("中身 %2d 個（clamd を待たせない）：%v（回線だけなら %v・%.2f 倍）・要求 %d 回", n, r.took.Round(time.Millisecond), ideal, float64(r.took)/float64(ideal), r.res.Stats.Requests)
	}
	// 擬似の回線の上限は変わらないので、中身が10個でも1個の 1.3 倍までに収まる（見立ての余裕。実際の数字ではない）。
	if took[2] > took[0]*13/10+100*time.Millisecond {
		t.Fatalf("中身が増えると遅くなる：1個 %v・2個 %v・10個 %v", took[0], took[1], took[2])
	}
}

// 流れを受け終えてから clamd が調べる（その間、読み手は答えを待つ）ときの、中身の数ごとの時間。数字を残す（比べる）ための試験。
func TestMembersSpeedWithScanWait(t *testing.T) {
	if testing.Short() {
		t.Skip("時間がかかる（擬似の回線で数秒）")
	}
	for _, perMiB := range []time.Duration{4 * time.Millisecond, 20 * time.Millisecond} {
		var took [3]time.Duration
		for i, n := range []int64{1, 2, 10} {
			r := runSpeed(t, n, perMiB, speedParallel, speedChunk)
			if r.res.Result != scan.ResultClean || r.res.Stats.Members != n {
				t.Fatalf("中身 %d 個：clean にならない: %+v", n, r.res)
			}
			took[i] = r.took
		}
		t.Logf("clamd が 1MiB ごとに %v 調べる（全体 %d MiB なら調べだけで %v）：1個 %v・2個 %v・10個 %v",
			perMiB, speedTotal>>20, perMiB*(speedTotal>>20),
			took[0].Round(time.Millisecond), took[1].Round(time.Millisecond), took[2].Round(time.Millisecond))
	}
}
