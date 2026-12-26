package scan_test

import (
	"bytes"
	"context"
	"encoding/json"
	"math/rand"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imperial-messenger/teratlas/internal/clamd"
	"github.com/imperial-messenger/teratlas/internal/scan"
	"github.com/imperial-messenger/teratlas/internal/testutil"
)

// ---- 外した数（omitted）／流す前に外す／早めにやめる ----

// countSource は、読んだバイトを数え、読みごとの遅れ（delayFor が返す）を入れる Source。
type countSource struct {
	r        *bytes.Reader
	read     atomic.Int64
	reads    atomic.Int64
	delayFor func(n int64) time.Duration // n は何回目の読みか（1 から）
}

func (c *countSource) Size() int64 { return c.r.Size() }
func (c *countSource) ReadAt(p []byte, off int64) (int, error) {
	n := c.reads.Add(1)
	if c.delayFor != nil {
		time.Sleep(c.delayFor(n))
	}
	got, err := c.r.ReadAt(p, off)
	c.read.Add(int64(got))
	return got, err
}

// sameExceptExpanded は、結果・理由・検査した中身の数が同じで、展開後の合計だけは、流す前に外した方が小さい
// （外した中身は合計に数えない）ことを確かめる。
func sameExceptExpanded(t *testing.T, early, late scan.Result, what string) {
	t.Helper()
	if early.Result != late.Result || early.Detection != late.Detection || early.Reason != late.Reason || early.ErrorKind != late.ErrorKind ||
		early.Stats.Members != late.Stats.Members {
		t.Fatalf("%s：流す前に外した結果が違う: %+v / %+v", what, early, late)
	}
	if early.Stats.ExpandedBytes >= late.Stats.ExpandedBytes {
		t.Fatalf("%s：外した中身が合計に数えられている: %d / %d", what, early.Stats.ExpandedBytes, late.Stats.ExpandedBytes)
	}
}

type cfgOpts struct {
	limits scan.Limits
	chunk  int
	rng    int64
	early  bool
	giveUp *scan.GiveUp
}

func runCfg(t *testing.T, f *testutil.FakeClamd, src scan.Source, o cfgOpts) scan.Result {
	t.Helper()
	return scan.Run(context.Background(), scan.Config{
		Source:            src,
		Limits:            o.limits,
		Engine:            clamd.New(f.Socket(), clamd.Options{ChunkBytes: o.chunk}),
		ChunkBytes:        o.chunk,
		RangeBytes:        o.rng,
		OmitOversizeEarly: o.early,
		GiveUp:            o.giveUp,
	})
}

func runCount(t *testing.T, data []byte, o cfgOpts) (scan.Result, *testutil.FakeClamd) {
	t.Helper()
	f := testutil.StartFakeClamd(t)
	return runCfg(t, f, newMem(data), o), f
}

func wantOmitted(t *testing.T, got scan.Result, n int64, other bool, what string) {
	t.Helper()
	if got.Result != scan.ResultSkipped || got.Omitted == nil || got.Omitted.Oversize != n || got.Omitted.Other != other {
		t.Fatalf("%s：外した数が違う: result=%q reason=%q omitted=%+v（期待 oversize=%d other=%v）", what, got.Result, got.Reason, got.Omitted, n, other)
	}
}

