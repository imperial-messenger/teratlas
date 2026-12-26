// Package scan は、zip・tar・gz の中身を、ディスクに書かずに1つずつ検査エンジンへ流して、
// clean／infected／調べきれず／error の結果を返す。
package scan

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

var (
	errTimeLimit  = errors.New("time limit")
	errNoProgress = errors.New("no progress")
	errNestedBig  = errors.New("nested too big")
)

// Config は、1件の仕事の設定。
type Config struct {
	Source     Source
	Limits     Limits
	Engine     Engine
	ChunkBytes int   // 検査エンジンへ渡すかたまりの大きさ（初期値 1MiB）
	RangeBytes int64 // 先頭からの流し読みの1回の大きさ（初期値 64MiB）
	// エンジンが開けないとき、待ってやり直す間隔（回ごと）。空ならやり直さない。
	OpenRetryWaits []time.Duration
	ProgressEvery  time.Duration
	Progress       func(Progress)
	Requests       func() int64 // 取り寄せの要求の数（あれば）
	// OmitOversizeEarly が真なら、目次・ヘッダーの大きさで1つの上限を超えると分かる中身は、
	// 流さずに数えて外す（zip は、その中身のバイトを取り寄せずに飛ばす）。
	OmitOversizeEarly bool
	// GiveUp があれば、時間内に終わらないと見えたとき早めにやめる。
	GiveUp *GiveUp
}

// Progress は、定期的に知らせる進み。
type Progress struct {
	BytesRead     int64 // 取り寄せたバイト数
	StreamedBytes int64 // 検査エンジンに流したバイト数
	MembersDone   int64
	Phase         string
}

// Stats は、結果につける数え。
type Stats struct {
	Members       int64 `json:"members"`
	ExpandedBytes int64 `json:"expandedBytes"`
	Depth         int   `json:"depth"`
	Ms            int64 `json:"ms"`
	Requests      int64 `json:"requests"`
}

// Result は、1件の仕事の結果。
type Result struct {
	Type         string `json:"type"`
	Result       string `json:"result"`
	Detection    string `json:"detection,omitempty"`
	Reason       string `json:"reason,omitempty"`
	ErrorKind    string `json:"errorKind,omitempty"`
	ScannedBytes *int64 `json:"scannedBytes"`
	// Omitted は、1つの大きさの上限を超えて外した中身があるときだけ付く（0 のときは出さない）。
	Omitted *Omitted `json:"omitted,omitempty"`
	Stats   Stats    `json:"stats"`
}

// Omitted は、大きさの上限を超えて外した中身の数。
// Other は、その数のほかにも、検査しきれなかった理由があるとき true。
type Omitted struct {
	Oversize int64 `json:"oversize"`
	Other    bool  `json:"other"`
}

// GiveUp は、時間内に終わらないと見えたら早めにやめる決め。
type GiveUp struct {
	// Grace は、始めのこの間は見ない（立ち上がりの遅さで誤ってやめないため）。
	Grace time.Duration
	// Hold は、終わりが全体の時間を超えそうだという見立てが、この間つづいたときだけやめる。
	Hold time.Duration
}

// 早めにやめる決めの初期値。
const (
	DefaultGiveUpGrace = 2 * time.Minute
	DefaultGiveUpHold  = time.Minute
)

type counters struct {
	bytesRead atomic.Int64
	streamed  atomic.Int64
	members   atomic.Int64
	expanded  atomic.Int64
	// waiting は、流し終えて、検査エンジンの答えを待っている中身の数。
	waiting atomic.Int64
	// skipped は、取り寄せずに飛ばしたバイト数（早めにやめる見立ての進みに足す）。
	skipped atomic.Int64
}

type state struct {
	ctx         context.Context
	cfg         Config
	lim         Limits
	eng         Engine
	src         *countingSource
	c           counters
	out         outcome
	srcErr      *KindError
	chunk       []byte
	maxMember   int64
	rangeBytes  int64
	nestedTotal int64
	depthSeen   int
	bufPool     sync.Pool
	start       time.Time
	size        int64
}

