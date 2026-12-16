package scan_test

import (
	"context"
	"encoding/binary"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imperial-messenger/teratlas/internal/clamd"
	"github.com/imperial-messenger/teratlas/internal/scan"
	"github.com/imperial-messenger/teratlas/internal/testutil"
)

const detection = "Test.TerAtlas.Marker"

// ---- 目印を見つける／何も無ければ clean ----

func TestFindsMarkerInEachFormat(t *testing.T) {
	cases := map[string][]byte{
		"zip（圧縮）":        makeZip(t, []ent{{"a", fill(500), false}, {"b", withMarker(3000, 100), false}}),
		"zip（無圧縮）":       makeZip(t, []ent{{"a", fill(500), true}, {"b", withMarker(10, 10), true}}),
		"tar":            makeTar(t, []ent{{"a", fill(700), false}, {"b", withMarker(2000, 50), false}}),
		"tar.gz":         makeGz(t, makeTar(t, []ent{{"a", fill(700), false}, {"b", withMarker(2000, 50), false}})),
		"gz（tar ではない）":   makeGz(t, withMarker(100, 100)),
		"1本のファイル":        withMarker(100, 100),
		"zip の中の zip":    makeZip(t, []ent{{"in.zip", makeZip(t, []ent{{"x", withMarker(5, 5), false}}), false}}),
		"無圧縮の中の zip（窓）":  makeZip(t, []ent{{"in.zip", makeZip(t, []ent{{"x", withMarker(5, 5), false}}), true}}),
		"zip の中の tar.gz": makeZip(t, []ent{{"in.tgz", makeGz(t, makeTar(t, []ent{{"x", withMarker(5, 5), false}})), false}}),
		"tar の中の zip":    makeTar(t, []ent{{"in.zip", makeZip(t, []ent{{"x", withMarker(5, 5), false}}), false}}),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			res := run(t, data)
			wantResult(t, res, scan.ResultInfected, "")
			if res.Detection != detection {
				t.Fatalf("検出の名前が違う: %q", res.Detection)
			}
		})
	}
}

func TestMarkerAcrossChunkBoundary(t *testing.T) {
	// かたまり（1000 バイト）の境目をまたぐ位置に目印を置く。
	data := makeTar(t, []ent{{"a", withMarker(990, 100), false}})
	res := runWith(t, data, opts{chunk: 1000})
	wantResult(t, res, scan.ResultInfected, "")
}

func TestCleanWhenNothingFound(t *testing.T) {
	cases := map[string][]byte{
		"zip":         makeZip(t, []ent{{"a", fill(500), false}, {"b", fill(5000), true}, {"empty", nil, false}}),
		"tar":         makeTar(t, []ent{{"a", fill(500), false}, {"b", fill(5000), false}}),
		"tar.gz":      makeGz(t, makeTar(t, []ent{{"a", fill(500), false}})),
		"gz":          makeGz(t, fill(3000)),
		"1本のファイル":     fill(3000),
		"空のファイル":      {},
		"zip の中の zip": makeZip(t, []ent{{"in.zip", makeZip(t, []ent{{"x", fill(50), false}}), false}}),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			res := run(t, data)
			wantResult(t, res, scan.ResultClean, "")
			if res.ScannedBytes == nil || *res.ScannedBytes != int64(len(data)) {
				t.Fatalf("scannedBytes は入れ物の大きさのはず: %v", res.ScannedBytes)
			}
		})
	}
}

func TestInfectedBeatsSkipped(t *testing.T) {
	// 暗号つきの中身があっても、ほかの中身の目印は見つける。
	z := makeZip(t, []ent{{"a", fill(100), false}, {"b", withMarker(5, 5), false}})
	// 1つ目だけ暗号つきの印を立てる（先に「調べきれず」が記録される）。
	z[6] |= 1
	for i := index(z, 0x02014b50, 0); i >= 0; i = index(z, 0x02014b50, i+4) {
		if binary.LittleEndian.Uint32(z[i+42:]) == 0 {
			z[i+8] |= 1
		}
	}
	wantResult(t, run(t, z), scan.ResultInfected, "")
}