// 入れ物ごとに、2GB 相当（ここでは 2500 バイト）を超えた中身の数が数えられる。
func TestOmittedCountsEachFormat(t *testing.T) {
	ents := []ent{{"small", fill(1000), false}, {"big1", fill(5000), false}, {"big2", fill(6000), false}}
	storedEnts := []ent{{"small", fill(1000), true}, {"big1", fill(5000), true}, {"big2", fill(6000), true}}
	cases := map[string][]byte{
		"zip":               makeZip(t, ents),
		"zip（無圧縮）":          makeZip(t, storedEnts),
		"tar":               makeTar(t, ents),
		"tar.gz":            makeGz(t, makeTar(t, ents)),
		"zip の中の zip":       makeZip(t, []ent{{"in.zip", makeZip(t, ents), false}}),
		"tar の中の zip":       makeTar(t, []ent{{"in.zip", makeZip(t, ents), false}}),
		"tar.gz の中の tar.gz": makeGz(t, makeTar(t, []ent{{"in.tgz", makeGz(t, makeTar(t, ents)), false}})),
		"tar（長い名前）":         makeTarExt(t, ents, false),
	}
	for name, data := range cases {
		for _, early := range []bool{false, true} {
			res, _ := runCount(t, data, cfgOpts{limits: scan.Limits{MaxMemberBytes: 2500, MaxDepth: 2}, chunk: 1000, early: early})
			wantOmitted(t, res, 2, false, name)
			if res.Reason != scan.ReasonOversize {
				t.Fatalf("%s：reason は今までと同じ oversize のまま: %q", name, res.Reason)
			}
		}
	}
	// gz（1 本）：流しながら数える。
	gz := makeGz(t, fill(5000))
	res, _ := runCount(t, gz, cfgOpts{limits: scan.Limits{MaxMemberBytes: 2500}, chunk: 1000})
	wantOmitted(t, res, 1, false, "gz")
	// 1 本のファイル。
	res, _ = runCount(t, fill(5000), cfgOpts{limits: scan.Limits{MaxMemberBytes: 2500}, chunk: 1000})
	wantOmitted(t, res, 1, false, "1本のファイル")
}

// 数 0 のとき omitted は出ない（JSON にも）。
func TestOmittedAbsentWhenZero(t *testing.T) {
	res, _ := runCount(t, makeZip(t, []ent{{"a", fill(100), false}}), cfgOpts{chunk: 1000})
	if res.Result != scan.ResultClean || res.Omitted != nil {
		t.Fatalf("%+v", res)
	}
	b, _ := json.Marshal(res)
	if bytes.Contains(b, []byte("omitted")) {
		t.Fatalf("数 0 なのに omitted が出た: %s", b)
	}
	// ほかの理由だけ（外した数 0）でも出ない。
	gap := insertGap(makeZip(t, []ent{{"a", fill(100), false}, {"b", fill(100), false}}), 10)
	res, _ = runCount(t, gap, cfgOpts{chunk: 1000})
	if res.Result != scan.ResultSkipped || res.Reason != scan.ReasonUnscannedGap || res.Omitted != nil {
		t.Fatalf("%+v", res)
	}
	// 数が 1 以上のとき、JSON の形。
	res, _ = runCount(t, makeZip(t, []ent{{"a", fill(5000), false}}), cfgOpts{limits: scan.Limits{MaxMemberBytes: 2500}, chunk: 1000})
	b, _ = json.Marshal(res)
	if !bytes.Contains(b, []byte(`"omitted":{"oversize":1,"other":false}`)) {
		t.Fatalf("%s", b)
	}
}

// ほかの理由が重なったとき：other が true・reason は優先の高いほかの理由。
func TestOmittedOtherReasons(t *testing.T) {
	zip := insertGap(makeZip(t, []ent{{"a", fill(100), false}, {"b", fill(5000), false}, {"c", fill(100), false}}), 10)
	for _, early := range []bool{false, true} {
		res, _ := runCount(t, zip, cfgOpts{limits: scan.Limits{MaxMemberBytes: 2500}, chunk: 1000, early: early})
		wantOmitted(t, res, 1, true, "歯抜け＋大きい")
		if res.Reason != scan.ReasonUnscannedGap {
			t.Fatalf("reason は外した数以外の理由: %q", res.Reason)
		}
	}
	// 全体を止める理由（展開後の合計）。
	res, _ := runCount(t, makeZip(t, []ent{{"a", fill(5000), false}, {"b", fill(2000), false}, {"c", fill(2000), false}}),
		cfgOpts{limits: scan.Limits{MaxMemberBytes: 2500, MaxExpandedBytes: 3000}, chunk: 1000})
	wantOmitted(t, res, 1, true, "合計超え＋大きい")
	if res.Reason != scan.ReasonTooBigTotal {
		t.Fatalf("reason: %q", res.Reason)
	}
}