// Run は、1件の仕事を流して結果を返す。想定外（パニック）は error にして返し、clean にはしない。
func Run(parent context.Context, cfg Config) (res Result) {
	start := time.Now()
	size := cfg.Source.Size()
	lim := cfg.Limits.withDefaults(size)
	ctx1, cancel1 := context.WithCancelCause(parent)
	defer cancel1(nil)
	ctx, cancel2 := context.WithTimeoutCause(ctx1, time.Duration(lim.OverallMs)*time.Millisecond, errTimeLimit)
	defer cancel2()

	if b, ok := cfg.Source.(interface{ BindContext(context.Context) }); ok {
		b.BindContext(ctx)
	}
	st := &state{ctx: ctx, cfg: cfg, lim: lim, eng: cfg.Engine, start: start, size: size}
	st.src = &countingSource{src: cfg.Source, st: st}
	chunk := cfg.ChunkBytes
	if chunk <= 0 {
		chunk = int(miB)
	}
	st.chunk = make([]byte, chunk)
	st.rangeBytes = cfg.RangeBytes
	if st.rangeBytes <= 0 {
		st.rangeBytes = 64 * miB
	}
	st.maxMember = lim.MaxMemberBytes
	if c := cfg.Engine.Caps().MaxMemberBytes; c > 0 && c < st.maxMember {
		st.maxMember = c
	}
	st.bufPool.New = func() any { return bufio.NewReaderSize(nil, 64<<10) }

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		st.monitor(stop, cancel1)
	}()
	defer func() {
		close(stop)
		wg.Wait()
		if r := recover(); r != nil {
			res = st.build(&KindError{Kind: ErrInternal}, start, size)
		}
	}()

	return st.build(st.run(), start, size)
}

// monitor は、進みを知らせ、進みが止まったら仕事を止める。
func (st *state) monitor(stop <-chan struct{}, cancel context.CancelCauseFunc) {
	np := time.Duration(st.lim.NoProgressMs) * time.Millisecond
	iv := np / 4
	if iv < 5*time.Millisecond {
		iv = 5 * time.Millisecond
	}
	if iv > time.Second {
		iv = time.Second
	}
	tick := time.NewTicker(iv)
	defer tick.Stop()
	var pe <-chan time.Time
	if st.cfg.Progress != nil && st.cfg.ProgressEvery > 0 {
		pt := time.NewTicker(st.cfg.ProgressEvery)
		defer pt.Stop()
		pe = pt.C
	}
	last := st.activity()
	lastChange := time.Now()
	var overSince time.Time // 終わりが時間の上限を超えそうだという見立てが始まった時刻
	for {
		select {
		case <-stop:
			return
		case <-tick.C:
			if g := st.cfg.GiveUp; g != nil {
				if st.projectedOver(g) {
					if overSince.IsZero() {
						overSince = time.Now()
					} else if time.Since(overSince) >= g.Hold {
						cancel(errTimeLimit)
						return
					}
				} else {
					overSince = time.Time{}
				}
			}
			// 答えを待っている間は、数えが増えなくても、止まったとは見ない（待ちの長さは、エンジンの
			// 待ちの上限と全体の時間が決める）。待ち終えたら、そこからまた数える。
			if st.c.waiting.Load() > 0 {
				last, lastChange = st.activity(), time.Now()
			} else if cur := st.activity(); cur != last {
				last, lastChange = cur, time.Now()
			} else if time.Since(lastChange) > np {
				cancel(errNoProgress)
			}
		case <-pe:
			st.cfg.Progress(st.snapshot())
		}
	}
}

