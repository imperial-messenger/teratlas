package scan_test

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/imperial-messenger/teratlas/internal/clamd"
	"github.com/imperial-messenger/teratlas/internal/scan"
	"github.com/imperial-messenger/teratlas/internal/testutil"
)

// makeTarExt は、長い名前（拡張ヘッダーが前につく）や、全体の拡張ヘッダーを持つ tar を作る。
func makeTarExt(t testing.TB, ents []ent, global bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	if global {
		if err := w.WriteHeader(&tar.Header{Name: "global", Typeflag: tar.TypeXGlobalHeader, PAXRecords: map[string]string{"comment": "0123456789abcdef0123456789abcdef0123456789abcdef"}, Format: tar.FormatPAX}); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range ents {
		name := strings.Repeat("d/", 60) + e.name // 100 文字を超える名前
		if err := w.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(e.data)), Typeflag: tar.TypeReg, Format: tar.FormatPAX}); err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// retryFormats は、同じ3つの中身を、いろいろな入れ物に入れた物。marker が真なら、2つ目の中身に目印がある。
func retryFormats(t testing.TB, marker bool) map[string][]byte {
	second := fill(2500)
	if marker {
		second = withMarker(1500, 500)
	}
	three := []ent{{"a", fill(3000), false}, {"b", second, false}, {"c", fill(2000), false}}
	threeStored := []ent{{"a", fill(3000), true}, {"b", second, true}, {"c", fill(2000), true}}
	innerZip := makeZip(t, three)
	innerStored := makeZip(t, threeStored)
	return map[string][]byte{
		"zip":       makeZip(t, three),
		"zip（無圧縮）":  makeZip(t, threeStored),
		"tar":       makeTar(t, three),
		"tar（長い名前）": makeTarExt(t, three, false),
		"tar（全体の拡張ヘッダーつき）": makeTarExt(t, three, true),
		"tar.gz": makeGz(t, makeTar(t, three)),
		"tar.gz（全体の拡張ヘッダーつき）": makeGz(t, makeTarExt(t, three, true)),
		"gz（tar ではない）":        makeGz(t, bytes.Join([][]byte{three[0].data, second, three[2].data}, nil)),
		"1本のファイル":             bytes.Join([][]byte{three[0].data, second, three[2].data}, nil),
		"zip の中の zip":         makeZip(t, []ent{{"x", fill(900), false}, {"in.zip", innerZip, false}}),
		"無圧縮の中の zip（窓）":       makeZip(t, []ent{{"x", fill(900), false}, {"in.zip", innerStored, true}}),
		"zip の中の tar.gz":      makeZip(t, []ent{{"x", fill(900), false}, {"in.tgz", makeGz(t, makeTar(t, three)), false}}),
		"tar の中の zip":         makeTar(t, []ent{{"x", fill(900), false}, {"in.zip", innerZip, false}}),
		"tar.gz の中の tar.gz":   makeGz(t, makeTar(t, []ent{{"x", fill(900), false}, {"in.tgz", makeGz(t, makeTar(t, three)), false}})),
	}
}

func runDie(t *testing.T, data []byte, gone bool, die ...int64) (scan.Result, int64) {
	t.Helper()
	f := testutil.StartFakeClamd(t)
	if len(die) > 0 {
		f.DieOn(gone, die...)
	}
	res := runOn(t, f, data, opts{chunk: 1000})
	return res, f.Streams.Load()
}

func sameOutcome(t *testing.T, got, want scan.Result, what string) {
	t.Helper()
	if got.Result != want.Result || got.Detection != want.Detection || got.Reason != want.Reason || got.ErrorKind != want.ErrorKind {
		t.Fatalf("%s：結果が切れない時と違う: %+v（期待 %+v）", what, got, want)
	}
	if got.Stats.Members != want.Stats.Members || got.Stats.ExpandedBytes != want.Stats.ExpandedBytes {
		t.Fatalf("%s：数えが切れない時と違う（二重に数えた・数え漏れ）: members %d/%d expandedBytes %d/%d",
			what, got.Stats.Members, want.Stats.Members, got.Stats.ExpandedBytes, want.Stats.ExpandedBytes)
	}
}

