package fixture

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Image は、位置から決まるバイトでできた大きな入れ物。
type Image interface {
	Size() int64
	ReadAt(p []byte, off int64) (int, error)
	// Info は、入れ物の作りの説明（報告・試験用）。
	Info() Info
}

// Info は、入れ物の作り。
type Info struct {
	Format       string `json:"format"`
	Size         int64  `json:"size"`
	Members      int64  `json:"members"`
	MemberSize   int64  `json:"memberSize"`
	Fill         string `json:"fill"`
	MarkerMember int64  `json:"markerMember"` // 目印を置く中身の番号（0 から）。無ければ -1
	MarkerAt     int64  `json:"markerAt"`     // その中身の中の位置
	WideDir      bool   `json:"wideDir"`      // zip：目次・終端の記録が広い形（4GB を超える値の形）か
}

// Spec は、作る入れ物の決め。
type Spec struct {
	Format       string // "tar" か "zip"（無圧縮）
	Members      int64
	MemberSize   int64
	Fill         string
	MarkerMember int64 // 目印を置く中身の番号。-1 なら置かない
	MarkerAt     int64 // その中身の中の位置
	Marker       []byte
}

// New は、決めから入れ物を作る。
func New(s Spec) (Image, error) {
	if s.Members <= 0 || s.MemberSize < 0 {
		return nil, errors.New("members must be positive and member size must not be negative")
	}
	c, err := NewContent(s.Fill, s.Marker)
	if err != nil {
		return nil, err
	}
	if s.Fill == "" {
		s.Fill = FillRandom
	}
	if s.MarkerMember >= s.Members {
		return nil, errors.New("marker member is out of range")
	}
	if s.MarkerMember >= 0 {
		if s.MarkerAt < 0 || s.MarkerAt+int64(len(c.Marker())) > s.MemberSize {
			return nil, errors.New("marker does not fit in the member")
		}
	}
	switch s.Format {
	case "tar":
		return newTar(s, c)
	case "zip":
		return newZip(s, c)
	}
	return nil, errors.New("format must be tar or zip")
}

func (s Spec) markAt(i int64) int64 {
	if i == s.MarkerMember {
		return s.MarkerAt
	}
	return -1
}

func (s Spec) info(format string, size int64, wide bool) Info {
	return Info{Format: format, Size: size, Members: s.Members, MemberSize: s.MemberSize, Fill: s.Fill,
		MarkerMember: s.MarkerMember, MarkerAt: s.MarkerAt, WideDir: wide}
}

var le = binary.LittleEndian

// copyAt は、src の位置 rel 以降を p に写し、写した数を返す。
func copyAt(p []byte, src []byte, rel int64) int {
	return copy(p, src[rel:])
}

// ---- tar ----

type tarImage struct {
	spec   Spec
	c      *Content
	stride int64 // 中身1つ（ヘッダー＋中身＋詰め）
	body   int64 // 中身の詰めまでの大きさ
	total  int64
}

const tarBlock = 512

func newTar(s Spec, c *Content) (Image, error) {
	if s.MemberSize > 8589934591 {
		return nil, errors.New("tar member is larger than the header can hold")
	}
	body := (s.MemberSize + tarBlock - 1) / tarBlock * tarBlock
	stride := tarBlock + body
	return &tarImage{spec: s, c: c, stride: stride, body: body, total: s.Members*stride + 2*tarBlock}, nil
}

func (t *tarImage) Size() int64 { return t.total }
func (t *tarImage) Info() Info  { return t.spec.info("tar", t.total, false) }

func (t *tarImage) header(i int64) [tarBlock]byte {
	var h [tarBlock]byte
	copy(h[0:100], fmt.Sprintf("m%09d.bin", i))
	copy(h[100:108], "0000644\x00")
	copy(h[108:116], "0000000\x00")
	copy(h[116:124], "0000000\x00")
	copy(h[124:136], fmt.Sprintf("%011o\x00", t.spec.MemberSize))
	copy(h[136:148], "00000000000\x00")
	h[156] = '0'
	copy(h[257:263], "ustar\x00")
	copy(h[263:265], "00")
	copy(h[329:337], "0000000\x00")
	copy(h[337:345], "0000000\x00")
	for k := 148; k < 156; k++ {
		h[k] = ' '
	}
	var sum int
	for _, b := range h {
		sum += int(b)
	}
	copy(h[148:156], fmt.Sprintf("%06o\x00 ", sum))
	return h
}