// projectedOver は、いまの進み方のまま続けたとき、終わりが全体の時間の上限を超えるかを見る。
// 進みは「取り寄せたバイト＋取り寄せずに飛ばしたバイト」÷全体の大きさ。始めの Grace の間は見ない。
// 読み終えた（割合が 1 以上）あとは、あとは検査エンジンの答え待ちなので見ない。
func (st *state) projectedOver(g *GiveUp) bool {
	elapsed := time.Since(st.start)
	if elapsed < g.Grace || st.size <= 0 {
		return false
	}
	done := st.c.bytesRead.Load() + st.c.skipped.Load()
	if done >= st.size {
		return false
	}
	if done <= 0 {
		return true
	}
	projected := float64(elapsed) * float64(st.size) / float64(done)
	return projected > float64(st.lim.OverallMs)*float64(time.Millisecond)
}

func (st *state) activity() int64 {
	return st.c.bytesRead.Load() + st.c.streamed.Load() + st.c.members.Load()
}

func (st *state) snapshot() Progress {
	return Progress{
		BytesRead:     st.c.bytesRead.Load(),
		StreamedBytes: st.c.streamed.Load(),
		MembersDone:   st.c.members.Load(),
		Phase:         "scan",
	}
}

// build は、仕事の終わりの失敗・調べきれず・数えから、結果を1つ作る。
func (st *state) build(err error, start time.Time, size int64) Result {
	err = st.classify(err)
	switch e := err.(type) {
	case *KindError:
		st.out.err = e
	case *skipErr:
		st.out.addSkip(e.reason)
	case *retryErr:
		// やり直せる所まで届かなかった「途中で止まった」は、仕事ごとの失敗にする。clean にはしない。
		st.out.err = &KindError{Kind: ErrClamdDown}
	}
	stats := Stats{
		Members:       st.c.members.Load(),
		ExpandedBytes: st.c.expanded.Load(),
		Depth:         st.depthSeen,
		Ms:            time.Since(start).Milliseconds(),
	}
	if st.cfg.Requests != nil {
		stats.Requests = st.cfg.Requests()
	}
	res := Result{Type: "result", Stats: stats}
	switch {
	case st.out.infected != "":
		res.Result = ResultInfected
		res.Detection = st.out.infected
	case st.out.err != nil:
		res.Result = ResultError
		res.ErrorKind = st.out.err.Kind
	case st.out.skip != "" || st.out.oversize > 0:
		res.Result = ResultSkipped
		res.Reason = st.out.skip
		if res.Reason == "" {
			res.Reason = ReasonOversize
		}
		if st.out.oversize > 0 {
			res.Omitted = &Omitted{Oversize: st.out.oversize, Other: st.out.skip != ""}
		}
		res.ScannedBytes = &size
	default:
		res.Result = ResultClean
		res.ScannedBytes = &size
	}
	return res
}

// classify は、内側から来た失敗を、nil／errInfected／*KindError／*skipErr のどれかにそろえる。
func (st *state) classify(err error) error {
	if err == nil {
		return nil
	}
	if st.out.infected != "" {
		return errInfected
	}
	if st.srcErr != nil && st.ctx.Err() == nil {
		return st.srcErr
	}
	if st.ctx.Err() != nil {
		cause := context.Cause(st.ctx)
		switch {
		case errors.Is(cause, errTimeLimit):
			return skipGlobal(ReasonTimeLimit)
		case errors.Is(cause, errNoProgress):
			return &KindError{Kind: ErrNoProgress}
		}
		// 止める合図のあとに出た失敗は、合図のせい（接続を閉じたなど）。
		return &KindError{Kind: ErrCancelled}
	}
	var re *retryErr
	if errors.As(err, &re) {
		return re
	}
	var ke *KindError
	if errors.As(err, &ke) {
		return ke
	}
	var se *skipErr
	if errors.As(err, &se) {
		return se
	}
	return skip(ReasonUnreadable)
}