func TestSparseTarIsNotClean(t *testing.T) {
	// 疎なファイルの印（'S'）を持つヘッダー。開けない形式か、読めない物として「調べきれず」になる。
	b := makeTar(t, []ent{{"a", fill(10), false}})
	b[156] = 'S'
	sum := 0
	for i := 0; i < 512; i++ {
		if i >= 148 && i < 156 {
			sum += ' '
		} else {
			sum += int(b[i])
		}
	}
	copy(b[148:], []byte{'0' + byte(sum>>15&7), '0' + byte(sum>>12&7), '0' + byte(sum>>9&7), '0' + byte(sum>>6&7), '0' + byte(sum>>3&7), '0' + byte(sum&7), 0, ' '})
	res := run(t, b)
	if res.Result != scan.ResultSkipped || (res.Reason != scan.ReasonUnsupportedFormat && res.Reason != scan.ReasonUnreadable) {
		t.Fatalf("疎な tar が調べきれずにならない: %+v", res)
	}
}

// ---- 上限 ----

func TestLimitsGiveSkipped(t *testing.T) {
	zip3 := makeZip(t, []ent{{"a", fill(100), false}, {"b", fill(100), false}, {"c", fill(100), false}})
	inner := makeZip(t, []ent{{"x", fill(10), false}})
	deep := makeZip(t, []ent{{"l1.zip", makeZip(t, []ent{{"l2.zip", inner, false}}), false}})

	cases := []struct {
		name   string
		data   []byte
		limits scan.Limits
		reason string
	}{
		{"中身の数", zip3, scan.Limits{MaxMembers: 2}, scan.ReasonTooMany},
		{"中身の数（tar）", makeTar(t, []ent{{"a", fill(10), false}, {"b", fill(10), false}, {"c", fill(10), false}}), scan.Limits{MaxMembers: 2}, scan.ReasonTooMany},
		{"展開後の合計", zip3, scan.Limits{MaxExpandedBytes: 150}, scan.ReasonTooBigTotal},
		{"中身1つの大きさ", zip3, scan.Limits{MaxMemberBytes: 99}, scan.ReasonOversize},
		{"1本のファイルの大きさ", fill(1000), scan.Limits{MaxMemberBytes: 999}, scan.ReasonOversize},
		{"入れ子の深さ", deep, scan.Limits{}, scan.ReasonNested},
		{"圧縮された入れ子の大きさ", makeZip(t, []ent{{"in.zip", makeZip(t, []ent{{"x", fill(5000), false}}), false}}), scan.Limits{MaxNestedBytes: 100}, scan.ReasonNested},
		{"目次の大きさ", zip3, scan.Limits{MaxDirBytes: 50}, scan.ReasonUnreadable},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wantResult(t, runWith(t, c.data, opts{limits: c.limits}), scan.ResultSkipped, c.reason)
		})
	}
}

func TestLimitBoundaryExactlyAllowed(t *testing.T) {
	zip3 := makeZip(t, []ent{{"a", fill(100), false}, {"b", fill(100), false}, {"c", fill(100), false}})
	wantResult(t, runWith(t, zip3, opts{limits: scan.Limits{MaxMembers: 3, MaxMemberBytes: 100, MaxExpandedBytes: 300}}), scan.ResultClean, "")
}

func TestOversizeStopsBeforeEngineSeesTooMuch(t *testing.T) {
	// エンジンの上限（StreamMaxLength）より先に、TerAtlas が数えて止める。
	f := testutil.StartFakeClamd(t)
	f.MaxStream = 500
	eng := clamd.New(f.Socket(), clamd.Options{StreamMaxLength: 500})
	res := scan.Run(context.Background(), scan.Config{Source: newMem(fill(2000)), Engine: eng})
	wantResult(t, res, scan.ResultSkipped, scan.ReasonOversize)
	if f.Bytes.Load() > 500 {
		t.Fatalf("エンジンに上限を超えて流した: %d", f.Bytes.Load())
	}
}

func TestOverallTimeLimit(t *testing.T) {
	res := runWith(t, fill(40000), opts{chunk: 1000, delay: 20 * time.Millisecond, limits: scan.Limits{OverallMs: 100}})
	wantResult(t, res, scan.ResultSkipped, scan.ReasonTimeLimit)
}

