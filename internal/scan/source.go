package scan

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Source は、好きな位置を読める入れ物。手元のファイルも、URL の範囲読みも同じ形で渡す。
type Source interface {
	io.ReaderAt
	Size() int64
}

// ---- 手元のファイル ----

// FileSource は、手元のファイルの Source。
type FileSource struct {
	f    *os.File
	size int64
}

// OpenFile は、手元のファイルを開く。
func OpenFile(path string) (*FileSource, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !st.Mode().IsRegular() {
		_ = f.Close()
		return nil, errors.New("not a regular file")
	}
	return &FileSource{f: f, size: st.Size()}, nil
}

func (s *FileSource) ReadAt(p []byte, off int64) (int, error) { return s.f.ReadAt(p, off) }
func (s *FileSource) Size() int64                             { return s.size }
func (s *FileSource) Close() error                            { return s.f.Close() }

// ---- URL（HTTP の Range で必要な所だけ読む）----

// FetchConfig は、取り寄せのやり直しの決めと、並べ方。
type FetchConfig struct {
	Retries        int             // 切れたときのやり直しの回数
	Backoff        []time.Duration // やり直しの前の待ち（回ごと。足りない分は最後の値）
	URLWait        time.Duration   // 期限切れのとき、新しい URL を待つ上限
	AttemptTimeout time.Duration   // 1回の要求の上限

	// Parallel は、同時に出す範囲読みの数。1 以下なら並べない（1本ずつ）。
	// 2 以上のときは、1つの要求に1つの接続（HTTP/1.1）を使う。
	Parallel int
	// ChunkBytes は、並べるときの1回の範囲の大きさ。先読みで持つのは Parallel × ChunkBytes まで。
	ChunkBytes int64
}

// 並べ方の初期値と、依頼で変えられる範囲。
const (
	DefaultParallel   = 8
	DefaultChunkBytes = 16 * 1024 * 1024
	MaxParallel       = 32
	MinChunkBytes     = 64 * 1024
	MaxChunkBytes     = 256 * 1024 * 1024
	// MaxReadAheadBytes は、Parallel × ChunkBytes の上限（先読みで持つ量の上限）。
	MaxReadAheadBytes = 1 << 30
)

// DefaultFetch は、取り寄せの初期値。
func DefaultFetch() FetchConfig {
	return FetchConfig{
		Retries:        3,
		Backoff:        []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second},
		URLWait:        2 * time.Minute,
		AttemptTimeout: 10 * time.Minute,
		Parallel:       DefaultParallel,
		ChunkBytes:     DefaultChunkBytes,
	}
}

// HTTPSource は、URL から範囲読みする Source。中身をディスクに書かない。
// ReadAt は同時に何本から呼んでもよい（並べる取り寄せはこれを使う）。
type HTTPSource struct {
	ctx      context.Context
	client   *http.Client
	size     int64
	cfg      FetchConfig
	mu       sync.Mutex
	url      string
	gen      int64         // URL の世代（SetURL のたびに増える）
	renewed  chan struct{} // SetURL のたびに閉じて作り直す（待っている全部に知らせる）
	etag     string
	requests atomic.Int64
}

// NewHTTPSource は、署名つき URL の Source を作る。size は言われた大きさ。
func NewHTTPSource(ctx context.Context, url string, size int64, cfg FetchConfig) *HTTPSource {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.ResponseHeaderTimeout = 2 * time.Minute
	if cfg.Parallel > 1 {
		// 並べるときは、要求ごとに別の接続を使う（HTTP/2 だと1本の接続に重なる）。
		tr.ForceAttemptHTTP2 = false
		tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
		tr.MaxIdleConnsPerHost = cfg.Parallel + 2
		if tr.MaxIdleConns < cfg.Parallel+2 {
			tr.MaxIdleConns = cfg.Parallel + 2
		}
	}
	return &HTTPSource{
		ctx:     ctx,
		client:  &http.Client{Transport: tr},
		size:    size,
		cfg:     cfg,
		url:     url,
		renewed: make(chan struct{}),
	}
}

func (s *HTTPSource) Size() int64     { return s.size }
func (s *HTTPSource) Requests() int64 { return s.requests.Load() }

