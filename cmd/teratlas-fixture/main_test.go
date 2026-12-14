package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{
		"0": 0, "100": 100, "5MB": 5_000_000, "1GB": 1_000_000_000, "50gb": 50_000_000_000,
		"1MiB": 1 << 20, "2GiB": 2 << 30, "1TB": 1_000_000_000_000, "3KiB": 3072, "7B": 7,
	} {
		got, err := parseSize(in)
		if err != nil || got != want {
			t.Fatalf("%q: %d %v（期待 %d）", in, got, err, want)
		}
	}
	for _, in := range []string{"", "GB", "-1", "1.5GB", "abc"} {
		if _, err := parseSize(in); err == nil {
			t.Fatalf("%q が通った", in)
		}
	}
}

func emit(t *testing.T, args ...string) []byte {
	t.Helper()
	out := filepath.Join(t.TempDir(), "x")
	var so, se bytes.Buffer
	if rc := run(append([]string{"-mode", "emit", "-out", out}, args...), &so, &se); rc != 0 {
		t.Fatalf("終了コード %d: %s", rc, se.String())
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestEmitFormats(t *testing.T) {
	tarData := emit(t, "-format", "tar", "-members", "3", "-member-size", "1000", "-marker", "last", "-marker-at", "end")
	tr := tar.NewReader(bytes.NewReader(tarData))
	n := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil || h.Size != 1000 {
			t.Fatalf("tar: %v %+v", err, h)
		}
		b, _ := io.ReadAll(tr)
		if (n == 2) != bytes.HasSuffix(b, []byte("TERATLAS-TEST-MARKER-0001")) {
			t.Fatalf("目印の位置が違う（中身 %d）", n)
		}
		n++
	}
	if n != 3 {
		t.Fatalf("中身の数 %d", n)
	}

	z := emit(t, "-format", "zip", "-members", "2", "-member-size", "500")
	if _, err := zip.NewReader(bytes.NewReader(z), int64(len(z))); err != nil {
		t.Fatal(err)
	}
	zd := emit(t, "-format", "zipdeflate", "-members", "2", "-member-size", "5000", "-fill", "zero")
	if zr, err := zip.NewReader(bytes.NewReader(zd), int64(len(zd))); err != nil || len(zr.File) != 2 || zr.File[0].Method != zip.Deflate {
		t.Fatalf("zipdeflate: %v", err)
	}
	gz := emit(t, "-format", "targz", "-members", "2", "-member-size", "5000", "-fill", "text")
	gr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(io.Discard, gr); err != nil {
		t.Fatal(err)
	}
}

// -total から中身の数が決まる。
func TestTotalDecidesMembers(t *testing.T) {
	b := emit(t, "-format", "tar", "-total", "10KB", "-member-size", "1KB")
	if want := int64(10*(512+1024) + 1024); int64(len(b)) != want {
		t.Fatalf("大きさ %d（期待 %d）", len(b), want)
	}
}

func TestBadArguments(t *testing.T) {
	for _, args := range [][]string{
		{"-mode", "other"},
		{"-marker", "somewhere"},
		{"-marker-at", "somewhere"},
		{"-mode", "emit", "-format", "rar"},
		{"-member-size", "xx"},
		{"-addr", "0.0.0.0:0"},
		{"-addr", "192.0.2.1:80"},
		{"-format", "tar", "-members", "1", "-member-size", "10", "-marker", "last"}, // 目印が入らない
		{"-format", "targz"}, // 圧縮した形は emit だけ
	} {
		var so, se bytes.Buffer
		if rc := run(args, &so, &se); rc == 0 {
			t.Fatalf("%v が通った", args)
		}
	}
}