func TestNoProgressIsError(t *testing.T) {
	// 流している最中に、エンジンが受けなくなって（Write が戻らない）進みが止まる。
	// OS のため込みの大きさに頼らないよう、止まるのはまねのエンジンの Write。
	f := testutil.StartFakeClamd(t)
	eng := &stallEngine{Engine: clamd.New(f.Socket(), clamd.Options{ChunkBytes: 1000}), stallFrom: 1}
	start := time.Now()
	res := scan.Run(context.Background(), scan.Config{
		Source: newMem(fill(5000)), Engine: eng, ChunkBytes: 1000,
		Limits: scan.Limits{NoProgressMs: 150},
	})
	wantResult(t, res, scan.ResultError, scan.ErrNoProgress)
	if time.Since(start) > 2*time.Second {
		t.Fatalf("進みが止まったのに、止めるのが遅い: %v", time.Since(start))
	}
	eng.wantReleased(t)
}

// stallEngine は、stallFrom 番目（1 から数える）以降に開いた受け皿の Write を、止める合図（ctx か Abort）が来るまで戻さない。
// 流している最中に受けなくなったエンジンの模擬。OS のため込みの大きさには頼らない。
type stallEngine struct {
	scan.Engine
	stallFrom int32
	opens     atomic.Int32
	blocked   atomic.Int32 // いま Write で止まっている数
	everHeld  atomic.Int32 // 止まった回数
}

func (e *stallEngine) Open(ctx context.Context) (scan.Session, error) {
	s, err := e.Engine.Open(ctx)
	if err != nil {
		return nil, err
	}
	if e.opens.Add(1) < e.stallFrom {
		return s, nil
	}
	return &stallSession{Session: s, ctx: ctx, e: e, abort: make(chan struct{})}, nil
}

type stallSession struct {
	scan.Session
	ctx   context.Context
	e     *stallEngine
	abort chan struct{}
	once  sync.Once
}

func (s *stallSession) Write(p []byte) (int, error) {
	s.e.blocked.Add(1)
	s.e.everHeld.Add(1)
	defer s.e.blocked.Add(-1)
	select {
	case <-s.ctx.Done():
		return 0, s.ctx.Err()
	case <-s.abort:
		return 0, errors.New("aborted")
	}
}

func (s *stallSession) Abort() {
	s.once.Do(func() { close(s.abort) })
	s.Session.Abort()
}

// wantReleased は、止まった Write が全部解かれた（残っていない）ことと、実際に止まったことを確かめる。
func (e *stallEngine) wantReleased(t *testing.T) {
	t.Helper()
	if e.everHeld.Load() == 0 {
		t.Fatal("Write が止まっていない（試験の前提が崩れている）")
	}
	if n := e.blocked.Load(); n != 0 {
		t.Fatalf("止まった Write が残っている: %d", n)
	}
}

// ---- 壊れた物・おかしい物は、必ず「調べきれず」（clean にならない）----

