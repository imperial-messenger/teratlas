// Package fixture は、大きな入れ物（tar・zip）を、ディスクに置かずに作る部品。
//
// 入れ物のどの位置のバイトも、位置だけから決まる（読む前に全部を作らない）。
// 試験の目印は、自作の無害な並びだけを使う。
package fixture

import (
	"bytes"
	"errors"
	"hash/crc32"
	"math/rand"
	"sync"
)

// DefaultMarker は、試験の目印（自作の無害な並び）。
var DefaultMarker = []byte("TERATLAS-TEST-MARKER-0001")

const (
	tableBits = 20
	tableSize = 1 << tableBits
	tableMask = tableSize - 1
)

// 中身の埋め方。
const (
	FillRandom = "random" // 詰めにくい（圧縮されにくい）並び
	FillZero   = "zero"   // 全部 0（とてもよく圧縮される）
	FillText   = "text"   // 同じ行の繰り返し（よく圧縮される）
)

// Content は、中身1つ分のバイトを、位置から作る。
// 目印を置かない中身は、どれも同じ並びになる（CRC を中身ごとに数えなくてよい）。
type Content struct {
	table  []byte
	marker []byte

	mu   sync.Mutex
	crcs map[crcKey]uint32
}

type crcKey struct{ size, markAt int64 }

// NewContent は、fill（random・zero・text）で中身の素を作る。marker が空なら DefaultMarker。
func NewContent(fill string, marker []byte) (*Content, error) {
	if len(marker) == 0 {
		marker = DefaultMarker
	}
	t := make([]byte, tableSize)
	switch fill {
	case FillRandom, "":
		for seed := int64(1); ; seed++ {
			r := rand.New(rand.NewSource(seed))
			_, _ = r.Read(t)
			if !bytes.Contains(append(t[:len(t):len(t)], t[:len(marker)]...), marker) {
				break
			}
		}
	case FillZero:
	case FillText:
		line := []byte("teratlas fixture text line 0123456789 abcdefghijklmnopqrstuvwxyz\n")
		for i := 0; i < len(t); i += len(line) {
			copy(t[i:], line)
		}
	default:
		return nil, errors.New("fill must be random, zero or text")
	}
	return &Content{table: t, marker: marker, crcs: map[crcKey]uint32{}}, nil
}

// Marker は、目印の並び。
func (c *Content) Marker() []byte { return c.marker }

// Fill は、中身の位置 off から len(p) バイトを p に作る。markAt が 0 以上なら、その位置に目印を置く。
func (c *Content) Fill(p []byte, off, markAt int64) {
	pos := int(off & tableMask)
	for q := p; len(q) > 0; {
		n := copy(q, c.table[pos:])
		q = q[n:]
		pos = 0
	}
	if markAt < 0 {
		return
	}
	lo, hi := markAt, markAt+int64(len(c.marker))
	from, to := max(lo, off), min(hi, off+int64(len(p)))
	if from < to {
		copy(p[from-off:to-off], c.marker[from-lo:to-lo])
	}
}

// CRC は、大きさ size・目印の位置 markAt の中身の CRC-32。同じ組は1回だけ数える。
func (c *Content) CRC(size, markAt int64) uint32 {
	key := crcKey{size, markAt}
	c.mu.Lock()
	v, ok := c.crcs[key]
	c.mu.Unlock()
	if ok {
		return v
	}
	buf := make([]byte, 1<<20)
	var sum uint32
	for off := int64(0); off < size; {
		n := int64(len(buf))
		if rest := size - off; rest < n {
			n = rest
		}
		c.Fill(buf[:n], off, markAt)
		sum = crc32.Update(sum, crc32.IEEETable, buf[:n])
		off += n
	}
	c.mu.Lock()
	c.crcs[key] = sum
	c.mu.Unlock()
	return sum
}