func (t *tarImage) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	if off >= t.total {
		return 0, io.EOF
	}
	want := int64(len(p))
	if rest := t.total - off; want > rest {
		want = rest
	}
	var done int64
	for done < want {
		cur := off + done
		left := want - done
		dst := p[done:want]
		if cur >= t.spec.Members*t.stride {
			clear(dst)
			done = want
			break
		}
		k, rel := cur/t.stride, cur%t.stride
		var n int64
		switch {
		case rel < tarBlock:
			h := t.header(k)
			n = int64(copyAt(dst, h[:], rel))
		case rel < tarBlock+t.spec.MemberSize:
			n = min(left, tarBlock+t.spec.MemberSize-rel)
			t.c.Fill(dst[:n], rel-tarBlock, t.spec.markAt(k))
		default:
			n = min(left, t.stride-rel)
			clear(dst[:n])
		}
		done += n
	}
	if want < int64(len(p)) {
		return int(want), io.EOF
	}
	return int(want), nil
}

// ---- zip（無圧縮）----

type zipImage struct {
	spec      Spec
	c         *Content
	nameLen   int64
	wideSizes bool  // 中身の大きさが 4GB を超える（局所ヘッダーにも目次にも拡張欄）
	lh        int64 // 局所ヘッダーの長さ
	stride    int64
	m0        int64 // 位置が 4GB に収まる中身の数（目次の行が短い）
	c0, c1    int64 // 目次の行の長さ（短い・位置の拡張欄つき）
	cdStart   int64
	cdLen     int64
	tail      []byte
	total     int64
}

const (
	sigLocal   = 0x04034b50
	sigCentral = 0x02014b50
	sigEnd     = 0x06054b50
	sigEnd64   = 0x06064b50
	sigLoc64   = 0x07064b50
	max32      = 0xFFFFFFFF
)

func newZip(s Spec, c *Content) (Image, error) {
	z := &zipImage{spec: s, c: c}
	z.nameLen = int64(len(z.name(0)))
	z.wideSizes = s.MemberSize >= max32
	z.lh = 30 + z.nameLen
	if z.wideSizes {
		z.lh += 20
	}
	z.stride = z.lh + s.MemberSize
	z.c0 = 46 + z.nameLen
	extraSizes := int64(0)
	if z.wideSizes {
		z.c0 += 20
		extraSizes = 16
	}
	if extraSizes > 0 {
		z.c1 = z.c0 + 8
	} else {
		z.c1 = z.c0 + 12
	}
	z.m0 = min(s.Members, (max32+z.stride-1)/z.stride)
	z.cdStart = s.Members * z.stride
	z.cdLen = z.m0*z.c0 + (s.Members-z.m0)*z.c1
	need64 := s.Members >= 0xFFFF || z.cdStart >= max32 || z.cdLen >= max32
	var tail []byte
	if need64 {
		r := make([]byte, 56)
		le.PutUint32(r[0:], sigEnd64)
		le.PutUint64(r[4:], 44)
		le.PutUint16(r[12:], 45)
		le.PutUint16(r[14:], 45)
		le.PutUint64(r[24:], uint64(s.Members))
		le.PutUint64(r[32:], uint64(s.Members))
		le.PutUint64(r[40:], uint64(z.cdLen))
		le.PutUint64(r[48:], uint64(z.cdStart))
		l := make([]byte, 20)
		le.PutUint32(l[0:], sigLoc64)
		le.PutUint64(l[8:], uint64(z.cdStart+z.cdLen))
		le.PutUint32(l[16:], 1)
		e := make([]byte, 22)
		le.PutUint32(e[0:], sigEnd)
		le.PutUint16(e[8:], 0xFFFF)
		le.PutUint16(e[10:], 0xFFFF)
		le.PutUint32(e[12:], max32)
		le.PutUint32(e[16:], max32)
		tail = append(append(r, l...), e...)
	} else {
		e := make([]byte, 22)
		le.PutUint32(e[0:], sigEnd)
		le.PutUint16(e[8:], uint16(s.Members))
		le.PutUint16(e[10:], uint16(s.Members))
		le.PutUint32(e[12:], uint32(z.cdLen))
		le.PutUint32(e[16:], uint32(z.cdStart))
		tail = e
	}
	z.tail = tail
	z.total = z.cdStart + z.cdLen + int64(len(tail))
	return z, nil
}