func TestBrokenIsNeverClean(t *testing.T) {
	twoZip := makeZip(t, []ent{{"a", fill(300), true}, {"b", fill(300), true}})
	twoTar := makeTar(t, []ent{{"a", fill(600), false}, {"b", fill(600), false}})
	goodZip := makeZip(t, []ent{{"a", fill(2000), false}, {"b", fill(2000), false}})

	flipCRC := append([]byte(nil), twoZip...)
	flipCRC[index(flipCRC, 0x04034b50, 4)+40] ^= 0xFF // 2つ目の中身の1バイトを変える

	badSum := append([]byte(nil), twoTar...)
	badSum[512+1024+100] ^= 0x01 // 2つ目のヘッダー（1つ目の中身は 600 → 1024 バイトの枠）の名前の欄を変える（合計が合わなくなる）

	gzCRC := makeGz(t, fill(3000))
	gzCRC[len(gzCRC)-6] ^= 0xFF

	enc := patchAll(twoZip, 6, 8, func(p []byte) { p[0] |= 1 })
	meth := patchAll(twoZip, 8, 10, func(p []byte) { p[0] = 12 })

	cases := []struct {
		name   string
		data   []byte
		result string
		reason string
	}{
		{"途中で切れた zip", goodZip[:len(goodZip)/2], scan.ResultSkipped, scan.ReasonUnreadable},
		{"中身が変わった zip（CRC が合わない）", flipCRC, scan.ResultSkipped, scan.ReasonUnreadable},
		{"中身の間に余りがある zip", insertGap(twoZip, 7), scan.ResultSkipped, scan.ReasonUnscannedGap},
		{"目次の位置が外にはみ出す zip", func() []byte {
			b := append([]byte(nil), goodZip...)
			binary.LittleEndian.PutUint32(b[len(b)-22+16:], uint32(len(b)+100))
			return b
		}(), scan.ResultSkipped, scan.ReasonUnreadable},
		{"目次の個数がうそ", func() []byte {
			b := append([]byte(nil), goodZip...)
			binary.LittleEndian.PutUint16(b[len(b)-22+10:], 5)
			binary.LittleEndian.PutUint16(b[len(b)-22+8:], 5)
			return b
		}(), scan.ResultSkipped, scan.ReasonUnreadable},
		{"暗号つきの zip", enc, scan.ResultSkipped, scan.ReasonEncrypted},
		{"対応外の方式の zip", meth, scan.ResultSkipped, scan.ReasonUnsupportedMethod},
		{"zip の後ろに足された物", append(append([]byte(nil), goodZip...), []byte("trailing")...), scan.ResultSkipped, scan.ReasonUnreadable},
		{"途中で切れた tar", twoTar[:512+512+300], scan.ResultSkipped, scan.ReasonUnreadable},
		{"終わりの印が無い tar", twoTar[:len(twoTar)-1024], scan.ResultSkipped, scan.ReasonUnreadable},
		{"ヘッダーの合計が合わない tar", badSum, scan.ResultSkipped, scan.ReasonUnreadable},
		{"終わりの印の後ろに足された tar", append(append([]byte(nil), twoTar...), []byte("trailing junk")...), scan.ResultSkipped, scan.ReasonUnscannedGap},
		{"途中で切れた gz", makeGz(t, fill(5000))[:30], scan.ResultSkipped, scan.ReasonUnreadable},
		{"CRC が合わない gz", gzCRC, scan.ResultSkipped, scan.ReasonUnreadable},
		{"後ろに余りがある gz", append(makeGz(t, fill(3000)), []byte("junk")...), scan.ResultSkipped, scan.ReasonUnreadable},
		{"対応外の形式（7z の印）", append([]byte{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C}, fill(200)...), scan.ResultSkipped, scan.ReasonUnsupportedFormat},
		{"対応外の形式（xz の印）", append([]byte{0xFD, '7', 'z', 'X', 'Z', 0}, fill(200)...), scan.ResultSkipped, scan.ReasonUnsupportedFormat},
		{"対応外の形式が zip の中", makeZip(t, []ent{{"a.7z", append([]byte{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C}, fill(100)...), false}}), scan.ResultSkipped, scan.ReasonUnsupportedFormat},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			res := run(t, c.data)
			if res.Result == scan.ResultClean {
				t.Fatalf("壊れた物が clean になった")
			}
			wantResult(t, res, c.result, c.reason)
		})
	}
}

// ---- 検査エンジン ----

func TestEngineDownIsErrorNotClean(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	f.Stop() // つながらない
	res := runOn(t, f, makeZip(t, []ent{{"a", fill(100), false}}), opts{})
	wantResult(t, res, scan.ResultError, scan.ErrClamdDown)
}

func TestEngineStopsMidStreamIsError(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	f.DieAfter = 1500
	data := makeGz(t, makeTar(t, []ent{{"a", fill(500), false}, {"b", fill(20000), false}}))
	res := runOn(t, f, data, opts{chunk: 1000})
	if res.Result == scan.ResultClean {
		t.Fatalf("エンジンが止まったのに clean になった")
	}
	wantResult(t, res, scan.ResultError, "")
}

