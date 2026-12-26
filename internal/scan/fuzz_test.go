package scan_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/imperial-messenger/teratlas/internal/scan"
	"github.com/imperial-messenger/teratlas/internal/testutil"
)

// memEngine は、ソケットを使わない検査エンジン（目印の並びを見つけたら infected）。
type memEngine struct{}

func (memEngine) Name() string                   { return "mem" }
func (memEngine) Caps() scan.Caps                { return scan.Caps{} }
func (memEngine) Ping(ctx context.Context) error { return nil }
func (memEngine) Open(context.Context) (scan.Session, error) {
	return &memSession{}, nil
}

type memSession struct {
	buf   []byte
	found bool
}

func (s *memSession) Write(p []byte) (int, error) {
	s.buf = append(s.buf, p...)
	if bytes.Contains(s.buf, testutil.Marker) {
		s.found = true
	}
	if keep := len(testutil.Marker) - 1; len(s.buf) > keep {
		s.buf = append([]byte(nil), s.buf[len(s.buf)-keep:]...)
	}
	return len(p), nil
}

func (s *memSession) Finish() scan.Verdict {
	if s.found {
		return scan.Verdict{Kind: scan.VerdictInfected, Detection: "Test.Mem"}
	}
	return scan.Verdict{Kind: scan.VerdictClean}
}

func (s *memSession) Abort() {}

// stdlibAccepts は、標準の道具（別の実装）が、その入れ物を最後まで正しく読めるか。
func stdlibAccepts(data []byte) bool {
	head := data
	if len(head) > 1024 {
		head = head[:1024]
	}
	switch scan.Detect(head) {
	case scan.FormatZip:
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return false
		}
		for _, f := range zr.File {
			rc, err := f.Open()
			if err != nil {
				return false
			}
			_, err = io.Copy(io.Discard, rc)
			_ = rc.Close()
			if err != nil {
				return false
			}
		}
	case scan.FormatTar:
		tr := tar.NewReader(bytes.NewReader(data))
		for {
			_, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return false
			}
			if _, err := io.Copy(io.Discard, tr); err != nil {
				return false
			}
		}
	case scan.FormatGz:
		gr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return false
		}
		if _, err := io.Copy(io.Discard, gr); err != nil {
			return false
		}
	}
	return true
}

// headBuf は、書かれた先頭の 1MiB だけ覚える（超えたら over を立てて、覚えは捨てる）。
type headBuf struct {
	b    []byte
	over bool
}

func (h *headBuf) Write(p []byte) (int, error) {
	if h.over {
		return len(p), nil
	}
	if len(h.b)+len(p) > 1<<20 {
		h.over, h.b = true, nil
		return len(p), nil
	}
	h.b = append(h.b, p...)
	return len(p), nil
}

// stdlibAcceptsNested は、stdlibAccepts に加えて、中身が入れ物なら、その中身も（nest の深さまで）
// 標準の道具が最後まで正しく読めるかを見る。1MiB を超える中身は、判断できないので通す。
func stdlibAcceptsNested(data []byte, nest int) bool {
	member := func(r io.Reader) bool {
		var hb headBuf
		if _, err := io.Copy(&hb, r); err != nil {
			return false
		}
		if hb.over || nest <= 0 {
			return true
		}
		head := hb.b
		if len(head) > 1024 {
			head = head[:1024]
		}
		switch scan.Detect(head) {
		case scan.FormatZip, scan.FormatTar, scan.FormatGz:
			return stdlibAcceptsNested(hb.b, nest-1)
		}
		return true
	}
	head := data
	if len(head) > 1024 {
		head = head[:1024]
	}
	switch scan.Detect(head) {
	case scan.FormatZip:
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return false
		}
		for _, f := range zr.File {
			rc, err := f.Open()
			if err != nil {
				return false
			}
			ok := member(rc)
			_ = rc.Close()
			if !ok {
				return false
			}
		}
	case scan.FormatTar:
		tr := tar.NewReader(bytes.NewReader(data))
		for {
			_, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil || !member(tr) {
				return false
			}
		}
	case scan.FormatGz:
		gr, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return false
		}
		var hb headBuf
		if _, err := io.Copy(&hb, gr); err != nil {
			return false
		}
		if hb.over {
			return true
		}
		// 展開した流れが tar なら、同じ深さの tar として開く（そうでなければ、1本の中身）。
		head := hb.b
		if len(head) > 1024 {
			head = head[:1024]
		}
		if scan.Detect(head) == scan.FormatTar {
			return stdlibAcceptsNested(hb.b, nest)
		}
		if nest > 0 {
			switch scan.Detect(head) {
			case scan.FormatZip, scan.FormatGz:
				return stdlibAcceptsNested(hb.b, nest-1)
			}
		}
	}
	return true
}

