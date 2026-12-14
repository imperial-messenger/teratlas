// Package testutil は、試験用の道具（まねの clamd など）。本物の検査エンジンは使わない。
package testutil

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Marker は、試験用に自作した無害な並び。本物のウイルスの印ではない。
var Marker = []byte("TERATLAS-TEST-MARKER-0001")

// FakeClamd は、目印の並びを見つけたら FOUND を返す、まねの clamd。
type FakeClamd struct {
	Detection     string        // FOUND の名前（初期値 Test.TerAtlas.Marker）
	MaxStream     int64         // 0 でなければ、これを超えた流れに上限超えの ERROR を返す
	DieAfter      int64         // 0 でなければ、このバイト数を受けたら返事なしで切る
	DelayPerChunk time.Duration // かたまりごとの遅れ
	Reply         string        // 空でなければ、流れの終わりにこの返事を返す
	// ScanPerMiB は、流れが終わってから返事を返すまでの時間を、受けた大きさ（MiB）に比例して待つ（0 なら待たない）。
	// 本物の clamd が、流れを受け終えてから調べる動きの模擬（その間、読み手は答えを待つ）。
	ScanPerMiB time.Duration

	ln      net.Listener
	dir     string
	path    string
	mu      sync.Mutex
	dieOn   map[int64]bool // 何番目の INSTREAM を途中で切るか（1 から数える）
	gone    bool           // 切ったあと、戻ってこない（つながらなくなる）
	conns   map[net.Conn]struct{}
	Streams atomic.Int64 // 受けた INSTREAM の数
	Bytes   atomic.Int64 // 受けたバイトの合計
}

// StartFakeClamd は、まねの clamd を起動する。試験の終わりに止まる。
func StartFakeClamd(t testing.TB) *FakeClamd {
	t.Helper()
	// Unix ソケットの道は短くないと使えないので、短い置き場を使う。
	dir, err := os.MkdirTemp("", "rn")
	if err != nil {
		t.Fatal(err)
	}
	f := &FakeClamd{Detection: "Test.TerAtlas.Marker", dir: dir, path: filepath.Join(dir, "s"), conns: map[net.Conn]struct{}{}}
	ln, err := net.Listen("unix", f.path)
	if err != nil {
		_ = os.RemoveAll(dir)
		t.Fatal(err)
	}
	f.ln = ln
	go f.serve()
	t.Cleanup(f.Stop)
	return f
}

// DieOn は、n 番目（1 から数える）の INSTREAM を、最初のかたまり（空の中身なら終わりの印）を受けたところで、
// 返事なしで切るようにする。gone が真なら、切ったあと、まねの clamd は戻らない（Ping もつながらない）。
func (f *FakeClamd) DieOn(gone bool, n ...int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dieOn == nil {
		f.dieOn = map[int64]bool{}
	}
	for _, i := range n {
		f.dieOn[i] = true
	}
	f.gone = gone
}

func (f *FakeClamd) shouldDie(seq int64) (die, gone bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.dieOn[seq], f.gone
}

// Socket は、ソケットの道。
func (f *FakeClamd) Socket() string { return f.path }

// Stop は、まねの clamd を止める（つながらなくなる）。
func (f *FakeClamd) Stop() {
	_ = f.ln.Close()
	f.mu.Lock()
	for c := range f.conns {
		_ = c.Close()
	}
	f.mu.Unlock()
	_ = os.RemoveAll(f.dir)
}

func (f *FakeClamd) serve() {
	for {
		c, err := f.ln.Accept()
		if err != nil {
			return
		}
		f.mu.Lock()
		f.conns[c] = struct{}{}
		f.mu.Unlock()
		go f.handle(c)
	}
}

func (f *FakeClamd) handle(c net.Conn) {
	defer func() {
		_ = c.Close()
		f.mu.Lock()
		delete(f.conns, c)
		f.mu.Unlock()
	}()
	cmd := make([]byte, 0, 16)
	var b [1]byte
	for {
		if _, err := c.Read(b[:]); err != nil {
			return
		}
		if b[0] == 0 {
			break
		}
		cmd = append(cmd, b[0])
	}
	switch string(cmd) {
	case "zPING":
		_, _ = c.Write([]byte("PONG\x00"))
	case "zINSTREAM":
		f.instream(c)
	}
}

func (f *FakeClamd) instream(c net.Conn) {
	seq := f.Streams.Add(1)
	die, gone := f.shouldDie(seq)
	cut := func() {
		if gone {
			f.Stop()
		}
	}
	var total int64
	found := false
	var tail []byte
	overflow := false
	for {
		var hdr [4]byte
		if _, err := io.ReadFull(c, hdr[:]); err != nil {
			return
		}
		n := int64(binary.BigEndian.Uint32(hdr[:]))
		if n == 0 {
			if die {
				cut()
				return
			}
			break
		}
		buf := make([]byte, n)
		if _, err := io.ReadFull(c, buf); err != nil {
			return
		}
		if die {
			cut()
			return
		}
		if f.DelayPerChunk > 0 {
			time.Sleep(f.DelayPerChunk)
		}
		total += n
		f.Bytes.Add(n)
		if f.DieAfter > 0 && total >= f.DieAfter {
			return
		}
		if f.MaxStream > 0 && total > f.MaxStream {
			overflow = true
			break
		}
		window := append(tail, buf...)
		if bytes.Contains(window, Marker) {
			found = true
		}
		if len(window) >= len(Marker) {
			tail = append([]byte(nil), window[len(window)-len(Marker)+1:]...)
		} else {
			tail = window
		}
	}
	if f.ScanPerMiB > 0 && !overflow {
		time.Sleep(time.Duration(float64(total) / float64(1<<20) * float64(f.ScanPerMiB)))
	}
	switch {
	case overflow:
		_, _ = c.Write([]byte("INSTREAM size limit exceeded. ERROR\x00"))
	case f.Reply != "":
		_, _ = c.Write([]byte(f.Reply + "\x00"))
	case found:
		_, _ = c.Write([]byte("stream: " + f.Detection + " FOUND\x00"))
	default:
		_, _ = c.Write([]byte("stream: OK\x00"))
	}
}