func (z *zipImage) Size() int64 { return z.total }
func (z *zipImage) Info() Info {
	return z.spec.info("zip", z.total, z.m0 < z.spec.Members || z.cdLen >= max32 || z.cdStart >= max32 || z.spec.Members >= 0xFFFF)
}

func (z *zipImage) name(i int64) string { return fmt.Sprintf("f%09d.bin", i) }

func (z *zipImage) crc(i int64) uint32 { return z.c.CRC(z.spec.MemberSize, z.spec.markAt(i)) }

func (z *zipImage) size32() uint32 {
	if z.wideSizes {
		return max32
	}
	return uint32(z.spec.MemberSize)
}

func (z *zipImage) local(i int64) []byte {
	h := make([]byte, z.lh)
	le.PutUint32(h[0:], sigLocal)
	ver := uint16(20)
	extra := 0
	if z.wideSizes {
		ver, extra = 45, 20
	}
	le.PutUint16(h[4:], ver)
	le.PutUint16(h[12:], 0x0021) // 日付 1980-01-01
	le.PutUint32(h[14:], z.crc(i))
	le.PutUint32(h[18:], z.size32())
	le.PutUint32(h[22:], z.size32())
	le.PutUint16(h[26:], uint16(z.nameLen))
	le.PutUint16(h[28:], uint16(extra))
	copy(h[30:], z.name(i))
	if z.wideSizes {
		x := h[30+z.nameLen:]
		le.PutUint16(x[0:], 1)
		le.PutUint16(x[2:], 16)
		le.PutUint64(x[4:], uint64(z.spec.MemberSize))
		le.PutUint64(x[12:], uint64(z.spec.MemberSize))
	}
	return h
}

func (z *zipImage) central(i int64) []byte {
	off := i * z.stride
	wideOff := off >= max32
	n := z.c0
	if wideOff {
		n = z.c1
	}
	h := make([]byte, n)
	extraLen := 0
	if z.wideSizes {
		extraLen += 16
	}
	if wideOff {
		extraLen += 8
	}
	if extraLen > 0 {
		extraLen += 4
	}
	ver := uint16(20)
	if extraLen > 0 {
		ver = 45
	}
	le.PutUint32(h[0:], sigCentral)
	le.PutUint16(h[4:], ver)
	le.PutUint16(h[6:], ver)
	le.PutUint16(h[14:], 0x0021)
	le.PutUint32(h[16:], z.crc(i))
	le.PutUint32(h[20:], z.size32())
	le.PutUint32(h[24:], z.size32())
	le.PutUint16(h[28:], uint16(z.nameLen))
	le.PutUint16(h[30:], uint16(extraLen))
	if wideOff {
		le.PutUint32(h[42:], max32)
	} else {
		le.PutUint32(h[42:], uint32(off))
	}
	copy(h[46:], z.name(i))
	if extraLen > 0 {
		x := h[46+z.nameLen:]
		le.PutUint16(x[0:], 1)
		le.PutUint16(x[2:], uint16(extraLen-4))
		pos := 4
		if z.wideSizes {
			le.PutUint64(x[pos:], uint64(z.spec.MemberSize))
			le.PutUint64(x[pos+8:], uint64(z.spec.MemberSize))
			pos += 16
		}
		if wideOff {
			le.PutUint64(x[pos:], uint64(off))
		}
	}
	return h
}

func (z *zipImage) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	if off >= z.total {
		return 0, io.EOF
	}
	want := int64(len(p))
	if rest := z.total - off; want > rest {
		want = rest
	}
	var done int64
	for done < want {
		cur := off + done
		left := want - done
		dst := p[done:want]
		var n int64
		switch {
		case cur < z.cdStart:
			k, rel := cur/z.stride, cur%z.stride
			if rel < z.lh {
				n = int64(copyAt(dst, z.local(k), rel))
			} else {
				n = min(left, z.stride-rel)
				z.c.Fill(dst[:n], rel-z.lh, z.spec.markAt(k))
			}
		case cur < z.cdStart+z.cdLen:
			rel := cur - z.cdStart
			var k, in int64
			if rel < z.m0*z.c0 {
				k, in = rel/z.c0, rel%z.c0
			} else {
				r2 := rel - z.m0*z.c0
				k, in = z.m0+r2/z.c1, r2%z.c1
			}
			n = int64(copyAt(dst, z.central(k), in))
		default:
			n = int64(copyAt(dst, z.tail, cur-z.cdStart-z.cdLen))
		}
		done += n
	}
	if want < int64(len(p)) {
		return int(want), io.EOF
	}
	return int(want), nil
}