// ウイルスがあれば infected が優先で、omitted は付けない。
func TestOmittedNotOnInfected(t *testing.T) {
	zip := makeZip(t, []ent{{"a", fill(5000), false}, {"b", withMarker(10, 10), false}})
	res, _ := runCount(t, zip, cfgOpts{limits: scan.Limits{MaxMemberBytes: 2500}, chunk: 1000})
	if res.Result != scan.ResultInfected || res.Omitted != nil {
		t.Fatalf("%+v", res)
	}
}

// 中身のやり直しで、外した数を二重に数えない。
func TestOmittedNotDoubleCountedOnRetry(t *testing.T) {
	lim := scan.Limits{MaxMemberBytes: 2600}
	for name, data := range retryFormats(t, false) {
		f := testutil.StartFakeClamd(t)
		base := runCfg(t, f, newMem(data), cfgOpts{limits: lim, chunk: 1000})
		for _, die := range [][]int64{{2}, {3}, {2, 3}, {4}} {
			f2 := testutil.StartFakeClamd(t)
			f2.DieOn(false, die...)
			got := runCfg(t, f2, newMem(data), cfgOpts{limits: lim, chunk: 1000})
			sameOutcome(t, got, base, name)
			if (got.Omitted == nil) != (base.Omitted == nil) || (got.Omitted != nil && *got.Omitted != *base.Omitted) {
				t.Fatalf("%s（止まり方 %v）：外した数が、やり直しで変わった: %+v（期待 %+v）", name, die, got.Omitted, base.Omitted)
			}
		}
		if base.Omitted == nil || base.Omitted.Oversize < 1 {
			t.Fatalf("%s：外した数が無い: %+v", name, base)
		}
	}
}

// 流す前に外しても、流しながら外しても、結果（外した数・検査した中身）が同じ。検査エンジンへ流すバイトは減る。
func TestOmitEarlySameOutcome(t *testing.T) {
	ents := []ent{{"a", fill(900), false}, {"big", fill(8000), false}, {"b", withMarker(100, 100), false}}
	entsClean := []ent{{"a", fill(900), false}, {"big", fill(8000), false}, {"b", fill(300), false}}
	for _, mk := range []struct {
		name string
		make func(e []ent) []byte
	}{
		{"zip", func(e []ent) []byte { return makeZip(t, e) }},
		{"tar", func(e []ent) []byte { return makeTar(t, e) }},
		{"tar.gz", func(e []ent) []byte { return makeGz(t, makeTar(t, e)) }},
	} {
		for i, es := range [][]ent{ents, entsClean} {
			data := mk.make(es)
			lim := scan.Limits{MaxMemberBytes: 2500}
			late, _ := runCount(t, data, cfgOpts{limits: lim, chunk: 1000})
			early, _ := runCount(t, data, cfgOpts{limits: lim, chunk: 1000, early: true})
			sameExceptExpanded(t, early, late, mk.name)
			if (early.Omitted == nil) != (late.Omitted == nil) || (early.Omitted != nil && *early.Omitted != *late.Omitted) {
				t.Fatalf("%s：外した数が違う: %+v / %+v", mk.name, early.Omitted, late.Omitted)
			}
			if early.Reason == scan.ReasonUnscannedGap || early.Reason == scan.ReasonUnreadable {
				t.Fatalf("%s：飛ばしを歯抜け・読めないと誤って判定した: %q", mk.name, early.Reason)
			}
			if i == 0 && early.Result != scan.ResultInfected {
				t.Fatalf("%s：外した中身の後ろの目印を見つけられない: %+v", mk.name, early)
			}
		}
	}
}

// 頼まなければ、今までどおり流しながら外す（流す前には外さない）。
func TestOmitEarlyOffStreamsFirst(t *testing.T) {
	data := makeZip(t, []ent{{"big", fill(8000), false}})
	res, _ := runCount(t, data, cfgOpts{limits: scan.Limits{MaxMemberBytes: 2500}, chunk: 1000})
	if res.Stats.ExpandedBytes == 0 {
		t.Fatal("頼んでいないのに、流す前に外している")
	}
}

