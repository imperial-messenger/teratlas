package scan_test

import (
	"testing"

	"github.com/imperial-messenger/teratlas/internal/scan"
)

func TestDetectByHeadBytes(t *testing.T) {
	tarHead := makeTar(t, []ent{{"a", fill(10), false}})[:512]
	cases := []struct {
		name string
		head []byte
		want scan.Format
	}{
		{"zip", []byte("PK\x03\x04rest"), scan.FormatZip},
		{"空の zip", []byte("PK\x05\x06rest"), scan.FormatZip},
		{"gz", []byte{0x1F, 0x8B, 0x08, 0}, scan.FormatGz},
		{"tar", tarHead, scan.FormatTar},
		{"分割された zip", []byte("PK\x07\x08...."), scan.FormatUnsupported},
		{"7z", []byte{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C, 0, 0}, scan.FormatUnsupported},
		{"rar", []byte("Rar!\x1a\x07\x00"), scan.FormatUnsupported},
		{"bz2", append([]byte("BZh9"), 0x31, 0x41, 0x59, 0x26, 0x53, 0x59), scan.FormatUnsupported},
		{"ふつうの文字", []byte("hello world"), scan.FormatPlain},
		{"BZh で始まる文字", []byte("BZh9 is just text"), scan.FormatPlain},
		{"空", nil, scan.FormatPlain},
		{"3バイト", []byte("PK\x03"), scan.FormatPlain},
	}
	for _, c := range cases {
		if got := scan.Detect(c.head); got != c.want {
			t.Errorf("%s: %v（期待 %v）", c.name, got, c.want)
		}
	}
}

func TestDetectTarNeedsValidChecksum(t *testing.T) {
	h := makeTar(t, []ent{{"a", fill(10), false}})[:512]
	h[0] ^= 0xFF
	if scan.Detect(h) != scan.FormatPlain {
		t.Fatal("合計が合わないヘッダーは tar と見なさない")
	}
}