// BindContext は、読みを止める合図（時間切れ・止まれ）に使う ctx に差し替える。読み始める前に呼ぶ。
func (s *HTTPSource) BindContext(ctx context.Context) { s.ctx = ctx }

// SetURL は、新しい署名つき URL に差し替える。期限切れで待っている読みは、全部ここで続きに入る。
func (s *HTTPSource) SetURL(u string) {
	s.mu.Lock()
	s.url = u
	s.gen++
	close(s.renewed)
	s.renewed = make(chan struct{})
	s.mu.Unlock()
}

// snapshot は、いまの URL とその世代。
func (s *HTTPSource) snapshot() (string, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.url, s.gen
}

func (s *HTTPSource) urlGen() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gen
}

var errRetry = errors.New("retry")

// ReadAt は、位置 off から len(p) バイトを読む。切れたら、切れた位置から続きをやり直す。
func (s *HTTPSource) ReadAt(p []byte, off int64) (int, error) {
	return s.readAt(s.ctx, p, off)
}

// readAt は、ReadAt の本体。ctx は、この読みだけを止める合図（並べた先読みを捨てるときに使う）。
func (s *HTTPSource) readAt(ctx context.Context, p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, errors.New("negative offset")
	}
	if off >= s.size {
		return 0, io.EOF
	}
	want := len(p)
	if int64(want) > s.size-off {
		want = int(s.size - off)
	}
	got := 0
	attempt := 0
	timedOut := false
	for got < want {
		if err := ctx.Err(); err != nil {
			return got, err
		}
		u, gen := s.snapshot()
		n, err := s.fetch(ctx, u, p[got:want], off+int64(got))
		got += n
		if n > 0 {
			attempt = 0
		}
		if err == nil {
			continue
		}
		var ke *KindError
		if errors.As(err, &ke) {
			if ke.Kind == ErrURLExpired {
				if s.waitNewURL(ctx, gen) {
					continue
				}
			}
			return got, ke
		}
		if ctx.Err() != nil {
			return got, ctx.Err()
		}
		timedOut = errors.Is(err, context.DeadlineExceeded)
		attempt++
		if attempt > s.cfg.Retries {
			if timedOut {
				return got, &KindError{Kind: ErrDownloadTimeout}
			}
			return got, &KindError{Kind: ErrDownloadFailed}
		}
		if err := s.sleep(ctx, s.backoff(attempt-1)); err != nil {
			return got, err
		}
	}
	if got < len(p) {
		return got, io.EOF
	}
	return got, nil
}

func (s *HTTPSource) backoff(i int) time.Duration {
	if len(s.cfg.Backoff) == 0 {
		return 0
	}
	if i >= len(s.cfg.Backoff) {
		i = len(s.cfg.Backoff) - 1
	}
	return s.cfg.Backoff[i]
}

