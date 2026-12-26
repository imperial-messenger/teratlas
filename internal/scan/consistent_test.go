package scan_test

import (
	"archive/tar"
	"bytes"
	"context"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/imperial-messenger/teratlas/internal/scan"
)

// この試験は、壊れた（標準の道具が読めない）入れ物や、型の違う中身が clean にならないことを確かめる。

func init() {
	extraFuzzSeeds = append(extraFuzzSeeds,
		func(t testing.TB) []byte { return makeOddZip(t, false, withMarker(10, 10)) },
		func(t testing.TB) []byte { return makeTarTyped(t, tar.TypeCont, withMarker(10, 10)) },
	)
}

var consistentLimits = scan.Limits{MaxMembers: 50, MaxExpandedBytes: 1 << 20, MaxMemberBytes: 1 << 16, OverallMs: 5000}

func runMemOnly(data []byte, early bool, lim scan.Limits) scan.Result {
	return scan.Run(context.Background(), scan.Config{
		Source: newMem(data), Limits: lim, Engine: memEngine{}, ChunkBytes: 512, ProgressEvery: time.Hour,
		OmitOversizeEarly: early,
	})
}

// loadCorpus は、Go の fuzz の入力の形式（1行目が版・2行目が []byte(...)）のファイルを読む。
func loadCorpus(t testing.TB, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	if len(lines) < 2 {
		t.Fatalf("形式が違う: %s", path)
	}
	l := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(lines[1]), "[]byte("), ")")
	s, err := strconv.Unquote(l)
	if err != nil {
		t.Fatal(err)
	}
	return []byte(s)
}

// makeOddZip は、標準の道具が読めない形の zip（ほかに普通の中身が1つ）。
func makeOddZip(t testing.TB, store bool, data []byte) []byte {
	t.Helper()
	z := makeZip(t, []ent{{"dx", data, store}, {"f", fill(10), false}})
	return patchAll(z, 30, 46, func(p []byte) {
		if p[0] == 'd' && p[1] == 'x' {
			p[1] = '/'
		}
	})
}

func makeTarTyped(t testing.TB, typeflag byte, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := tar.NewWriter(&buf)
	if err := w.WriteHeader(&tar.Header{Name: "a", Mode: 0o644, Size: int64(len(data)), Typeflag: typeflag, Format: tar.FormatUSTAR}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// 壊れた入れ子は clean にならない（fuzz が見つけた入力）。
func TestBrokenNestedNotClean(t *testing.T) {
	data := loadCorpus(t, "testdata/fuzz/FuzzScan/broken_nested_not_clean")
	if stdlibAcceptsNested(data, 1) {
		t.Fatal("この入力は、標準の道具が読めないはず")
	}
	for _, early := range []bool{false, true} {
		for _, depth := range []int{0, 3} {
			lim := consistentLimits
			lim.MaxDepth = depth
			res := runMemOnly(data, early, lim)
			if res.Result != scan.ResultSkipped || res.Reason != scan.ReasonUnreadable {
				t.Fatalf("early=%v depth=%d: result=%q reason=%q（期待 skipped_archive unreadable）", early, depth, res.Result, res.Reason)
			}
		}
	}
}

// 読み方が分かれる中身のある zip は clean にならない。中身は今までどおり流す（見つかれば infected）。
func TestOddZipNotClean(t *testing.T) {
	for _, store := range []bool{false, true} {
		for _, early := range []bool{false, true} {
			plain := makeOddZip(t, store, fill(40))
			if stdlibAcceptsNested(plain, 0) {
				t.Fatal("この入力は、標準の道具が読めないはず")
			}
			res := runMemOnly(plain, early, consistentLimits)
			if res.Result != scan.ResultSkipped || res.Reason != scan.ReasonUnreadable {
				t.Fatalf("store=%v early=%v: result=%q reason=%q（期待 skipped_archive unreadable）", store, early, res.Result, res.Reason)
			}
			res = runMemOnly(makeOddZip(t, store, withMarker(10, 10)), early, consistentLimits)
			if res.Result != scan.ResultInfected {
				t.Fatalf("store=%v early=%v: 目印のある中身が infected にならない: %q", store, early, res.Result)
			}
			// 入れ子の中でも同じ（圧縮した入れ子・無圧縮の入れ子）。
			for _, outerStore := range []bool{false, true} {
				outer := makeZip(t, []ent{{"in.zip", plain, outerStore}})
				res := runMemOnly(outer, early, consistentLimits)
				if res.Result == scan.ResultClean {
					t.Fatalf("store=%v outerStore=%v early=%v: 入れ子の中で clean になった", store, outerStore, early)
				}
			}
		}
	}
}

// 空のフォルダーの項目は、今までどおり clean。
func TestEmptyDirEntryStillClean(t *testing.T) {
	z := makeZip(t, []ent{{"d/", nil, true}, {"d/f", fill(30), false}})
	if res := runMemOnly(z, false, consistentLimits); res.Result != scan.ResultClean {
		t.Fatalf("result=%q reason=%q（期待 clean）", res.Result, res.Reason)
	}
}

// tar は、型によらず、中身が出てくる物は全部流す。
func TestTarEntryTypesScanned(t *testing.T) {
	for _, tf := range []byte{tar.TypeReg, tar.TypeCont, 'D', 'V', 'M', 'N', '9'} {
		for _, early := range []bool{false, true} {
			if res := runMemOnly(makeTarTyped(t, tf, withMarker(10, 10)), early, consistentLimits); res.Result != scan.ResultInfected {
				t.Fatalf("型 %q early=%v: 目印のある中身が infected にならない: %q", tf, early, res.Result)
			}
			if res := runMemOnly(makeTarTyped(t, tf, fill(40)), early, consistentLimits); res.Result != scan.ResultClean {
				t.Fatalf("型 %q early=%v: result=%q reason=%q（期待 clean）", tf, early, res.Result, res.Reason)
			}
			// 圧縮した tar でも同じ。
			if res := runMemOnly(makeGz(t, makeTarTyped(t, tf, withMarker(10, 10))), early, consistentLimits); res.Result != scan.ResultInfected {
				t.Fatalf("tar.gz 型 %q early=%v: 目印のある中身が infected にならない: %q", tf, early, res.Result)
			}
			// 1つの上限を超える中身は、型によらず外した数に入る。
			small := consistentLimits
			small.MaxMemberBytes = 8
			res := runMemOnly(makeTarTyped(t, tf, fill(40)), early, small)
			if res.Result != scan.ResultSkipped || res.Reason != scan.ReasonOversize || res.Omitted == nil || res.Omitted.Oversize != 1 {
				t.Fatalf("型 %q early=%v: 上限超えが外した数に入らない: %+v", tf, early, res)
			}
		}
	}
}

// 中身の出ない型（リンク・フォルダー）は、今までどおり clean。
func TestTarHeaderOnlyTypesStillClean(t *testing.T) {
	for _, tf := range []byte{tar.TypeSymlink, tar.TypeDir, tar.TypeLink} {
		var buf bytes.Buffer
		w := tar.NewWriter(&buf)
		if err := w.WriteHeader(&tar.Header{Name: "a", Linkname: "b", Mode: 0o644, Typeflag: tf, Format: tar.FormatUSTAR}); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		if res := runMemOnly(buf.Bytes(), false, consistentLimits); res.Result != scan.ResultClean {
			t.Fatalf("型 %q: result=%q reason=%q（期待 clean）", tf, res.Result, res.Reason)
		}
	}
}
