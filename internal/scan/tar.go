package scan

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"io"
	"strings"
)

// tailReader は、読んだ量と、最後に読んだ 1024 バイトを覚える（tar の終わりの印の確かめ用）。
type tailReader struct {
	r     io.Reader
	total int64
	tail  [1024]byte
}

func (t *tailReader) Read(p []byte) (int, error) {
	n, err := t.r.Read(p)
	if n > 0 {
		t.total += int64(n)
		if n >= len(t.tail) {
			copy(t.tail[:], p[n-len(t.tail):n])
		} else {
			copy(t.tail[:], t.tail[n:])
			copy(t.tail[len(t.tail)-n:], p[:n])
		}
	}
	return n, err
}

func (t *tailReader) endsWithZeros() bool {
	if t.total < int64(len(t.tail)) {
		return false
	}
	for _, b := range t.tail {
		if b != 0 {
			return false
		}
	}
	return true
}

// scanTar は、tar を先頭から1本で流し読みして、中身を検査エンジンへ流す。
// 長い名前などの拡張ヘッダーは大きさだけ使い、名前・属性は使わない。
// リンク・特別なファイルは数えるだけ。疎なファイルはその中身だけ「開けない形式」にする。
//
// reopen は、tar の流れの off バイト目（ヘッダーの並びの頭）から読める読み口を作り直す。
// 検査エンジンが中身の途中で止まったとき、その中身のヘッダーの位置から読み直すのに使う（nil ならやり直せない）。
func (st *state) scanTar(br *bufio.Reader, depth int, reopen func(off int64) (*bufio.Reader, error)) error {
	st.noteDepth(depth)
	tr0 := &tailReader{r: br}
	tr := tar.NewReader(tr0)
	// next は、次のヘッダーの並びの頭の位置。tar は 512 バイトの枠でできているので、
	// 中身を読み終えた位置を 512 の枠に切り上げた所になる。疎なファイルがあると分からなくなる。
	next := int64(0)
	known := reopen != nil
	for {
		if err := st.ctx.Err(); err != nil {
			return err
		}
		start := next
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if n := st.c.members.Add(1); n > st.lim.MaxMembers {
			return skipGlobal(ReasonTooMany)
		}
		if isSparse(hdr) {
			st.out.addSkip(ReasonUnsupportedFormat)
			known = false
			continue
		}
		if st.cfg.OmitOversizeEarly && hasData(hdr) && hdr.Size > st.maxMember {
			// ヘッダーの大きさで、1つの上限を超えると分かる中身。流さずに数えて外す（読み捨ては今のまま）。
			st.out.addSkip(ReasonOversize)
		} else if hasData(hdr) {
			dataStart := tr0.total
			var rewind func() error
			if known {
				rewind = func() error {
					nb, err := reopen(start)
					if err != nil {
						return err
					}
					br = nb
					tr0 = &tailReader{r: br, total: start}
					tr = tar.NewReader(tr0)
					h2, err := tr.Next()
					if err != nil {
						return skip(ReasonUnreadable)
					}
					if h2.Size != hdr.Size || h2.Typeflag != hdr.Typeflag || tr0.total != dataStart {
						return skip(ReasonUnreadable) // 読み直した所のヘッダーが、さっきと違う
					}
					return nil
				}
			}
			if err := st.retryLoop(func() error { return st.scanMember(tr, depth) }, rewind); err != nil {
				return err
			}
		}
		if known {
			if _, err := io.Copy(io.Discard, tr); err != nil {
				return err
			}
			next = (tr0.total + 511) &^ 511
		}
	}
	// 終わりの印（0 のブロック）まで読めたか。無ければ、途中で切れた物として扱う。
	if !tr0.endsWithZeros() {
		return skip(ReasonUnreadable)
	}
	// 終わりの印の後ろに足された物は、数えられない部分。0 だけは許す。
	buf := st.chunk
	for {
		n, err := br.Read(buf)
		for _, b := range buf[:n] {
			if b != 0 {
				st.out.addSkip(ReasonUnscannedGap)
				break
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// hasData は、読み口から中身が出てくる型か。出てくる中身は、型によらず全部流す。
// リンク・特別なファイル・フォルダーは、大きさが書いてあっても中身は出ない。
func hasData(h *tar.Header) bool {
	if h.Size == 0 {
		return false
	}
	switch h.Typeflag {
	case tar.TypeLink, tar.TypeSymlink, tar.TypeChar, tar.TypeBlock, tar.TypeDir, tar.TypeFifo, tar.TypeXGlobalHeader:
		return false
	}
	return true
}

func isSparse(h *tar.Header) bool {
	if h.Typeflag == tar.TypeGNUSparse {
		return true
	}
	for k := range h.PAXRecords {
		if strings.HasPrefix(k, "GNU.sparse.") {
			return true
		}
	}
	return false
}

// scanGz は、gzip を1本の流れとして展開する。tar なら tar として開き、そうでなければ1本の中身にする。
// 複数の gzip が連なる形は、それぞれが正しく終われば続けて展開する。
//
// reopen は、圧縮された流れを先頭から読み直せる読み口を作る（nil ならやり直せない）。
// 検査エンジンが中身の途中で止まったときは、先頭から展開し直し、止まった中身の手前までは
// 検査エンジンに流さずに読み飛ばして、その中身から続ける（中身はディスクに書かない）。
func (st *state) scanGz(br *bufio.Reader, depth int, reopen func() (*bufio.Reader, error)) error {
	st.noteDepth(depth)
	var opened []*gzip.Reader
	defer func() {
		for _, g := range opened {
			_ = g.Close()
		}
	}()
	// open は、圧縮された流れを先頭から開き直して、展開した流れの skipBytes バイト先を頭にした読み口を返す。
	open := func(src *bufio.Reader, skipBytes int64) (*bufio.Reader, error) {
		gz, err := gzip.NewReader(src)
		if err != nil {
			return nil, err
		}
		opened = append(opened, gz)
		o := bufio.NewReaderSize(gz, 64<<10)
		if skipBytes > 0 {
			if err := discard(o, skipBytes); err != nil {
				return nil, err
			}
		}
		return o, nil
	}
	out, err := open(br, 0)
	if err != nil {
		return err
	}
	head, err := out.Peek(512)
	if err != nil && err != io.EOF {
		return err
	}
	if isTarHeader(head) {
		var tarReopen func(off int64) (*bufio.Reader, error)
		if reopen != nil {
			tarReopen = func(off int64) (*bufio.Reader, error) {
				raw, err := reopen()
				if err != nil {
					return nil, err
				}
				return open(raw, off)
			}
		}
		return st.scanTar(out, depth, tarReopen)
	}
	var rewind func() error
	if reopen != nil {
		rewind = func() error {
			raw, err := reopen()
			if err != nil {
				return err
			}
			out, err = open(raw, 0)
			return err
		}
	}
	return st.retryLoop(func() error { return st.scanMember(out, depth) }, rewind)
}