// zip の飛ばしは、その中身のバイトを取り寄せない。
func TestOmitEarlyZipDoesNotFetchSkippedBytes(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	bigData := make([]byte, 400_000)
	rnd.Read(bigData) // 圧縮しても小さくならない
	data := makeZip(t, []ent{{"a", fill(500), false}, {"big", bigData, true}, {"b", fill(500), false}})
	lim := scan.Limits{MaxMemberBytes: 100_000}
	f := testutil.StartFakeClamd(t)
	srcLate := &countSource{r: bytes.NewReader(data)}
	late := runCfg(t, f, srcLate, cfgOpts{limits: lim, chunk: 1 << 16, rng: 4096})
	srcEarly := &countSource{r: bytes.NewReader(data)}
	early := runCfg(t, f, srcEarly, cfgOpts{limits: lim, chunk: 1 << 16, rng: 4096, early: true})
	sameExceptExpanded(t, early, late, "zip の飛ばし")
	wantOmitted(t, early, 1, false, "zip の飛ばし")
	if srcLate.read.Load() < int64(len(bigData)) {
		t.Fatalf("比べる側が、中身を読んでいない: %d", srcLate.read.Load())
	}
	if got := srcEarly.read.Load(); got > int64(len(data))/4 {
		t.Fatalf("飛ばした中身のバイトを取り寄せている: %d / %d", got, len(data))
	}
}

// ---- 早めにやめる ----

// slowStart は、最初の n 回の読みだけ d ずつ遅い（そのあとは速い）。
func slowStart(n int64, d time.Duration) func(int64) time.Duration {
	return func(i int64) time.Duration {
		if i <= n {
			return d
		}
		return 0
	}
}

func giveUpRun(t *testing.T, gu *scan.GiveUp, delayFor func(int64) time.Duration) scan.Result {
	t.Helper()
	f := testutil.StartFakeClamd(t)
	src := &countSource{r: bytes.NewReader(fill(200_000)), delayFor: delayFor}
	// 全体の時間は 1 秒。見張りの間隔は NoProgressMs/4。
	return runCfg(t, f, src, cfgOpts{limits: scan.Limits{OverallMs: 1000, NoProgressMs: 200}, chunk: 1000, rng: 4096, giveUp: gu})
}

func TestGiveUpOnlyWhenAsked(t *testing.T) {
	// 始めが遅くて、見立てでは時間を超える。頼んでいなければ、そのまま最後まで流して clean。
	res := giveUpRun(t, nil, slowStart(10, 40*time.Millisecond))
	wantResult(t, res, scan.ResultClean, "")
}

func TestGiveUpWhenSlowAndSustained(t *testing.T) {
	res := giveUpRun(t, &scan.GiveUp{Grace: 50 * time.Millisecond, Hold: 60 * time.Millisecond}, slowStart(10, 40*time.Millisecond))
	wantResult(t, res, scan.ResultSkipped, scan.ReasonTimeLimit)
}

func TestGiveUpDoesNotWatchDuringGrace(t *testing.T) {
	// 始めの見ない間（800ms）に、遅い所は終わる（約 400ms）。
	res := giveUpRun(t, &scan.GiveUp{Grace: 800 * time.Millisecond, Hold: 60 * time.Millisecond}, slowStart(10, 40*time.Millisecond))
	wantResult(t, res, scan.ResultClean, "")
}

func TestGiveUpNotWhenFast(t *testing.T) {
	res := giveUpRun(t, &scan.GiveUp{Grace: time.Millisecond, Hold: time.Millisecond}, nil)
	wantResult(t, res, scan.ResultClean, "")
}

func TestGiveUpNeedsSustainedSlowness(t *testing.T) {
	// 遅いのが一瞬（Hold より短い）なら、やめない。
	res := giveUpRun(t, &scan.GiveUp{Grace: 10 * time.Millisecond, Hold: 700 * time.Millisecond}, slowStart(10, 40*time.Millisecond))
	wantResult(t, res, scan.ResultClean, "")
}