// extraFuzzSeeds は、FuzzScan の種に足したい入れ物を作る関数の置き場（ほかのテストファイルの init から足す）。
var extraFuzzSeeds []func(testing.TB) []byte

// FuzzScan は、壊れた zip・tar・gz を読ませて、落ちない・止まらない・clean を誤って出さないことを確かめる。
//
// 回していて「実行数が増えない（0/sec）」時間が長く続くのは、このテストが止まっているのではなく、
// Go のファジングが「新しい経路を見つけた入力」を小さくする作業（既定で最大 60 秒）をしているため。
// 続けて回すときは `-fuzzminimizetime 1s` を付けると、この待ちが短くなる。
func FuzzScan(f *testing.F) {
	seeds := [][]byte{
		makeZip(f, []ent{{"a", fill(300), false}, {"b", withMarker(10, 10), true}}),
		makeZip(f, []ent{{"a", fill(300), true}, {"b", fill(10), true}}),
		makeTar(f, []ent{{"a", fill(600), false}, {"b", withMarker(20, 20), false}}),
		makeGz(f, makeTar(f, []ent{{"a", fill(600), false}})),
		makeGz(f, fill(1000)),
		makeZip(f, []ent{{"in.zip", makeZip(f, []ent{{"x", fill(40), false}}), true}}),
		[]byte("PK\x05\x06\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"),
		[]byte("PK\x03\x04"),
		{0x1f, 0x8b, 0x08},
		insertGap(makeZip(f, []ent{{"a", fill(30), true}, {"b", fill(30), true}}), 5),
	}
	for _, mk := range extraFuzzSeeds {
		seeds = append(seeds, mk(f))
	}
	for _, s := range seeds {
		f.Add(s)
		if len(s) > 10 {
			f.Add(s[:len(s)/2])
		}
	}
	lim := scan.Limits{MaxMembers: 50, MaxExpandedBytes: 1 << 20, MaxMemberBytes: 1 << 16, OverallMs: 5000}
	f.Fuzz(func(t *testing.T, data []byte) {
		// 全体の時間の上限（5 秒）で必ず終わること。終わらない入力があれば、その先頭を出して落とす。
		wd := time.AfterFunc(15*time.Second, func() {
			panic(fmt.Sprintf("全体の時間の上限を過ぎても終わらない入力：長さ %d・先頭 %x", len(data), data[:min(len(data), 64)]))
		})
		defer wd.Stop()
		// 流す前に外す動きも同じ守りの中（上限を小さくして、外す所を通りやすくする）。
		small := lim
		small.MaxMemberBytes = 200
		deep := lim
		deep.MaxDepth = 3
		for _, c := range []struct {
			lim   scan.Limits
			early bool
			nest  int // 標準の道具で読み確かめる入れ子の深さ（上限の深さに合わせる）
		}{{lim, false, 1}, {lim, true, 1}, {small, true, 1}, {deep, false, 3}} {
			res := scan.Run(context.Background(), scan.Config{
				Source: newMem(data), Limits: c.lim, Engine: memEngine{}, ChunkBytes: 512, ProgressEvery: time.Hour,
				OmitOversizeEarly: c.early,
			})
			if res.ErrorKind == scan.ErrInternal {
				t.Fatalf("想定外の失敗（パニック）")
			}
			if res.Result == scan.ResultClean && !stdlibAcceptsNested(data, c.nest) {
				t.Fatalf("clean を出したが、標準の道具は壊れていると言う")
			}
			if res.Omitted != nil && (res.Result != scan.ResultSkipped || res.Omitted.Oversize < 1) {
				t.Fatalf("外した数の付き方がおかしい: %+v", res)
			}
		}
	})
}
