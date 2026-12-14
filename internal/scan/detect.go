package scan

import (
	"bytes"
	"strconv"
	"strings"
)

// Format は、先頭の印から見分けた形式。拡張子は見ない。
type Format int

const (
	FormatPlain       Format = iota // 1本のファイルとして扱う
	FormatZip                       // zip
	FormatTar                       // tar
	FormatGz                        // gzip（tar.gz を含む）
	FormatUnsupported               // 印は分かるが開けない形式
)

// 見分けに読む先頭のバイト数。
const headBytes = 1024

func (f Format) String() string {
	switch f {
	case FormatZip:
		return "zip"
	case FormatTar:
		return "tar"
	case FormatGz:
		return "gz"
	case FormatUnsupported:
		return "unsupported"
	}
	return "plain"
}

var unsupportedMagics = [][]byte{
	{0x37, 0x7A, 0xBC, 0xAF, 0x27, 0x1C}, // 7z
	{'R', 'a', 'r', '!', 0x1A, 0x07},     // rar
	{0xFD, '7', 'z', 'X', 'Z', 0x00},     // xz
	{0x28, 0xB5, 0x2F, 0xFD},             // zstd
	{'P', 'K', 0x07, 0x08},               // 分割された zip
}

// Detect は、先頭の（最大 1024 バイトの）印から形式を見分ける。
func Detect(head []byte) Format {
	if len(head) >= 4 {
		if bytes.Equal(head[:4], []byte{'P', 'K', 0x03, 0x04}) || bytes.Equal(head[:4], []byte{'P', 'K', 0x05, 0x06}) {
			return FormatZip
		}
	}
	if len(head) >= 3 && head[0] == 0x1F && head[1] == 0x8B && head[2] == 0x08 {
		return FormatGz
	}
	for _, m := range unsupportedMagics {
		if bytes.HasPrefix(head, m) {
			return FormatUnsupported
		}
	}
	// bzip2：「BZh」＋1〜9＋ブロックの印
	if len(head) >= 10 && bytes.HasPrefix(head, []byte("BZh")) && head[3] >= '1' && head[3] <= '9' &&
		bytes.Equal(head[4:10], []byte{0x31, 0x41, 0x59, 0x26, 0x53, 0x59}) {
		return FormatUnsupported
	}
	if isTarHeader(head) {
		return FormatTar
	}
	return FormatPlain
}

// isTarHeader は、512 バイトのヘッダーの「ustar」と合計の検査で tar を見分ける。
func isTarHeader(b []byte) bool {
	if len(b) < 512 {
		return false
	}
	if !bytes.HasPrefix(b[257:], []byte("ustar")) {
		return false
	}
	field := strings.Trim(string(b[148:156]), "\x00 ")
	want, err := strconv.ParseUint(field, 8, 64)
	if err != nil {
		return false
	}
	var unsigned, signed int64
	for i := 0; i < 512; i++ {
		c := b[i]
		if i >= 148 && i < 156 {
			c = ' '
		}
		unsigned += int64(c)
		signed += int64(int8(c))
	}
	return uint64(unsigned) == want || (signed >= 0 && uint64(signed) == want)
}
