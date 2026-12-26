package fixture_test

import (
	"archive/zip"
	"bytes"
	"context"
	"math/rand"
	"testing"

	"github.com/imperial-messenger/teratlas/internal/clamd"
	"github.com/imperial-messenger/teratlas/internal/fixture"
	"github.com/imperial-messenger/teratlas/internal/scan"
	"github.com/imperial-messenger/teratlas/internal/testutil"
)

func randZip(t *testing.T, sizes []int, markerIn int) []byte {
	t.Helper()
	rnd := rand.New(rand.NewSource(7))
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for i, n := range sizes {
		fw, err := w.CreateHeader(&zip.FileHeader{Name: string(rune('a' + i)), Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		b := make([]byte, n)
		rnd.Read(b)
		if i == markerIn {
			copy(b[n/2:], fixture.DefaultMarker)
		}
		if _, err := fw.Write(b); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// 範囲読みを並べた取り寄せでも、zip の「流す前に外す」は、外した中身のバイトを取り寄せずに飛ばし、
// 結果（外した数・検査した中身・目印）は、流しながら外したときと同じ。
func TestOmitEarlyZipSkipsFetchThroughParallelSource(t *testing.T) {
	for _, markerIn := range []int{-1, 2} {
		data := randZip(t, []int{80_000, 48_000_000, 80_000}, markerIn)
		img := bytesImage(data)
		var res [2]scan.Result
		var served [2]int64
		for i, early := range []bool{false, true} {
			srv, _ := startServer(t, img, fixture.ServerOptions{})
			h := scan.NewHTTPSource(context.Background(), srv.URL(1), img.Size(), fastFetch())
			ps := scan.NewParallelSource(h, 64<<10, 6)
			t.Cleanup(ps.Close)
			f := testutil.StartFakeClamd(t)
			res[i] = scan.Run(context.Background(), scan.Config{
				Source:            scan.NewCachedSource(ps, 4<<20, 8),
				Limits:            scan.Limits{MaxMemberBytes: 1_000_000},
				Engine:            clamd.New(f.Socket(), clamd.Options{ChunkBytes: 64 << 10}),
				ChunkBytes:        64 << 10,
				RangeBytes:        4 << 20, // 小さい読み用の覚えのブロック（4MiB）以上＝本番の流し読みと同じく、覚えを通さない
				Requests:          h.Requests,
				OmitOversizeEarly: early,
			})
			served[i] = srv.Stats().Bytes
		}
		late, early := res[0], res[1]
		wantInfected := markerIn >= 0
		if (early.Result == scan.ResultInfected) != wantInfected || (late.Result == scan.ResultInfected) != wantInfected {
			t.Fatalf("marker=%d：目印の見つけ方が違う: 流しながら %+v・流す前 %+v", markerIn, late, early)
		}
		if early.Reason != late.Reason || early.Stats.Members != late.Stats.Members {
			t.Fatalf("結果が違う: 流しながら %+v・流す前 %+v", late, early)
		}
		if !wantInfected {
			if early.Omitted == nil || early.Omitted.Oversize != 1 || early.Omitted.Other || early.Reason != scan.ReasonOversize {
				t.Fatalf("外した数が違う（歯抜けなどと誤って判定した）: %+v", early)
			}
			if late.Omitted == nil || *late.Omitted != *early.Omitted {
				t.Fatalf("外した数が違う: %+v / %+v", late.Omitted, early.Omitted)
			}
		}
		t.Logf("marker=%d：取り寄せたバイト 流しながら %d・流す前 %d（入れ物 %d）", markerIn, served[0], served[1], len(data))
		// 先頭・末尾の覚えのブロック（4MiB ずつ）と、先頭からの流し読みの1回（4MiB）ほどで済み、外した中身の大きさに比べない。
		if served[1] > 20<<20 || served[1]*3 > served[0] {
			t.Fatalf("飛ばした中身を取り寄せている: %d / %d", served[1], len(data))
		}
	}
}
