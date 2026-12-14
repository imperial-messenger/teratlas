package scan_test

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// 外側の中身（無圧縮の zip）の CRC だけを書き換える：外側の目次の値と、中身の直後のデータ記述子の値の両方。
// 内側の zip は無傷なので、内側だけを見ると clean に見える。
func breakOuterCRC(t *testing.T, outer []byte) []byte {
	t.Helper()
	out := append([]byte(nil), outer...)
	cd := bytes.LastIndex(out, []byte{'P', 'K', 1, 2})
	if cd < 16 || !bytes.Equal(out[cd-16:cd-12], []byte{'P', 'K', 7, 8}) {
		t.Fatalf("外側のデータ記述子の位置が合わない")
	}
	bad := binary.LittleEndian.Uint32(out[cd+16:]) ^ 0xdeadbeef
	binary.LittleEndian.PutUint32(out[cd+16:], bad)
	binary.LittleEndian.PutUint32(out[cd-12:], bad)
	return out
}

// 窓で開く入れ物（無圧縮の中の zip）でも、外側の中身の CRC が合わなければ clean にしない。
func TestWindowedMemberCRCIsChecked(t *testing.T) {
	inner := makeZip(t, []ent{{"x", fill(300), false}})
	good := makeZip(t, []ent{{"in.zip", inner, true}})
	wantResult(t, run(t, good), "clean", "")

	bad := breakOuterCRC(t, good)
	res := run(t, bad)
	if res.Result == "clean" {
		t.Fatalf("外側の CRC が合わないのに clean になった")
	}
	wantResult(t, res, "skipped_archive", "unreadable")
}

// 同じ壊れ方でも、内側に目印があれば infected が勝つ。
func TestWindowedMemberCRCBadStillFindsMarker(t *testing.T) {
	inner := makeZip(t, []ent{{"x", withMarker(10, 10), false}})
	bad := breakOuterCRC(t, makeZip(t, []ent{{"in.zip", inner, true}}))
	wantResult(t, run(t, bad), "infected", "")
}
