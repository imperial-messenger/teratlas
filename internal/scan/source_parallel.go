package scan

import (
	"context"
	"errors"
	"io"
	"sync"
)

// ParallelSource は、先頭から続けて読む大きい読みのとき、範囲読みを並べて先読みする Source。
//
//   - 並べるのは取り寄せだけ。ReadAt に返す中身は、いつも位置の順（先頭から切れ目なく）。
//   - 先読みで持つのは「並べる数 × 塊の大きさ」まで。使い終わった塊は、すぐ捨てて（入れ物を使い回して）次を出す。
//   - len(p) が塊の大きさ以上の読みだけを「流し読み」とみなす。それより小さい読み（目次・ヘッダーなどの飛んで読む所）は、
//     先読みを使わずにそのまま1本で取り寄せる。流し読みが続きの位置でなくなったとき（飛んだ・戻った）は、先読みを捨てる。
//   - 切れた・403（期限切れ）・503 のときの動き（切れた所から・新しい URL を待つ・やり直し）は、HTTPSource のまま。
//     先読みの塊が失敗したときは、その塊が読まれるときに、その失敗を返す（先に失敗を出さない）。
//
// ReadAt は、呼びが重なっても1本ずつ処理する。
type ParallelSource struct {
	h        *HTTPSource
	chunk    int64
	parallel int

	mu     sync.Mutex // ReadAt を1本ずつにする（流れの状態を守る）
	ctx    context.Context
	active bool
	anchor int64 // 流れの始まり（塊 0 の頭）
	base   int64 // まだ捨てていない一番手前の塊の番号
	slots  map[int64]*slot
	free   [][]byte
}

type slot struct {
	start  int64
	buf    []byte // 長さ＝この塊の大きさ（最後の塊だけ短い）
	cancel context.CancelFunc
	done   chan struct{}
	// 以下は done が閉じたあとに読む。
	n   int
	err error
	gen int64 // 失敗したときの URL の世代
}

// NewParallelSource は、h の読みを、chunk バイトずつ・同時に parallel 本まで並べて先読みする Source にする。
func NewParallelSource(h *HTTPSource, chunk int64, parallel int) *ParallelSource {
	if chunk < 1 {
		chunk = DefaultChunkBytes
	}
	if parallel < 1 {
		parallel = 1
	}
	return &ParallelSource{h: h, chunk: chunk, parallel: parallel, ctx: h.ctx, slots: map[int64]*slot{}}
}

func (p *ParallelSource) Size() int64 { return p.h.size }

// BindContext は、読みを止める合図に使う ctx に差し替える（読み始める前に呼ぶ）。
func (p *ParallelSource) BindContext(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ctx = ctx
	p.h.BindContext(ctx)
}

// Close は、先読みを全部捨てる（動いている要求を止めて、持っている塊を放す）。
func (p *ParallelSource) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.reset()
	p.free = nil
}

// held は、いま持っている塊の数（試験用）。
func (p *ParallelSource) held() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.slots)
}

func (p *ParallelSource) ReadAt(b []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	size := p.h.size
	if off >= size {
		return 0, io.EOF
	}
	want := len(b)
	if int64(want) > size-off {
		want = int(size - off)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.parallel <= 1 || int64(want) < p.chunk {
		return p.h.readAt(p.ctx, b, off) // 飛んで読む所は、先読みを使わず、そのまま
	}
	if !p.continues(off) {
		p.reset()
		p.active = true
		p.anchor = off
		p.base = 0
	}
	got := 0
	for got < want {
		pos := off + int64(got)
		idx := (pos - p.anchor) / p.chunk
		for b := p.base; b < idx; b++ { // 窓の中で先へ飛んだとき、手前の塊は捨てる
			p.drop(b)
		}
		if idx > p.base {
			p.base = idx
		}
		p.fill(idx)
		sl := p.slots[idx]
		select {
		case <-sl.done:
		case <-p.ctx.Done():
			return got, p.ctx.Err()
		}
		in := pos - sl.start
		take := min(int64(want-got), int64(len(sl.buf))-in)
		if in+take <= int64(sl.n) {
			copy(b[got:got+int(take)], sl.buf[in:in+take])
			got += int(take)
			if in+take == int64(len(sl.buf)) {
				p.drop(idx)
				p.base = idx + 1
				p.fill(p.base) // 次の塊を、すぐ出す
			}
			continue
		}
		// この塊は途中までしか読めていない（失敗）。読めた所までは渡す。
		if in < int64(sl.n) {
			m := int64(sl.n) - in
			copy(b[got:got+int(m)], sl.buf[in:in+m])
			got += int(m)
		}
		err := sl.err
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		if sl.gen != p.h.urlGen() && p.ctx.Err() == nil {
			// 失敗のあとで新しい URL が来ている。その塊を、新しい URL で取り直す。
			p.drop(idx)
			continue
		}
		p.reset()
		return got, err
	}
	p.fill(p.base)
	if got < len(b) {
		return got, io.EOF
	}
	return got, nil
}

// continues は、位置 off の読みが、いまの流れの続き（持っている塊の範囲の中）か。
func (p *ParallelSource) continues(off int64) bool {
	if !p.active {
		return false
	}
	lo := p.anchor + p.base*p.chunk
	hi := p.anchor + (p.base+int64(p.parallel))*p.chunk
	return off >= lo && off < hi
}

// fill は、塊 idx から parallel 個先まで、まだ出していない塊の要求を出す（ファイルの終わりまで）。
func (p *ParallelSource) fill(idx int64) {
	for i := idx; i < idx+int64(p.parallel); i++ {
		start := p.anchor + i*p.chunk
		if start >= p.h.size {
			return
		}
		if _, ok := p.slots[i]; ok {
			continue
		}
		p.launch(i, start)
	}
}

func (p *ParallelSource) launch(idx, start int64) {
	n := min(p.chunk, p.h.size-start)
	buf := p.takeBuf()[:n]
	ctx, cancel := context.WithCancel(p.ctx)
	sl := &slot{start: start, buf: buf, cancel: cancel, done: make(chan struct{})}
	p.slots[idx] = sl
	go func() {
		defer close(sl.done)
		sl.n, sl.err = p.h.readAt(ctx, buf, start)
		if sl.err != nil {
			sl.gen = p.h.urlGen()
		}
	}()
}

func (p *ParallelSource) takeBuf() []byte {
	if n := len(p.free); n > 0 {
		b := p.free[n-1]
		p.free = p.free[:n-1]
		return b
	}
	return make([]byte, p.chunk)
}

// drop は、塊 idx を捨てる。動いていれば止めて、終わるのを待ってから、入れ物を使い回しに戻す。
func (p *ParallelSource) drop(idx int64) {
	sl, ok := p.slots[idx]
	if !ok {
		return
	}
	delete(p.slots, idx)
	sl.cancel()
	<-sl.done
	if len(p.free) < p.parallel {
		p.free = append(p.free, sl.buf[:cap(sl.buf)])
	}
}

// reset は、流れと先読みを全部捨てる。
func (p *ParallelSource) reset() {
	for idx := range p.slots {
		p.drop(idx)
	}
	p.active = false
}