// どの形でも、どの中身を流している最中に切れても、1回・2回なら最後まで流して同じ結果になる。3回なら error（clamd_down）。
func TestEngineCutMidMemberIsRetried(t *testing.T) {
	for _, marker := range []bool{false, true} {
		for name, data := range retryFormats(t, marker) {
			t.Run(fmt.Sprintf("%s/目印=%v", name, marker), func(t *testing.T) {
				base, n := runDie(t, data, false)
				if marker {
					wantResult(t, base, scan.ResultInfected, "")
				} else {
					wantResult(t, base, scan.ResultClean, "")
				}
				if n < 1 {
					t.Fatalf("試験の前提：流した数が0")
				}
				for k := int64(1); k <= n; k++ {
					once, nOnce := runDie(t, data, false, k)
					sameOutcome(t, once, base, fmt.Sprintf("%d 番目が1回切れる", k))
					if nOnce <= n {
						t.Fatalf("%d 番目が切れたのに、流し直していない（流した数 %d・切れない時 %d）", k, nOnce, n)
					}
					twice, nTwice := runDie(t, data, false, k, k+1)
					sameOutcome(t, twice, base, fmt.Sprintf("%d 番目が2回切れる", k))
					if nTwice < n+2 {
						t.Fatalf("%d 番目が2回切れたのに、2回流し直していない（流した数 %d・切れない時 %d）", k, nTwice, n)
					}
					thrice, _ := runDie(t, data, false, k, k+1, k+2)
					if thrice.Result == scan.ResultClean {
						t.Fatalf("%d 番目が3回切れたのに clean になった", k)
					}
					wantResult(t, thrice, scan.ResultError, scan.ErrClamdDown)
				}
			})
		}
	}
}

// 止まったあと、clamd が戻らなければ clamd_down（clean にしない）。
func TestEngineNeverComesBackIsDown(t *testing.T) {
	for name, data := range retryFormats(t, false) {
		t.Run(name, func(t *testing.T) {
			_, n := runDie(t, data, false)
			for k := int64(1); k <= n; k++ {
				res, _ := runDie(t, data, true, k)
				if res.Result == scan.ResultClean {
					t.Fatalf("%d 番目で止まって戻らないのに clean になった", k)
				}
				wantResult(t, res, scan.ResultError, scan.ErrClamdDown)
			}
		})
	}
}

// 切れた中身が後ろの方でも、前の中身の結果（目印・数え）は消えない。
func TestEarlierResultSurvivesLaterCut(t *testing.T) {
	// 1つ目の中身に目印があるのは、見つけた時点で止まるので、2つ目以降が切れる場面は作れない。
	// 代わりに、目印が最後の中身にあるとき、その前の中身が切れても最後に目印を見つける。
	three := []ent{{"a", fill(3000), false}, {"b", fill(2500), false}, {"c", withMarker(1500, 500), false}}
	for name, data := range map[string][]byte{
		"zip":    makeZip(t, three),
		"tar":    makeTar(t, three),
		"tar.gz": makeGz(t, makeTar(t, three)),
	} {
		t.Run(name, func(t *testing.T) {
			base, _ := runDie(t, data, false)
			wantResult(t, base, scan.ResultInfected, "")
			for k := int64(1); k <= 3; k++ {
				res, _ := runDie(t, data, false, k, k+1)
				sameOutcome(t, res, base, fmt.Sprintf("%d 番目が2回切れる", k))
			}
		})
	}
}

// 上限の数えは、やり直しで変わらない：ちょうど上限の入れ物が、切れたあとも上限に当たらない。
func TestRetryDoesNotDoubleCountLimits(t *testing.T) {
	three := []ent{{"a", fill(3000), false}, {"b", fill(2500), false}, {"c", fill(2000), false}}
	lim := scan.Limits{MaxMembers: 3, MaxMemberBytes: 3000, MaxExpandedBytes: 7500}
	for name, data := range map[string][]byte{
		"zip":    makeZip(t, three),
		"tar":    makeTar(t, three),
		"tar.gz": makeGz(t, makeTar(t, three)),
	} {
		t.Run(name, func(t *testing.T) {
			for k := int64(1); k <= 3; k++ {
				f := testutil.StartFakeClamd(t)
				f.DieOn(false, k, k+1)
				res := runOn(t, f, data, opts{chunk: 1000, limits: lim})
				wantResult(t, res, scan.ResultClean, "")
				if res.Stats.Members != 3 || res.Stats.ExpandedBytes != 7500 {
					t.Fatalf("数えが二重・数え漏れ: %+v", res.Stats)
				}
			}
			// 本当に上限を超えているときは、切れても超えたまま（理由が変わらない）。
			f := testutil.StartFakeClamd(t)
			f.DieOn(false, 2)
			res := runOn(t, f, data, opts{chunk: 1000, limits: scan.Limits{MaxExpandedBytes: 7499}})
			wantResult(t, res, scan.ResultSkipped, scan.ReasonTooBigTotal)
		})
	}
}

