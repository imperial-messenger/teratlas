package fixture

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ServerOptions は、返事の仕込み。
type ServerOptions struct {
	Image Image
	// ExpireAfter は、1つの URL が使える時間（その後は 403）。0 なら期限なし。
	// 新しい URL は /renew で受け取る（その URL もこの時間だけ使える）。
	ExpireAfter time.Duration
	CutEvery    int           // n 回目ごとの範囲読みを、半分まで返して切る（0 なら切らない）
	ErrorEvery  int           // n 回目ごとの範囲読みに 503 を返す（0 なら返さない）
	Delay       time.Duration // 返事を始める前の遅れ
	ETag        string
	// BytesPerSec は、全部の接続を合わせた1秒に返せる大きさの上限（回線の上限の模擬）。0 なら上限なし。
	// 接続を増やしても合計は増えない（並べても伸びない回線の模擬）。
	BytesPerSec int64
}

// Stats は、受けた要求の数など。
type Stats struct {
	Requests  int64 `json:"requests"`
	Ranges    int64 `json:"ranges"`
	Bytes     int64 `json:"bytes"`
	Forbidden int64 `json:"forbidden"`
	Cuts      int64 `json:"cuts"`
	Errors5xx int64 `json:"errors5xx"`
	Renewed   int64 `json:"renewed"`
}

// Server は、入れ物を HTTP の Range で返す。
type Server struct {
	opt   ServerOptions
	start time.Time

	mu      sync.Mutex
	expires map[int]time.Time // 番号ごとの期限（ゼロなら期限なし）
	gen     int

	requests, ranges, bytes, forbidden, cuts, errs5xx, renewed atomic.Int64
	counter                                                    atomic.Int64

	bwMu   sync.Mutex // BytesPerSec の模擬：全接続で1本の時間の線を分け合う
	bwNext time.Time

	// Base は、返す URL の頭（例 http://127.0.0.1:8080）。待ち受けが決まってから入れる。
	Base string
}

// NewServer は、サーバーを作る。URL の番号 1 は、すぐ使える。
func NewServer(o ServerOptions) *Server {
	if o.ETag == "" {
		o.ETag = `"teratlas-fixture-1"`
	}
	s := &Server{opt: o, start: time.Now(), expires: map[int]time.Time{}}
	s.issue()
	return s
}

func (s *Server) issue() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gen++
	var exp time.Time
	if s.opt.ExpireAfter > 0 {
		exp = time.Now().Add(s.opt.ExpireAfter)
	}
	s.expires[s.gen] = exp
	return s.gen
}

// URL は、番号 n の URL。
func (s *Server) URL(n int) string { return fmt.Sprintf("%s/img/%d", s.Base, n) }

func (s *Server) valid(n int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	exp, ok := s.expires[n]
	return ok && (exp.IsZero() || time.Now().Before(exp))
}

// Stats は、いまの数。
func (s *Server) Stats() Stats {
	return Stats{
		Requests: s.requests.Load(), Ranges: s.ranges.Load(), Bytes: s.bytes.Load(),
		Forbidden: s.forbidden.Load(), Cuts: s.cuts.Load(), Errors5xx: s.errs5xx.Load(), Renewed: s.renewed.Load(),
	}
}

// Handler は、HTTP の入り口。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/img/", s.serveImage)
	mux.HandleFunc("/renew", func(w http.ResponseWriter, r *http.Request) {
		n := s.issue()
		s.renewed.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"url": s.URL(n)})
	})
	mux.HandleFunc("/stats", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.Stats())
	})
	return mux
}

func (s *Server) serveImage(w http.ResponseWriter, r *http.Request) {
	s.requests.Add(1)
	n, err := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/img/"))
	if err != nil || !s.valid(n) {
		s.forbidden.Add(1)
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if s.opt.Delay > 0 {
		time.Sleep(s.opt.Delay)
	}
	size := s.opt.Image.Size()
	start, end, ranged, ok := parseRange(r.Header.Get("Range"), size)
	if !ok {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", size))
		http.Error(w, "range not satisfiable", http.StatusRequestedRangeNotSatisfiable)
		return
	}
	k := s.counter.Add(1)
	if s.opt.ErrorEvery > 0 && k%int64(s.opt.ErrorEvery) == 0 {
		s.errs5xx.Add(1)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	s.ranges.Add(1)
	h := w.Header()
	h.Set("ETag", s.opt.ETag)
	h.Set("Accept-Ranges", "bytes")
	h.Set("Content-Type", "application/octet-stream")
	length := end - start + 1
	h.Set("Content-Length", strconv.FormatInt(length, 10))
	if ranged {
		h.Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, size))
		w.WriteHeader(http.StatusPartialContent)
	} else {
		w.WriteHeader(http.StatusOK)
	}
	cut := s.opt.CutEvery > 0 && k%int64(s.opt.CutEvery) == 0
	limit := length
	if cut {
		limit = length / 2
	}
	buf := make([]byte, 1<<20)
	var sent int64
	for sent < limit {
		m := min(int64(len(buf)), limit-sent)
		got, _ := s.opt.Image.ReadAt(buf[:m], start+sent)
		if got == 0 {
			break
		}
		s.throttle(int64(got))
		wn, err := w.Write(buf[:got])
		sent += int64(wn)
		s.bytes.Add(int64(wn))
		if err != nil {
			return
		}
	}
	if cut {
		s.cuts.Add(1)
		panic(http.ErrAbortHandler) // 接続を、返事の途中で切る
	}
}

// throttle は、n バイトを返す前に、BytesPerSec の線の上で自分の番が来るまで待つ（接続が何本でも、合計の速さは変わらない）。
func (s *Server) throttle(n int64) {
	rate := s.opt.BytesPerSec
	if rate <= 0 || n <= 0 {
		return
	}
	s.bwMu.Lock()
	now := time.Now()
	if s.bwNext.Before(now) {
		s.bwNext = now
	}
	s.bwNext = s.bwNext.Add(time.Duration(float64(n) / float64(rate) * float64(time.Second)))
	wait := s.bwNext.Sub(now)
	s.bwMu.Unlock()
	if wait > 0 {
		time.Sleep(wait)
	}
}

// parseRange は、"bytes=a-b"・"bytes=a-" を読む。Range が無いときは全体（ranged は偽）。
func parseRange(h string, size int64) (start, end int64, ranged, ok bool) {
	if h == "" {
		return 0, size - 1, false, size > 0
	}
	spec, found := strings.CutPrefix(h, "bytes=")
	if !found || strings.Contains(spec, ",") {
		return 0, 0, true, false
	}
	a, b, found := strings.Cut(spec, "-")
	if !found || a == "" {
		return 0, 0, true, false
	}
	start, err := strconv.ParseInt(a, 10, 64)
	if err != nil || start < 0 || start >= size {
		return 0, 0, true, false
	}
	end = size - 1
	if b != "" {
		e, err := strconv.ParseInt(b, 10, 64)
		if err != nil || e < start {
			return 0, 0, true, false
		}
		end = min(e, size-1)
	}
	return start, end, true, true
}