// run は、エンジンの生き死にを確かめてから、入れ物の形を見分けて流す。
func (st *state) run() error {
	if err := st.withEngineRetry(func() error { return st.eng.Ping(st.ctx) }); err != nil {
		return err
	}
	size := st.src.Size()
	n := size
	if n > headBytes {
		n = headBytes
	}
	head := make([]byte, n)
	if n > 0 {
		if err := readFullAt(st.src, head, 0); err != nil {
			return err
		}
	}
	st.noteDepth(0)
	switch Detect(head) {
	case FormatUnsupported:
		st.out.addSkip(ReasonUnsupportedFormat)
		return nil
	case FormatZip:
		return st.scanZip(st.src, size, 0)
	case FormatTar:
		return st.scanTar(st.rootReader(size), 0, func(off int64) (*bufio.Reader, error) {
			return bufio.NewReaderSize(io.NewSectionReader(st.src, off, size-off), st.streamBuf(size-off)), nil
		})
	case FormatGz:
		return st.scanGz(st.rootReader(size), 0, func() (*bufio.Reader, error) { return st.rootReader(size), nil })
	}
	// 1本のファイル：止まったら、先頭から流し直す。
	return st.retryLoop(func() error { return st.engineScan(st.rootReader(size)) }, func() error { return nil })
}

// ---- 中身だけのやり直し ----

// maxMemberRetries は、中身1つのやり直しの回数（最初の1回のほかに）。
const maxMemberRetries = 2

func isRetry(err error) bool {
	var re *retryErr
	return errors.As(err, &re)
}

// saved は、中身を流し始める前の数え。やり直すときに戻す（二重に数えない）。
type saved struct {
	members, expanded, nestedTotal, oversize int64
	skip                                     string
}

func (st *state) save() saved {
	return saved{st.c.members.Load(), st.c.expanded.Load(), st.nestedTotal, st.out.oversize, st.out.skip}
}

// restore は、数えを流し始める前に戻す。流した分（streamed）・取り寄せた分（bytesRead）は戻さない。
func (st *state) restore(s saved) {
	st.c.members.Store(s.members)
	st.c.expanded.Store(s.expanded)
	st.nestedTotal = s.nestedTotal
	st.out.oversize = s.oversize
	st.out.skip = s.skip
}

// retryLoop は、中身1つを流す f を、エンジンが途中で止まったとき、2回までやり直す。
// rewind は、やり直す前に読み口を中身の初めに戻す。nil なら、やり直せない所なので、止まった失敗をそのまま上へ渡す
// （上の、やり直せる入れ物が受ける）。やり直しの前に、エンジンが戻ったかを確かめる（戻らなければ clamd_down）。
func (st *state) retryLoop(f func() error, rewind func() error) error {
	if rewind == nil {
		return f()
	}
	s := st.save()
	for tries := 0; ; tries++ {
		err := f()
		if !isRetry(err) {
			return err
		}
		if tries >= maxMemberRetries {
			return &KindError{Kind: ErrClamdDown}
		}
		if err := st.ctx.Err(); err != nil {
			return err
		}
		if perr := st.withEngineRetry(func() error { return st.eng.Ping(st.ctx) }); perr != nil {
			return perr
		}
		st.restore(s)
		if rerr := rewind(); rerr != nil {
			return rerr
		}
	}
}

func (st *state) rootReader(size int64) *bufio.Reader {
	return bufio.NewReaderSize(io.NewSectionReader(st.src, 0, size), st.streamBuf(size))
}

// streamBuf は、先頭からの流し読みの枠の大きさ。
func (st *state) streamBuf(n int64) int {
	v := st.rangeBytes
	if n < v {
		v = n
	}
	if v < 4096 {
		v = 4096
	}
	return int(v)
}

func (st *state) noteDepth(d int) {
	if d > st.depthSeen {
		st.depthSeen = d
	}
}

