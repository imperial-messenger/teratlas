package scan_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"testing"
	"time"

	"github.com/imperial-messenger/teratlas/internal/clamd"
	"github.com/imperial-messenger/teratlas/internal/scan"
	"github.com/imperial-messenger/teratlas/internal/testutil"
)

// メモリー上の Source。
type memSource struct{ r *bytes.Reader }

func newMem(b []byte) *memSource                             { return &memSource{r: bytes.NewReader(b)} }
func (m *memSource) ReadAt(p []byte, off int64) (int, error) { return m.r.ReadAt(p, off) }
func (m *memSource) Size() int64                             { return m.r.Size() }

type ent struct {
	name  string
	data  []byte
	store bool // zip：無圧縮（方式 0）
}

func fill(n int) []byte { return bytes.Repeat([]byte("abcdefgh"), n/8+1)[:n] }

// withMarker は、先頭に pre バイトの詰め物、そのあとに目印、さらに post バイトを足した中身。
func withMarker(pre, post int) []byte {
	b := append(fill(pre), testutil.Marker...)
	return append(b, fill(post)...)
}

func makeZip(t testing.TB, ents []ent) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range ents {
		m := zip.Deflate
		if e.store {
			m = zip.Store
		}
		fw, err := w.CreateHeader(&zip.FileHeader{Name: e.name, Method: m})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(e.data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTar(t testing.TB, ents []ent) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	for _, e := range ents {
		if err := w.WriteHeader(&tar.Header{Name: e.name, Mode: 0o644, Size: int64(len(e.data)), Typeflag: tar.TypeReg, Format: tar.FormatUSTAR}); err != nil {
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

func makeGz(t testing.TB, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

type opts struct {
	limits scan.Limits
	chunk  int
	delay  time.Duration
	reply  string
}

// runWith は、まねの clamd をつないで、1件の仕事を流す。
func runWith(t *testing.T, data []byte, o opts) scan.Result {
	t.Helper()
	f := testutil.StartFakeClamd(t)
	f.DelayPerChunk = o.delay
	f.Reply = o.reply
	return runOn(t, f, data, o)
}

func runOn(t *testing.T, f *testutil.FakeClamd, data []byte, o opts) scan.Result {
	t.Helper()
	eng := clamd.New(f.Socket(), clamd.Options{ChunkBytes: o.chunk})
	return scan.Run(context.Background(), scan.Config{
		Source:     newMem(data),
		Limits:     o.limits,
		Engine:     eng,
		ChunkBytes: o.chunk,
	})
}

func run(t *testing.T, data []byte) scan.Result { return runWith(t, data, opts{}) }

func wantResult(t *testing.T, got scan.Result, result, reason string) {
	t.Helper()
	if got.Result != result || (reason != "" && got.Reason != reason && got.ErrorKind != reason) {
		t.Fatalf("結果が違う: result=%q reason=%q errorKind=%q detection=%q（期待 %q %q）", got.Result, got.Reason, got.ErrorKind, got.Detection, result, reason)
	}
}

// ---- 壊れた形を作る道具 ----

func index(b []byte, sig uint32, from int) int {
	var s [4]byte
	binary.LittleEndian.PutUint32(s[:], sig)
	i := bytes.Index(b[from:], s[:])
	if i < 0 {
		return -1
	}
	return from + i
}

// patchAll は、各局所ヘッダー・目次の行の位置 off（それぞれ localOff・centralOff）に f を当てる。
func patchAll(b []byte, localOff, centralOff int, f func(p []byte)) []byte {
	out := append([]byte(nil), b...)
	for i := index(out, 0x04034b50, 0); i >= 0; i = index(out, 0x04034b50, i+4) {
		f(out[i+localOff:])
	}
	for i := index(out, 0x02014b50, 0); i >= 0; i = index(out, 0x02014b50, i+4) {
		f(out[i+centralOff:])
	}
	return out
}

// insertGap は、2つ目の中身の前に junk バイトの余りを差し込み、位置を直す。
func insertGap(b []byte, junk int) []byte {
	second := index(b, 0x04034b50, 4)
	out := append([]byte(nil), b[:second]...)
	out = append(out, bytes.Repeat([]byte{'J'}, junk)...)
	out = append(out, b[second:]...)
	for i := index(out, 0x02014b50, 0); i >= 0; i = index(out, 0x02014b50, i+4) {
		off := binary.LittleEndian.Uint32(out[i+42:])
		if int(off) >= second {
			binary.LittleEndian.PutUint32(out[i+42:], off+uint32(junk))
		}
	}
	e := len(out) - 22
	binary.LittleEndian.PutUint32(out[e+16:], binary.LittleEndian.Uint32(out[e+16:])+uint32(junk))
	return out
}