// やり直さない失敗：clamd が返事した失敗は、1回だけ流して終わる。
func TestNoRetryForOtherFailures(t *testing.T) {
	data := makeZip(t, []ent{{"a", fill(3000), false}, {"b", fill(2500), false}})
	for _, c := range []struct {
		reply string
		kind  string
	}{
		{"stream: something broke ERROR", scan.ErrClamdError},
		{"no idea", scan.ErrUnknownReply},
	} {
		t.Run(c.reply, func(t *testing.T) {
			f := testutil.StartFakeClamd(t)
			f.Reply = c.reply
			res := runOn(t, f, data, opts{chunk: 1000})
			wantResult(t, res, scan.ResultError, c.kind)
			if f.Streams.Load() != 1 {
				t.Fatalf("やり直さないはずなのに %d 回流した", f.Streams.Load())
			}
		})
	}
	t.Run("目印（infected）", func(t *testing.T) {
		f := testutil.StartFakeClamd(t)
		res := runOn(t, f, makeZip(t, []ent{{"a", withMarker(10, 10), false}, {"b", fill(2500), false}}), opts{chunk: 1000})
		wantResult(t, res, scan.ResultInfected, "")
		if f.Streams.Load() != 1 {
			t.Fatalf("見つけたのに続けた: %d", f.Streams.Load())
		}
	})
	t.Run("上限超えの返事（limits_exceeded）", func(t *testing.T) {
		f := testutil.StartFakeClamd(t)
		f.Reply = "INSTREAM size limit exceeded. ERROR"
		res := runOn(t, f, makeZip(t, []ent{{"a", fill(3000), false}, {"b", fill(2500), false}}), opts{chunk: 1000})
		wantResult(t, res, scan.ResultSkipped, scan.ReasonLimitsExceeded)
		if f.Streams.Load() != 2 {
			t.Fatalf("中身ごとに1回ずつのはず: %d", f.Streams.Load())
		}
	})
}

// 全体の時間の上限は、やり直し中も効く。
func TestOverallTimeLimitStillAppliesWhileRetrying(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	f.DelayPerChunk = 20 * time.Millisecond
	f.DieOn(false, 1, 2)
	res := runOn(t, f, makeTar(t, []ent{{"a", fill(40000), false}}), opts{chunk: 1000, limits: scan.Limits{OverallMs: 150}})
	wantResult(t, res, scan.ResultSkipped, scan.ReasonTimeLimit)
}

// 進みの止まりの見張りも、やり直し中も効く。
func TestNoProgressStillAppliesWhileRetrying(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	f.DieOn(false, 1) // 1回目は切れる。やり直し（2回目）の流している最中に、エンジンが受けなくなる
	eng := &stallEngine{Engine: clamd.New(f.Socket(), clamd.Options{ChunkBytes: 1000}), stallFrom: 2}
	start := time.Now()
	res := scan.Run(context.Background(), scan.Config{
		Source: newMem(makeTar(t, []ent{{"a", fill(5000), false}})), Engine: eng, ChunkBytes: 1000,
		Limits: scan.Limits{NoProgressMs: 150},
	})
	wantResult(t, res, scan.ResultError, scan.ErrNoProgress)
	if time.Since(start) > 2*time.Second {
		t.Fatalf("止めるのが遅い: %v", time.Since(start))
	}
	if f.Streams.Load() < 1 {
		t.Fatal("1回目の流しが無い（やり直しの試験になっていない）")
	}
	eng.wantReleased(t)
}

// 流したバイト数（進み）は、やり直しでも減らない。
func TestStreamedBytesNeverShrinkAcrossRetry(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	f.DelayPerChunk = 5 * time.Millisecond
	f.DieOn(false, 2, 3)
	var mu sync.Mutex
	var seen []scan.Progress
	eng := clamd.New(f.Socket(), clamd.Options{ChunkBytes: 1000})
	res := scan.Run(context.Background(), scan.Config{
		Source:        newMem(makeGz(t, makeTar(t, []ent{{"a", fill(10000), false}, {"b", fill(10000), false}}))),
		Engine:        eng,
		ChunkBytes:    1000,
		ProgressEvery: 10 * time.Millisecond,
		Progress: func(p scan.Progress) {
			mu.Lock()
			seen = append(seen, p)
			mu.Unlock()
		},
	})
	wantResult(t, res, scan.ResultClean, "")
	mu.Lock()
	defer mu.Unlock()
	if len(seen) < 3 {
		t.Fatalf("進みの知らせが少ない: %d", len(seen))
	}
	for i := 1; i < len(seen); i++ {
		if seen[i].StreamedBytes < seen[i-1].StreamedBytes || seen[i].BytesRead < seen[i-1].BytesRead {
			t.Fatalf("進みが減った")
		}
	}
	if seen[len(seen)-1].StreamedBytes < 20000 {
		t.Fatalf("流したバイト数が足りない: %d", seen[len(seen)-1].StreamedBytes)
	}
}

// 切れても、飛ばした所が残らない：やり直しのあとの目印は見つかる（gz の読み飛ばしも含む）。
func TestRetryDoesNotSkipMarkerAfterResume(t *testing.T) {
	ents := []ent{{"a", fill(3000), false}, {"b", fill(3000), false}, {"c", withMarker(2000, 10), false}, {"d", fill(500), false}}
	for name, data := range map[string][]byte{
		"tar":    makeTar(t, ents),
		"tar.gz": makeGz(t, makeTar(t, ents)),
		"zip":    makeZip(t, ents),
	} {
		t.Run(name, func(t *testing.T) {
			f := testutil.StartFakeClamd(t)
			f.DieOn(false, 2, 3) // 2つ目の中身が2回切れる
			res := runOn(t, f, data, opts{chunk: 1000})
			wantResult(t, res, scan.ResultInfected, "")
		})
	}
}
