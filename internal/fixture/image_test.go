package fixture_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"fmt"
	"hash/crc32"
	"io"
	"math/rand"
	"testing"

	"github.com/imperial-messenger/teratlas/internal/fixture"
)

func mustNew(t testing.TB, s fixture.Spec) fixture.Image {
	t.Helper()
	img, err := fixture.New(s)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func readAll(t testing.TB, img fixture.Image) []byte {
	t.Helper()
	b := make([]byte, img.Size())
	n, err := img.ReadAt(b, 0)
	if int64(n) != img.Size() || (err != nil && err != io.EOF) {
		t.Fatalf("全部を読めない: n=%d err=%v", n, err)
	}
	return b
}

// 位置を変えた読みが、全部を一度に読んだ物と同じ（Range の返事の元が正しい）。
func checkRandomReads(t *testing.T, img fixture.Image) {
	t.Helper()
	all := readAll(t, img)
	r := rand.New(rand.NewSource(7))
	for i := 0; i < 3000; i++ {
		off := r.Int63n(img.Size())
		n := 1 + r.Intn(3000)
		p := make([]byte, n)
		got, err := img.ReadAt(p, off)
		want := min(int64(n), img.Size()-off)
		if int64(got) != want {
			t.Fatalf("読めた数が違う: off=%d n=%d got=%d want=%d err=%v", off, n, got, want, err)
		}
		if got < n && err != io.EOF {
			t.Fatalf("終わりなのに EOF でない: %v", err)
		}
		if !bytes.Equal(p[:got], all[off:off+int64(got)]) {
			t.Fatalf("位置 %d からの読みが、全部を読んだ物と違う", off)
		}
	}
	if n, err := img.ReadAt(make([]byte, 4), img.Size()); n != 0 || err != io.EOF {
		t.Fatalf("終わりの先の読み: n=%d err=%v", n, err)
	}
}

var contents = map[string]*fixture.Content{}

func wantContent(t testing.TB, fill string, size, markAt int64) []byte {
	t.Helper()
	c := contents[fill]
	if c == nil {
		var err error
		if c, err = fixture.NewContent(fill, nil); err != nil {
			t.Fatal(err)
		}
		contents[fill] = c
	}
	b := make([]byte, size)
	c.Fill(b, 0, markAt)
	return b
}

func TestTarReadsToTheEndWithStdlib(t *testing.T) {
	for _, fill := range []string{"random", "zero", "text"} {
		for _, size := range []int64{0, 1, 511, 512, 513, 5000} {
			for _, marker := range []int64{-1, 0, 2, 4} {
				if marker >= 0 && size < int64(len(fixture.DefaultMarker)) {
					continue
				}
				spec := fixture.Spec{Format: "tar", Members: 5, MemberSize: size, Fill: fill, MarkerMember: marker}
				if marker >= 0 {
					spec.MarkerAt = size - int64(len(fixture.DefaultMarker))
				}
				img := mustNew(t, spec)
				tr := tar.NewReader(bytes.NewReader(readAll(t, img)))
				for i := int64(0); i < 5; i++ {
					h, err := tr.Next()
					if err != nil {
						t.Fatalf("%s/%d/%d: ヘッダー %d: %v", fill, size, marker, i, err)
					}
					if h.Name != fmt.Sprintf("m%09d.bin", i) || h.Size != size || h.Typeflag != tar.TypeReg {
						t.Fatalf("ヘッダーが違う: %+v", h)
					}
					got, err := io.ReadAll(tr)
					if err != nil {
						t.Fatal(err)
					}
					at := int64(-1)
					if i == marker {
						at = spec.MarkerAt
					}
					if !bytes.Equal(got, wantContent(t, fill, size, at)) {
						t.Fatalf("%s/%d/%d: 中身 %d が違う", fill, size, marker, i)
					}
				}
				if _, err := tr.Next(); err != io.EOF {
					t.Fatalf("終わりの印のあとに、まだある: %v", err)
				}
			}
		}
	}
}

func TestTarRandomReads(t *testing.T) {
	checkRandomReads(t, mustNew(t, fixture.Spec{Format: "tar", Members: 4, MemberSize: 1500, MarkerMember: 3, MarkerAt: 100}))
}

func checkZip(t *testing.T, spec fixture.Spec) {
	t.Helper()
	img := mustNew(t, spec)
	data := readAll(t, img)
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("標準の道具が目次を読めない: %v", err)
	}
	if int64(len(zr.File)) != spec.Members {
		t.Fatalf("中身の数が違う: %d（期待 %d）", len(zr.File), spec.Members)
	}
	for i, f := range zr.File {
		if f.Name != fmt.Sprintf("f%09d.bin", i) || f.Method != zip.Store || int64(f.UncompressedSize64) != spec.MemberSize {
			t.Fatalf("目次の行 %d が違う: %q method=%d size=%d", i, f.Name, f.Method, f.UncompressedSize64)
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(rc) // 最後まで読むと、標準の道具が CRC も確かめる
		_ = rc.Close()
		if err != nil {
			t.Fatalf("中身 %d を最後まで読めない: %v", i, err)
		}
		at := int64(-1)
		if int64(i) == spec.MarkerMember {
			at = spec.MarkerAt
		}
		if !bytes.Equal(got, wantContent(t, spec.Fill, spec.MemberSize, at)) {
			t.Fatalf("中身 %d が違う", i)
		}
	}
}

func TestZipReadsToTheEndWithStdlib(t *testing.T) {
	for _, size := range []int64{0, 1, 300, 5000} {
		spec := fixture.Spec{Format: "zip", Members: 6, MemberSize: size, Fill: "random", MarkerMember: -1}
		checkZip(t, spec)
		if size >= int64(len(fixture.DefaultMarker)) {
			spec.MarkerMember, spec.MarkerAt = 5, size-int64(len(fixture.DefaultMarker))
			checkZip(t, spec)
			spec.MarkerMember, spec.MarkerAt = 0, 0
			checkZip(t, spec)
		}
	}
	checkZip(t, fixture.Spec{Format: "zip", Members: 3, MemberSize: 2000, Fill: "zero", MarkerMember: -1})
	checkZip(t, fixture.Spec{Format: "zip", Members: 3, MemberSize: 2000, Fill: "text", MarkerMember: -1})
}

// 中身の数が 65535 以上でも、標準の道具が読める（終端の記録が広い形になる）。
func TestZipManyMembers(t *testing.T) {
	checkZip(t, fixture.Spec{Format: "zip", Members: 70000, MemberSize: 3, Fill: "random", MarkerMember: -1})
}

func TestZipRandomReads(t *testing.T) {
	checkRandomReads(t, mustNew(t, fixture.Spec{Format: "zip", Members: 4, MemberSize: 1500, MarkerMember: 3, MarkerAt: 100}))
}

// 4GB を超える大きさ・位置も、ディスクに置かずに、標準の道具が目次を読める（中身は先頭だけ読む）。
func TestZipBeyond4GB(t *testing.T) {
	cases := []fixture.Spec{
		{Format: "zip", Members: 6, MemberSize: 1_100_000_000, Fill: "random", MarkerMember: 5, MarkerAt: 1_099_999_000}, // 後ろの中身の位置が 4GB を超える
		{Format: "zip", Members: 3, MemberSize: 4_500_000_000, Fill: "random", MarkerMember: -1},                         // 中身の大きさが 4GB を超える
	}
	for _, spec := range cases {
		img := mustNew(t, spec)
		zr, err := zip.NewReader(img, img.Size())
		if err != nil {
			t.Fatalf("目次を読めない: %v", err)
		}
		if int64(len(zr.File)) != spec.Members {
			t.Fatalf("中身の数: %d", len(zr.File))
		}
		c, _ := fixture.NewContent("random", nil)
		head := make([]byte, 1<<16)
		c.Fill(head, 0, -1)
		for i, f := range zr.File {
			if int64(f.UncompressedSize64) != spec.MemberSize || int64(f.CompressedSize64) != spec.MemberSize {
				t.Fatalf("行 %d の大きさ: %d", i, f.UncompressedSize64)
			}
			rc, err := f.Open()
			if err != nil {
				t.Fatalf("中身 %d を開けない: %v", i, err)
			}
			got := make([]byte, len(head))
			if _, err := io.ReadFull(rc, got); err != nil {
				t.Fatalf("中身 %d の先頭を読めない: %v", i, err)
			}
			_ = rc.Close()
			if !bytes.Equal(got, head) {
				t.Fatalf("中身 %d の先頭が違う", i)
			}
		}
		off, err := zr.File[len(zr.File)-1].DataOffset()
		if err != nil || off <= 0xFFFFFFFF && spec.MemberSize < 4_000_000_000 {
			t.Fatalf("最後の中身の位置が 4GB を超えていない: %d %v", off, err)
		}
	}
}

// 同じ中身の CRC は、全部を数えた値と合う。
func TestContentCRC(t *testing.T) {
	c, _ := fixture.NewContent("random", nil)
	for _, markAt := range []int64{-1, 0, 100, 2_000_000 - int64(len(fixture.DefaultMarker))} {
		b := make([]byte, 2_000_000)
		c.Fill(b, 0, markAt)
		if got, want := c.CRC(2_000_000, markAt), crc32.ChecksumIEEE(b); got != want {
			t.Fatalf("CRC が違う（目印の位置 %d）", markAt)
		}
	}
}

// 目印は、置いた所だけにある。
func TestMarkerOnlyWhereAsked(t *testing.T) {
	for _, fill := range []string{"random", "zero", "text"} {
		c, _ := fixture.NewContent(fill, nil)
		none := make([]byte, 3<<20)
		c.Fill(none, 0, -1)
		if bytes.Contains(none, fixture.DefaultMarker) {
			t.Fatalf("%s：置いていないのに目印がある", fill)
		}
		with := make([]byte, 3<<20)
		c.Fill(with, 0, (1<<20)-5) // 素の表の継ぎ目をまたぐ位置
		if bytes.Count(with, fixture.DefaultMarker) != 1 {
			t.Fatalf("%s：目印が1つではない", fill)
		}
		// 途中から読んでも、同じ並びになる。
		part := make([]byte, 100)
		c.Fill(part, (1<<20)-10, (1<<20)-5)
		if !bytes.Equal(part, with[(1<<20)-10:(1<<20)+90]) {
			t.Fatalf("%s：途中からの読みが違う", fill)
		}
	}
}