func (st *state) withEngineRetry(f func() error) error {
	for attempt := 0; ; attempt++ {
		err := f()
		if err == nil {
			return nil
		}
		if st.ctx.Err() != nil {
			return err
		}
		if attempt >= len(st.cfg.OpenRetryWaits) {
			return &KindError{Kind: ErrClamdDown}
		}
		if serr := sleepCtx(st.ctx, st.cfg.OpenRetryWaits[attempt]); serr != nil {
			return serr
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ---- 数える読み口 ----

type countingSource struct {
	src Source
	st  *state
}

func (c *countingSource) Size() int64 { return c.src.Size() }

func (c *countingSource) ReadAt(p []byte, off int64) (int, error) {
	if err := c.st.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := c.src.ReadAt(p, off)
	c.st.c.bytesRead.Add(int64(n))
	if err != nil && err != io.EOF && c.st.ctx.Err() == nil {
		var ke *KindError
		if errors.As(err, &ke) && c.st.srcErr == nil {
			c.st.srcErr = ke
		}
	}
	return n, err
}

// readFullAt は、位置 off から len(buf) バイトを全部読む。足りなければ失敗。
func readFullAt(ra io.ReaderAt, buf []byte, off int64) error {
	n, err := ra.ReadAt(buf, off)
	if n == len(buf) {
		return nil
	}
	if err == nil || err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return err
}

// discard は、n バイトを読み捨てる。足りなければ失敗。
func discard(r io.Reader, n int64) error {
	if n <= 0 {
		return nil
	}
	got, err := io.CopyN(io.Discard, r, n)
	if got == n {
		return nil
	}
	if err == nil || err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return err
}

// ---- 中身1つを流す ----

// scanMember は、中身1つの流れを受ける。先頭の印で、検査エンジンへ流すか、入れ物として開くかを決める。
// depth は、この中身を持つ入れ物の深さ。
func (st *state) scanMember(r io.Reader, depth int) error {
	br := st.bufPool.Get().(*bufio.Reader)
	br.Reset(r)
	defer func() {
		br.Reset(nil)
		st.bufPool.Put(br)
	}()
	head, err := br.Peek(headBytes)
	if err != nil && err != io.EOF {
		return err
	}
	f := Detect(head)
	switch f {
	case FormatPlain:
		return st.engineScan(br)
	case FormatUnsupported:
		st.out.addSkip(ReasonUnsupportedFormat)
		return nil
	}
	if depth+1 > st.lim.MaxDepth {
		st.out.addSkip(ReasonNested)
		return nil
	}
	return st.scanNested(br, f, depth+1)
}

// capReader は、読む量に上限をつける。超えたら hit を立てる。
type capReader struct {
	r    io.Reader
	left int64
	used int64
	hit  *bool
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		var b [1]byte
		n, err := c.r.Read(b[:])
		if n > 0 {
			*c.hit = true
			return 0, errNestedBig
		}
		return 0, err
	}
	if int64(len(p)) > c.left {
		p = p[:c.left]
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	c.used += int64(n)
	return n, err
}

// scanNested は、圧縮された入れ物の中の入れ物を、ディスクに置かずに開く。
// 大きさの上限の中だけ。上限を超える物は「調べきれず（nested）」にする。
func (st *state) scanNested(br *bufio.Reader, f Format, depth int) error {
	allow := st.lim.MaxNestedBytes
	if rest := st.lim.MaxNestedTotal - st.nestedTotal; rest < allow {
		allow = rest
	}
	if allow <= 0 {
		st.out.addSkip(ReasonNested)
		return nil
	}
	hit := false
	cr := &capReader{r: br, left: allow, hit: &hit}
	defer func() { st.nestedTotal += cr.used }()

	var err error
	switch f {
	case FormatZip:
		var data []byte
		data, err = io.ReadAll(cr)
		if err == nil {
			err = st.classify(st.scanZipNested(data, depth))
		}
	case FormatTar:
		// 圧縮された流れの中の入れ物は、途中から読み直せない。止まったら、外側の中身ごとやり直す。
		err = st.classify(st.scanTar(bufio.NewReaderSize(cr, 64<<10), depth, nil))
	default:
		err = st.classify(st.scanGz(bufio.NewReaderSize(cr, 64<<10), depth, nil))
	}
	if err == errInfected {
		return err
	}
	if hit {
		var se *skipErr
		if err == nil || (errors.As(err, &se) && !se.global) || errors.Is(err, errNestedBig) {
			st.out.addSkip(ReasonNested)
			return nil
		}
		return err
	}
	return st.nestedResult(err)
}

func (st *state) scanZipNested(data []byte, depth int) error {
	st.noteDepth(depth)
	return st.scanZip(bytes.NewReader(data), int64(len(data)), depth)
}

// nestedResult は、入れ物の中の入れ物の失敗を、「入れ子の中の理由」にして外へ出す。
// 全体を止める失敗（上限・時間・取り寄せの失敗）はそのまま上へ。
func (st *state) nestedResult(err error) error {
	if err == nil {
		return nil
	}
	var se *skipErr
	if errors.As(err, &se) && !se.global {
		st.out.addSkip("nested:" + se.reason)
		return nil
	}
	return err
}

// ---- 検査エンジンへ流す ----

func (st *state) engineScan(r *bufio.Reader) error {
	if _, err := r.Peek(1); err != nil {
		if err == io.EOF {
			return nil // 空の中身
		}
		return err
	}
	var sess Session
	var total int64
	for {
		if err := st.ctx.Err(); err != nil {
			if sess != nil {
				sess.Abort()
			}
			return err
		}
		n, rerr := r.Read(st.chunk)
		if n > 0 {
			total += int64(n)
			if total > st.maxMember {
				// 上限を超える前に止める。エンジンには超えさせない。
				if sess != nil {
					sess.Abort()
				}
				st.out.addSkip(ReasonOversize)
				return nil
			}
			if st.c.expanded.Add(int64(n)) > st.lim.MaxExpandedBytes {
				if sess != nil {
					sess.Abort()
				}
				return skipGlobal(ReasonTooBigTotal)
			}
			if sess == nil {
				err := st.withEngineRetry(func() error {
					s, oerr := st.eng.Open(st.ctx)
					if oerr == nil {
						sess = s
					}
					return oerr
				})
				if err != nil {
					return err
				}
			}
			if _, werr := sess.Write(st.chunk[:n]); werr != nil {
				v := st.finish(sess)
				if v.Kind == VerdictClean {
					// 全部を渡せていないのに clean という答えは信じない。
					return &KindError{Kind: ErrClamdWrite}
				}
				return st.applyVerdict(v)
			}
			st.c.streamed.Add(int64(n))
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			// 読めなくなったとき、そこまでにウイルスが見つかっていれば、それを優先する。
			if sess != nil {
				if v := st.finish(sess); v.Kind == VerdictInfected {
					return st.applyVerdict(v)
				}
			}
			return rerr
		}
	}
	return st.applyVerdict(st.finish(sess))
}

// finish は、流れの終わりを伝えて答えを待つ。待っている間は、進みの止まりの見張りを止める。
func (st *state) finish(sess Session) Verdict {
	st.c.waiting.Add(1)
	defer st.c.waiting.Add(-1)
	return sess.Finish()
}

func (st *state) applyVerdict(v Verdict) error {
	switch v.Kind {
	case VerdictClean:
		return nil
	case VerdictInfected:
		st.out.infected = v.Detection
		return errInfected
	case VerdictLimit:
		st.out.addSkip(ReasonLimitsExceeded)
		return nil
	}
	kind := v.ErrKind
	if kind == "" {
		kind = ErrClamdError
	}
	if isRetryKind(kind) {
		return &retryErr{kind: kind}
	}
	return &KindError{Kind: kind}
}