func (s *HTTPSource) sleep(ctx context.Context, d time.Duration) error {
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

// waitNewURL は、世代 gen の URL が期限切れだったとき、新しい URL が来るまで待つ。来たら真。
// すでに新しい URL に替わっていれば、待たずに真。
func (s *HTTPSource) waitNewURL(ctx context.Context, gen int64) bool {
	s.mu.Lock()
	if s.gen != gen {
		s.mu.Unlock()
		return true
	}
	ch := s.renewed
	s.mu.Unlock()
	t := time.NewTimer(s.cfg.URLWait)
	defer t.Stop()
	select {
	case <-ch:
		return true
	case <-t.C:
		return false
	case <-ctx.Done():
		return false
	}
}

// fetch は、Range の要求を1回出して、buf を埋められた所まで読む。
func (s *HTTPSource) fetch(ctx context.Context, url string, buf []byte, off int64) (int, error) {
	actx := ctx
	if s.cfg.AttemptTimeout > 0 {
		var cancel context.CancelFunc
		actx, cancel = context.WithTimeout(ctx, s.cfg.AttemptTimeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(actx, http.MethodGet, url, nil)
	if err != nil {
		return 0, &KindError{Kind: ErrDownloadFailed}
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", off, off+int64(len(buf))-1))
	s.requests.Add(1)
	resp, err := s.client.Do(req)
	if err != nil {
		// 要求の文（URL を含む）は外に出さない。
		if actx.Err() != nil {
			return 0, actx.Err()
		}
		return 0, errRetry
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusPartialContent:
	case resp.StatusCode == http.StatusForbidden:
		return 0, &KindError{Kind: ErrURLExpired}
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
		return 0, &KindError{Kind: ErrNotFound}
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable:
		return 0, &KindError{Kind: ErrSizeMismatch}
	case resp.StatusCode >= 500 || resp.StatusCode == http.StatusTooManyRequests:
		return 0, errRetry
	default:
		return 0, &KindError{Kind: ErrDownloadFailed}
	}
	if err := s.checkHeaders(resp, off, len(buf)); err != nil {
		return 0, err
	}
	n, err := io.ReadFull(resp.Body, buf)
	if err != nil {
		if actx.Err() != nil {
			return n, actx.Err()
		}
		return n, errRetry
	}
	return n, nil
}

// checkHeaders は、返事の範囲・元の大きさ・版の印（ETag）が合うか確かめる。
func (s *HTTPSource) checkHeaders(resp *http.Response, off int64, n int) error {
	mismatch := &KindError{Kind: ErrSizeMismatch}
	cr := resp.Header.Get("Content-Range")
	if !strings.HasPrefix(cr, "bytes ") {
		return mismatch
	}
	spec, total, ok := strings.Cut(strings.TrimPrefix(cr, "bytes "), "/")
	if !ok {
		return mismatch
	}
	a, b, ok := strings.Cut(spec, "-")
	if !ok {
		return mismatch
	}
	start, err1 := strconv.ParseInt(a, 10, 64)
	end, err2 := strconv.ParseInt(b, 10, 64)
	if err1 != nil || err2 != nil || start != off || end != off+int64(n)-1 {
		return mismatch
	}
	if total != "*" {
		t, err := strconv.ParseInt(total, 10, 64)
		if err != nil || t != s.size {
			return mismatch
		}
	}
	if e := resp.Header.Get("ETag"); e != "" {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.etag == "" {
			s.etag = e
		} else if s.etag != e {
			return mismatch
		}
	}
	return nil
}

// ---- 小さい読みのための覚え ----

// CachedSource は、小さい読み（目次・ヘッダー）のために、最近の数ブロックを覚える。
type CachedSource struct {
	src       Source
	blockSize int64
	maxBlocks int
	mu        sync.Mutex
	blocks    map[int64][]byte
	order     []int64
}

// NewCachedSource は、blockSize のブロックを maxBlocks 個まで覚える Source を作る。
func NewCachedSource(src Source, blockSize int64, maxBlocks int) *CachedSource {
	return &CachedSource{src: src, blockSize: blockSize, maxBlocks: maxBlocks, blocks: map[int64][]byte{}}
}

func (c *CachedSource) Size() int64 { return c.src.Size() }

// BindContext は、中の Source に ctx を渡す（受けられる物なら）。
func (c *CachedSource) BindContext(ctx context.Context) {
	if b, ok := c.src.(interface{ BindContext(context.Context) }); ok {
		b.BindContext(ctx)
	}
}

func (c *CachedSource) ReadAt(p []byte, off int64) (int, error) {
	if int64(len(p)) >= c.blockSize {
		return c.src.ReadAt(p, off) // 大きい読みは覚えない
	}
	if off >= c.src.Size() {
		return 0, io.EOF
	}
	done := 0
	for done < len(p) && off < c.src.Size() {
		b := off / c.blockSize
		blk, err := c.block(b)
		if err != nil {
			return done, err
		}
		in := int(off - b*c.blockSize)
		n := copy(p[done:], blk[in:])
		done += n
		off += int64(n)
	}
	if done < len(p) {
		return done, io.EOF
	}
	return done, nil
}

func (c *CachedSource) block(b int64) ([]byte, error) {
	c.mu.Lock()
	if blk, ok := c.blocks[b]; ok {
		c.mu.Unlock()
		return blk, nil
	}
	c.mu.Unlock()
	start := b * c.blockSize
	n := c.blockSize
	if start+n > c.src.Size() {
		n = c.src.Size() - start
	}
	blk := make([]byte, n)
	got, err := c.src.ReadAt(blk, start)
	if got < len(blk) {
		if err == nil || err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.blocks[b] = blk
	c.order = append(c.order, b)
	for len(c.order) > c.maxBlocks {
		delete(c.blocks, c.order[0])
		c.order = c.order[1:]
	}
	return blk, nil
}
