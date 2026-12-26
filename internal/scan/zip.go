package scan

import (
	"bufio"
	"compress/flate"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"sort"
)

// zip は全部、同じ道で開く：末尾の記録→目次→局所ヘッダーの順に、先頭から1本で流し読み。
// 目次を読まずに「PK」を探していくことはしない。

const (
	sigLocal      = 0x04034b50
	sigCentral    = 0x02014b50
	sigEnd        = 0x06054b50
	sigDescriptor = 0x08074b50
	sigEndRec     = 0x06064b50 // 値が上限のとき、別に置かれる終端の記録
	sigEndLoc     = 0x07064b50 // その記録の場所を指す20バイト
)

var le = binary.LittleEndian

type zipEntry struct {
	flags, method uint16
	crc           uint32
	csize, usize  uint64
	lhoff         uint64
	dirName       bool // 名前の終わりが「/」
}

var errBadMember = errors.New("bad member")

func (st *state) scanZip(ra io.ReaderAt, size int64, depth int) error {
	ents, cdOff, err := st.readZipDir(ra, size)
	if err != nil {
		return err
	}
	return st.walkZip(ra, ents, cdOff, depth)
}

// readZipDir は、末尾の記録と目次を読み、局所ヘッダーの位置の順に並べた一覧を返す。
func (st *state) readZipDir(ra io.ReaderAt, size int64) ([]zipEntry, int64, error) {
	const endLen = 22
	if size < endLen {
		return nil, 0, skip(ReasonUnreadable)
	}
	n := int64(65535 + endLen)
	if n > size {
		n = size
	}
	buf := make([]byte, n)
	if err := readFullAt(ra, buf, size-n); err != nil {
		return nil, 0, err
	}
	idx := -1
	for i := len(buf) - endLen; i >= 0; i-- {
		if le.Uint32(buf[i:]) == sigEnd && i+endLen+int(le.Uint16(buf[i+20:])) == len(buf) {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, 0, skip(ReasonUnreadable)
	}
	endPos := size - n + int64(idx)
	if le.Uint16(buf[idx+4:]) != 0 || le.Uint16(buf[idx+6:]) != 0 {
		return nil, 0, skip(ReasonUnsupportedFormat) // 分割された入れ物
	}
	count := uint64(le.Uint16(buf[idx+10:]))
	cdSize := uint64(le.Uint32(buf[idx+12:]))
	cdOff := uint64(le.Uint32(buf[idx+16:]))
	tailStart := uint64(endPos) // 目次の後ろに続く記録の始まり

	if count == 0xFFFF || cdSize == 0xFFFFFFFF || cdOff == 0xFFFFFFFF {
		// 値が上限のときは、直前の20バイトが指す記録から読む。
		if endPos < 20+56 {
			return nil, 0, skip(ReasonUnreadable)
		}
		var loc [20]byte
		if err := readFullAt(ra, loc[:], endPos-20); err != nil {
			return nil, 0, err
		}
		if le.Uint32(loc[:]) != sigEndLoc || le.Uint32(loc[4:]) != 0 || le.Uint32(loc[16:]) != 1 {
			return nil, 0, skip(ReasonUnreadable)
		}
		recOff := le.Uint64(loc[8:])
		if recOff > uint64(endPos-20-56) {
			return nil, 0, skip(ReasonUnreadable)
		}
		var rec [56]byte
		if err := readFullAt(ra, rec[:], int64(recOff)); err != nil {
			return nil, 0, err
		}
		recSize := le.Uint64(rec[4:])
		if le.Uint32(rec[:]) != sigEndRec || recSize < 44 || recSize > uint64(size) {
			return nil, 0, skip(ReasonUnreadable)
		}
		if le.Uint32(rec[16:]) != 0 || le.Uint32(rec[20:]) != 0 {
			return nil, 0, skip(ReasonUnsupportedFormat)
		}
		count, cdSize, cdOff = le.Uint64(rec[32:]), le.Uint64(rec[40:]), le.Uint64(rec[48:])
		recEnd := recOff + 12 + recSize
		switch {
		case recEnd > uint64(endPos-20):
			return nil, 0, skip(ReasonUnreadable)
		case recEnd < uint64(endPos-20):
			st.out.addSkip(ReasonUnscannedGap)
		}
		tailStart = recOff
	}

	if cdOff > uint64(size) || cdSize > uint64(size) {
		return nil, 0, skip(ReasonUnreadable)
	}
	cdEnd := cdOff + cdSize
	switch {
	case cdEnd > tailStart:
		return nil, 0, skip(ReasonUnreadable)
	case cdEnd < tailStart:
		st.out.addSkip(ReasonUnscannedGap)
	}
	if count > uint64(st.lim.MaxMembers) {
		return nil, 0, skipGlobal(ReasonTooMany)
	}
	if int64(cdSize) > st.lim.MaxDirBytes || count*46 > cdSize {
		return nil, 0, skip(ReasonUnreadable)
	}

	cd := make([]byte, cdSize)
	if err := readFullAt(ra, cd, int64(cdOff)); err != nil {
		return nil, 0, err
	}
	ents := make([]zipEntry, 0, count)
	pos := 0
	for i := uint64(0); i < count; i++ {
		if pos+46 > len(cd) || le.Uint32(cd[pos:]) != sigCentral {
			return nil, 0, skip(ReasonUnreadable)
		}
		e := zipEntry{
			flags:  le.Uint16(cd[pos+8:]),
			method: le.Uint16(cd[pos+10:]),
			crc:    le.Uint32(cd[pos+16:]),
			csize:  uint64(le.Uint32(cd[pos+20:])),
			usize:  uint64(le.Uint32(cd[pos+24:])),
			lhoff:  uint64(le.Uint32(cd[pos+42:])),
		}
		nl, el, cl := int(le.Uint16(cd[pos+28:])), int(le.Uint16(cd[pos+30:])), int(le.Uint16(cd[pos+32:]))
		disk := uint32(le.Uint16(cd[pos+34:]))
		next := pos + 46 + nl + el + cl
		if next > len(cd) {
			return nil, 0, skip(ReasonUnreadable)
		}
		e.dirName = nl > 0 && cd[pos+46+nl-1] == '/'
		extra := cd[pos+46+nl : pos+46+nl+el]
		if e.usize == 0xFFFFFFFF || e.csize == 0xFFFFFFFF || e.lhoff == 0xFFFFFFFF || disk == 0xFFFF {
			var err error
			disk, err = fillWide(&e, disk, extra)
			if err != nil {
				return nil, 0, err
			}
		}
		if disk != 0 {
			return nil, 0, skip(ReasonUnsupportedFormat)
		}
		if e.lhoff+30 > cdOff || e.csize > cdOff {
			return nil, 0, skip(ReasonUnreadable)
		}
		ents = append(ents, e)
		pos = next
	}
	if pos != len(cd) {
		return nil, 0, skip(ReasonUnreadable)
	}
	sort.SliceStable(ents, func(i, j int) bool { return ents[i].lhoff < ents[j].lhoff })
	return ents, int64(cdOff), nil
}

// fillWide は、上限の値になっている項目を、拡張欄（識別子 1）から順に取り出して埋める。
func fillWide(e *zipEntry, disk uint32, extra []byte) (uint32, error) {
	needUS, needCS, needLO, needDK := e.usize == 0xFFFFFFFF, e.csize == 0xFFFFFFFF, e.lhoff == 0xFFFFFFFF, disk == 0xFFFF
	for len(extra) >= 4 {
		id, l := le.Uint16(extra), int(le.Uint16(extra[2:]))
		if 4+l > len(extra) {
			return 0, skip(ReasonUnreadable)
		}
		data := extra[4 : 4+l]
		extra = extra[4+l:]
		if id != 1 {
			continue
		}
		take8 := func() (uint64, bool) {
			if len(data) < 8 {
				return 0, false
			}
			v := le.Uint64(data)
			data = data[8:]
			return v, true
		}
		var ok bool
		if needUS {
			if e.usize, ok = take8(); !ok {
				return 0, skip(ReasonUnreadable)
			}
		}
		if needCS {
			if e.csize, ok = take8(); !ok {
				return 0, skip(ReasonUnreadable)
			}
		}
		if needLO {
			if e.lhoff, ok = take8(); !ok {
				return 0, skip(ReasonUnreadable)
			}
		}
		if needDK {
			if len(data) < 4 {
				return 0, skip(ReasonUnreadable)
			}
			disk = le.Uint32(data)
		}
		return disk, nil
	}
	return 0, skip(ReasonUnreadable) // 必要な値が見つからない
}

// memberReader は、展開した流れの大きさと CRC を、目次の値と数えて確かめる。
type memberReader struct {
	r     io.Reader
	want  uint64
	crc   uint32
	got   uint64
	wantC uint32
	eof   bool
}

func (m *memberReader) Read(p []byte) (int, error) {
	if m.eof {
		return 0, io.EOF
	}
	// 申告より多く出たら、すぐ止める（申告が嘘）。
	if rest := m.want - m.got; uint64(len(p)) > rest+1 {
		p = p[:rest+1]
	}
	n, err := m.r.Read(p)
	m.got += uint64(n)
	m.crc = crc32.Update(m.crc, crc32.IEEETable, p[:n])
	if m.got > m.want {
		return n, errBadMember
	}
	if err == io.EOF {
		if m.got != m.want || m.crc != m.wantC {
			return n, errBadMember
		}
		m.eof = true
	}
	return n, err
}

// crcWindow は、窓（無圧縮の中の zip の範囲）の読みを、先頭から切れ目なく進んだ分だけ数えて CRC を作る。
// 読み直し（前の位置への読み）では数えを進めない。最後に verify が、読まれなかった残りを読み足して確かめる。
type crcWindow struct {
	ra   io.ReaderAt
	size int64
	next int64
	crc  uint32
}

func (w *crcWindow) ReadAt(p []byte, off int64) (int, error) {
	n, err := w.ra.ReadAt(p, off)
	if n > 0 && off <= w.next && off+int64(n) > w.next {
		w.crc = crc32.Update(w.crc, crc32.IEEETable, p[w.next-off:n])
		w.next = off + int64(n)
	}
	return n, err
}

func (w *crcWindow) verify(want uint32) error {
	buf := make([]byte, 64<<10)
	for w.next < w.size {
		n := int64(len(buf))
		if rest := w.size - w.next; rest < n {
			n = rest
		}
		got, err := w.ReadAt(buf[:n], w.next)
		if got == 0 {
			if err == nil || err == io.EOF {
				return skip(ReasonUnreadable)
			}
			return err
		}
	}
	if w.crc != want {
		return skip(ReasonUnreadable)
	}
	return nil
}

func (st *state) walkZip(ra io.ReaderAt, ents []zipEntry, cdOff int64, depth int) error {
	newBr := func(from int64) *bufio.Reader {
		return bufio.NewReaderSize(io.NewSectionReader(ra, from, cdOff-from), st.streamBuf(cdOff-from))
	}
	br := newBr(0)
	pos := int64(0)
	var inner *bufio.Reader
	var fr io.ReadCloser
	mr := &memberReader{}

	for i := range ents {
		e := &ents[i]
		if err := st.ctx.Err(); err != nil {
			return err
		}
		lo := int64(e.lhoff)
		if lo < pos {
			return skip(ReasonUnreadable) // 重なっている
		}
		if lo > pos {
			st.out.addSkip(ReasonUnscannedGap)
			if err := discard(br, lo-pos); err != nil {
				return err
			}
			pos = lo
		}
		// この中身1つを流す。検査エンジンが途中で止まったら、局所ヘッダーの位置から読み直して、2回までやり直す。
		step := func() error {
			var h [30]byte
			if _, err := io.ReadFull(br, h[:]); err != nil {
				return err
			}
			if le.Uint32(h[:]) != sigLocal {
				return skip(ReasonUnreadable)
			}
			lflags, lmethod := le.Uint16(h[6:]), le.Uint16(h[8:])
			if lmethod != e.method || lflags&1 != e.flags&1 {
				return skip(ReasonUnreadable)
			}
			if lflags&8 == 0 {
				lcrc, lcs, lus := le.Uint32(h[14:]), le.Uint32(h[18:]), le.Uint32(h[22:])
				if lcrc != e.crc || (uint64(lcs) != e.csize && lcs != 0xFFFFFFFF) || (uint64(lus) != e.usize && lus != 0xFFFFFFFF) {
					return skip(ReasonUnreadable)
				}
			}
			hdrLen := 30 + int64(le.Uint16(h[26:])) + int64(le.Uint16(h[28:]))
			if err := discard(br, hdrLen-30); err != nil {
				return err
			}
			dataStart := pos + hdrLen
			csize := int64(e.csize)
			if dataStart+csize > cdOff {
				return skip(ReasonUnreadable)
			}
			if n := st.c.members.Add(1); n > st.lim.MaxMembers {
				return skipGlobal(ReasonTooMany)
			}

			if e.dirName && e.usize != 0 {
				// 読み方が分かれる形。中身は流すが、clean にはしない。
				st.out.addSkip(ReasonUnreadable)
			}

			windowed := false
			switch {
			case e.flags&(1|1<<6|1<<13) != 0:
				st.out.addSkip(ReasonEncrypted)
				if err := discard(br, csize); err != nil {
					return err
				}
			case e.method != 0 && e.method != 8:
				st.out.addSkip(ReasonUnsupportedMethod)
				if err := discard(br, csize); err != nil {
					return err
				}
			case e.method == 0 && e.usize != e.csize:
				return skip(ReasonUnreadable)
			case st.cfg.OmitOversizeEarly && e.usize > uint64(st.maxMember):
				// 目次の大きさで、1つの上限を超えると分かる中身。流さずに数え、バイトも取り寄せずに、
				// 中身の後ろから読み口を作り直す（読み捨てると、その分を取り寄せてしまう）。
				st.out.addSkip(ReasonOversize)
				st.c.skipped.Add(csize)
				br = newBr(dataStart + csize)
			case e.csize == 0 && e.usize == 0:
				// 空の中身（フォルダーなど）。流す物は無い。
			default:
				if e.method == 0 && depth+1 <= st.lim.MaxDepth && csize >= 4 {
					// 無圧縮の中の zip は、その範囲だけを窓で読む（コピーしない）。
					head, _ := br.Peek(int(min(int64(headBytes), csize)))
					if Detect(head) == FormatZip {
						win := &crcWindow{ra: io.NewSectionReader(ra, dataStart, csize), size: csize}
						st.noteDepth(depth + 1)
						err := st.classify(st.scanZip(win, csize, depth+1))
						if err == errInfected {
							return err
						}
						if err := st.nestedResult(err); err != nil {
							return err
						}
						if err == nil {
							// 窓で読んだ中身も、外側の目次の CRC と合うことを確かめる（合わなければ clean にしない）。
							if verr := win.verify(e.crc); verr != nil {
								return st.classify(verr)
							}
						}
						windowed = true
						br = newBr(dataStart + csize)
					}
				}
				if !windowed {
					if err := st.zipMember(br, e, csize, depth, &inner, &fr, mr); err != nil {
						return err
					}
				}
			}
			pos = dataStart + csize

			if e.flags&8 != 0 {
				n, err := readDescriptor(br, e)
				if err != nil {
					return err
				}
				pos += n
			}
			return nil
		}
		if err := st.retryLoop(step, func() error {
			br = newBr(lo)
			pos = lo
			return nil
		}); err != nil {
			return err
		}
	}
	switch {
	case pos > cdOff:
		return skip(ReasonUnreadable)
	case pos < cdOff:
		st.out.addSkip(ReasonUnscannedGap)
	}
	return nil
}

// zipMember は、中身1つを展開しながら流す。使い終わりには、圧縮された全部のバイトを読み切る。
func (st *state) zipMember(br *bufio.Reader, e *zipEntry, csize int64, depth int, inner **bufio.Reader, fr *io.ReadCloser, mr *memberReader) error {
	lr := &io.LimitedReader{R: br, N: csize}
	var src io.Reader = lr
	if e.method == 8 {
		if *inner == nil {
			*inner = bufio.NewReaderSize(lr, 32<<10)
		} else {
			(*inner).Reset(lr)
		}
		if *fr == nil {
			*fr = flate.NewReader(*inner)
		} else if err := (*fr).(flate.Resetter).Reset(*inner, nil); err != nil {
			return skip(ReasonUnreadable)
		}
		src = *fr
	}
	*mr = memberReader{r: src, want: e.usize, wantC: e.crc}
	if err := st.scanMember(mr, depth); err != nil {
		return err
	}
	if mr.eof {
		left := lr.N
		if e.method == 8 {
			left += int64((*inner).Buffered())
		}
		if left != 0 {
			return skip(ReasonUnreadable) // 展開が終わったのに、圧縮のバイトが余っている
		}
		return nil
	}
	// 途中で止めた中身は、圧縮のバイトだけ読み飛ばす。
	return discard(lr, lr.N)
}

// readDescriptor は、中身の後ろの「データ記述子」を読み捨てる。形は4通りで、目次の値と合う物だけ認める。
func readDescriptor(br *bufio.Reader, e *zipEntry) (int64, error) {
	p, _ := br.Peek(24)
	for _, c := range [...]struct{ sig, wide bool }{{true, false}, {false, false}, {true, true}, {false, true}} {
		off := 0
		if c.sig {
			if len(p) < 4 || le.Uint32(p) != sigDescriptor {
				continue
			}
			off = 4
		}
		w := 4
		if c.wide {
			w = 8
		}
		need := off + 4 + 2*w
		if len(p) < need {
			continue
		}
		crc := le.Uint32(p[off:])
		var cs, us uint64
		if c.wide {
			cs, us = le.Uint64(p[off+4:]), le.Uint64(p[off+12:])
		} else {
			cs, us = uint64(le.Uint32(p[off+4:])), uint64(le.Uint32(p[off+8:]))
		}
		if crc == e.crc && cs == e.csize && us == e.usize {
			if err := discard(br, int64(need)); err != nil {
				return 0, err
			}
			return int64(need), nil
		}
	}
	return 0, skip(ReasonUnreadable)
}