func TestEngineReplies(t *testing.T) {
	cases := []struct {
		reply  string
		result string
		reason string
	}{
		{"stream: Heuristics.Limits.Exceeded.MaxFileSize FOUND", scan.ResultSkipped, scan.ReasonLimitsExceeded},
		{"INSTREAM size limit exceeded. ERROR", scan.ResultSkipped, scan.ReasonLimitsExceeded},
		{"stream: something broke ERROR", scan.ResultError, scan.ErrClamdError},
		{"no idea", scan.ResultError, scan.ErrUnknownReply},
		{"stream: Odd Name!! FOUND", scan.ResultInfected, ""},
	}
	for _, c := range cases {
		t.Run(c.reply, func(t *testing.T) {
			res := runWith(t, fill(100), opts{reply: c.reply})
			wantResult(t, res, c.result, c.reason)
			if c.result == scan.ResultInfected && res.Detection != "Odd_Name__" {
				t.Fatalf("検出の名前を絞れていない: %q", res.Detection)
			}
		})
	}
}

// ---- 進み ----

// steppedEngine は、かたまりを流す直前に step（それまでに流したバイト数を渡す）を呼ぶ。
// step の中で待てば、流す側を止められる。
type steppedEngine struct {
	scan.Engine
	step func(sent int64)
}

func (e steppedEngine) Open(ctx context.Context) (scan.Session, error) {
	s, err := e.Engine.Open(ctx)
	if err != nil {
		return nil, err
	}
	return &steppedSession{Session: s, step: e.step}, nil
}

type steppedSession struct {
	scan.Session
	step func(sent int64)
	sent int64
}

func (s *steppedSession) Write(p []byte) (int, error) {
	s.step(s.sent)
	n, err := s.Session.Write(p)
	s.sent += int64(n)
	return n, err
}

func TestProgressGrows(t *testing.T) {
	// 流している最中に、進みの数が増えていくことを確かめる。
	// 受ける側を遅くするだけでは、ソケットの溜めが大きい OS では一気に書き終わるので、
	// 最初の数かたまりは、その分まで数えた進みが出るのを待ってから次を流す。
	const chunk, steps = 1000, 5
	f := testutil.StartFakeClamd(t)
	var mu sync.Mutex
	var seen []scan.Progress
	told := make(chan struct{}, 1)
	step := func(sent int64) {
		if sent >= steps*chunk {
			return
		}
		deadline := time.After(10 * time.Second)
		for {
			mu.Lock()
			ok := len(seen) > 0 && seen[len(seen)-1].StreamedBytes >= sent
			mu.Unlock()
			if ok {
				return
			}
			select {
			case <-told:
			case <-deadline:
				t.Errorf("流している最中の進みが出ない（%d バイト）", sent)
				return
			}
		}
	}
	eng := clamd.New(f.Socket(), clamd.Options{ChunkBytes: chunk})
	res := scan.Run(context.Background(), scan.Config{
		Source:        newMem(fill(30000)),
		Engine:        steppedEngine{Engine: eng, step: step},
		ChunkBytes:    chunk,
		ProgressEvery: time.Millisecond,
		Progress: func(p scan.Progress) {
			mu.Lock()
			seen = append(seen, p)
			mu.Unlock()
			select {
			case told <- struct{}{}:
			default:
			}
		},
	})
	wantResult(t, res, scan.ResultClean, "")
	mu.Lock()
	defer mu.Unlock()
	got := map[int64]bool{}
	for _, p := range seen {
		got[p.StreamedBytes] = true
	}
	for i := int64(0); i < steps; i++ {
		if !got[i*chunk] {
			t.Fatalf("途中の進みが出ていない: %d バイト", i*chunk)
		}
	}
	if len(seen) < 3 {
		t.Fatalf("進みの知らせが少ない: %d", len(seen))
	}
	for i := 1; i < len(seen); i++ {
		if seen[i].StreamedBytes < seen[i-1].StreamedBytes {
			t.Fatalf("流したバイト数が減った")
		}
	}
	if seen[len(seen)-1].StreamedBytes <= seen[0].StreamedBytes {
		t.Fatalf("流したバイト数が増えていない: %d → %d", seen[0].StreamedBytes, seen[len(seen)-1].StreamedBytes)
	}
}

func TestStatsAreFilled(t *testing.T) {
	res := run(t, makeZip(t, []ent{{"a", fill(100), false}, {"b", fill(200), false}}))
	if res.Stats.Members != 2 || res.Stats.ExpandedBytes != 300 {
		t.Fatalf("数えが違う: %+v", res.Stats)
	}
}
