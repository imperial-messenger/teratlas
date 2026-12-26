// Package job は、コマンド（teratlas scan）の入出力を受け持つ。
// 依頼は JSON（標準入力の最初の1行、またはファイル）、結果は標準出力に JSON を1行、
// 進みは標準エラーに1行ずつの JSON で出す。
package job

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/imperial-messenger/teratlas/internal/clamd"
	"github.com/imperial-messenger/teratlas/internal/scan"
)

// 終了コード。
const (
	ExitOK      = 0 // 結果を出した（どの結果でも）
	ExitBadReq  = 2 // 依頼が正しくない
	ExitFailure = 3 // 内部の失敗
)

// SourceSpec は、調べるファイルの場所。
type SourceSpec struct {
	Kind string `json:"kind"` // "file"（手元のファイル）か "url"（署名つき URL）
	Path string `json:"path,omitempty"`
	URL  string `json:"url,omitempty"`
}

// EngineSpec は、検査エンジン1つの種類と接続先。
type EngineSpec struct {
	Kind            string `json:"kind"` // いまは "clamd" だけ
	Socket          string `json:"socket"`
	ChunkBytes      int    `json:"chunkBytes,omitempty"`
	StreamMaxLength int64  `json:"streamMaxLength,omitempty"`
}

// FetchSpec は、取り寄せのやり直しの決め（なければ初期値）。
type FetchSpec struct {
	Retries          *int    `json:"retries,omitempty"`
	BackoffMs        []int64 `json:"backoffMs,omitempty"`
	URLWaitMs        int64   `json:"urlWaitMs,omitempty"`
	AttemptTimeoutMs int64   `json:"attemptTimeoutMs,omitempty"`
	// Parallel は、同時に出す範囲読みの数（1 なら並べない・なければ初期値）。
	Parallel *int `json:"parallel,omitempty"`
	// ChunkBytes は、並べるときの1回の範囲の大きさ（なければ初期値）。
	ChunkBytes int64 `json:"chunkBytes,omitempty"`
}

// EarlySpec は、早めに外す・早めにやめる動きの頼み。なければ、どちらも動かない。
//
//	"early": {"omitOversize": true, "giveUp": true, "giveUpGraceMs": 120000, "giveUpHoldMs": 60000}
//
// omitOversize は、目次・ヘッダーの大きさで1つの上限を超えると分かる中身を、流す前に外す。
// giveUp は、時間内に終わらないと見えたら途中でやめる（結果は time_limit）。
// giveUpGraceMs（始めの見ない間）・giveUpHoldMs（見立てが続いたときだけやめる間）は、0 か無しなら初期値。
type EarlySpec struct {
	OmitOversize  bool  `json:"omitOversize,omitempty"`
	GiveUp        bool  `json:"giveUp,omitempty"`
	GiveUpGraceMs int64 `json:"giveUpGraceMs,omitempty"`
	GiveUpHoldMs  int64 `json:"giveUpHoldMs,omitempty"`
}

// Request は、依頼。
type Request struct {
	Type          string       `json:"type"`
	V             int          `json:"v"`
	Source        SourceSpec   `json:"source"`
	Size          int64        `json:"size"`
	Limits        scan.Limits  `json:"limits"`
	Engines       []EngineSpec `json:"engines"`
	WorkDir       string       `json:"workDir,omitempty"`
	RangeBytes    int64        `json:"rangeBytes,omitempty"`
	Fetch         FetchSpec    `json:"fetch"`
	ProgressMs    int64        `json:"progressMs,omitempty"`
	EngineRetryMs []int64      `json:"engineRetryMs,omitempty"`
	Early         *EarlySpec   `json:"early,omitempty"`
}

// ParseRequest は、依頼の JSON を読んで確かめる。知らない項目・足りない項目は断る。
func ParseRequest(data []byte) (*Request, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var r Request
	if err := dec.Decode(&r); err != nil {
		return nil, errors.New("bad request")
	}
	if r.Type != "scan" || r.V != 1 {
		return nil, errors.New("bad request")
	}
	switch r.Source.Kind {
	case "file":
		if r.Source.Path == "" {
			return nil, errors.New("bad request")
		}
	case "url":
		if r.Source.URL == "" || r.Size <= 0 {
			return nil, errors.New("bad request")
		}
	default:
		return nil, errors.New("bad request")
	}
	if r.Size < 0 || len(r.Engines) != 1 || r.Engines[0].Kind != "clamd" || r.Engines[0].Socket == "" {
		return nil, errors.New("bad request")
	}
	if !validFetchSpread(r.Fetch) {
		return nil, errors.New("bad request")
	}
	if e := r.Early; e != nil && (e.GiveUpGraceMs < 0 || e.GiveUpHoldMs < 0) {
		return nil, errors.New("bad request")
	}
	return &r, nil
}

// validFetchSpread は、並べ方（数・塊の大きさ）が決めた範囲の中か、先読みで持つ量が上限の中かを確かめる。
func validFetchSpread(f FetchSpec) bool {
	d := scan.DefaultFetch()
	par, chunk := int64(d.Parallel), d.ChunkBytes
	if f.Parallel != nil {
		if *f.Parallel < 1 || *f.Parallel > scan.MaxParallel {
			return false
		}
		par = int64(*f.Parallel)
	}
	if f.ChunkBytes != 0 {
		if f.ChunkBytes < scan.MinChunkBytes || f.ChunkBytes > scan.MaxChunkBytes {
			return false
		}
		chunk = f.ChunkBytes
	}
	return par*chunk <= scan.MaxReadAheadBytes
}

type progressLine struct {
	Type          string `json:"type"`
	BytesRead     int64  `json:"bytesRead"`
	StreamedBytes int64  `json:"streamedBytes"`
	MembersDone   int64  `json:"membersDone"`
	Phase         string `json:"phase"`
}

type control struct {
	Type string `json:"type"`
	URL  string `json:"url"`
}

// Main は、コマンドの本体。終了コードを返す。
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) < 1 || args[0] != "scan" {
		_, _ = io.WriteString(stderr, "usage: teratlas scan [-request file] | teratlas version\n")
		return ExitBadReq
	}
	fs := flag.NewFlagSet("scan", flag.ContinueOnError)
	fs.SetOutput(stderr)
	reqPath := fs.String("request", "", "依頼の JSON のファイル（なければ標準入力の最初の1行）")
	if err := fs.Parse(args[1:]); err != nil {
		return ExitBadReq
	}

	var data []byte
	var ctl *bufio.Reader
	if *reqPath != "" {
		b, err := os.ReadFile(*reqPath)
		if err != nil {
			return badRequest(stderr)
		}
		data = b
	} else {
		ctl = bufio.NewReaderSize(stdin, 1<<20)
		line, err := ctl.ReadSlice('\n')
		if err != nil && !(errors.Is(err, io.EOF) && len(line) > 0) {
			return badRequest(stderr)
		}
		data = line
	}
	req, err := ParseRequest(data)
	if err != nil {
		return badRequest(stderr)
	}
	return execute(req, ctl, stdout, stderr)
}

func badRequest(stderr io.Writer) int {
	_, _ = io.WriteString(stderr, `{"type":"error","kind":"bad_request"}`+"\n")
	return ExitBadReq
}

func execute(req *Request, ctl *bufio.Reader, stdout, stderr io.Writer) int {
	sigCtx, stopSig := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stopSig()
	ctx, cancel := context.WithCancel(sigCtx)
	defer cancel()

	prepareWorkDir(req.WorkDir) // 始めに、置かれていた TerAtlas の物を片付ける（TerAtlas 自身は何も書かない）

	emit := func(res scan.Result) int {
		if err := json.NewEncoder(stdout).Encode(res); err != nil {
			return ExitFailure
		}
		return ExitOK
	}
	fail := func(kind string) int {
		return emit(scan.Result{Type: "result", Result: scan.ResultError, ErrorKind: kind})
	}

	var src scan.Source
	var httpSrc *scan.HTTPSource
	switch req.Source.Kind {
	case "file":
		fsrc, err := scan.OpenFile(req.Source.Path)
		if err != nil {
			return fail(scan.ErrNotFound)
		}
		defer fsrc.Close()
		if req.Size > 0 && req.Size != fsrc.Size() {
			return fail(scan.ErrSizeMismatch)
		}
		src = fsrc
	default:
		fc := fetchConfig(req.Fetch)
		httpSrc = scan.NewHTTPSource(ctx, req.Source.URL, req.Size, fc)
		var base scan.Source = httpSrc
		if fc.Parallel > 1 {
			// 先頭からの流し読みだけ、範囲読みを並べて先読みする（中身は先頭から順に流れる）。
			ps := scan.NewParallelSource(httpSrc, fc.ChunkBytes, fc.Parallel)
			defer ps.Close()
			base = ps
		}
		src = scan.NewCachedSource(base, 4<<20, 8)
	}

	lim := req.Limits.WithDefaults(src.Size())
	es := req.Engines[0]
	engine := clamd.New(es.Socket, clamd.Options{
		ChunkBytes:      es.ChunkBytes,
		StreamMaxLength: es.StreamMaxLength,
		ScanTimeout:     time.Duration(lim.MemberScanMs) * time.Millisecond,
	})

	cfg := scan.Config{
		Source:         src,
		Limits:         lim,
		Engine:         engine,
		ChunkBytes:     es.ChunkBytes,
		RangeBytes:     req.RangeBytes,
		OpenRetryWaits: engineRetry(req.EngineRetryMs),
		ProgressEvery:  5 * time.Second,
	}
	if req.ProgressMs > 0 {
		cfg.ProgressEvery = time.Duration(req.ProgressMs) * time.Millisecond
	}
	if httpSrc != nil {
		cfg.Requests = httpSrc.Requests
	}
	if e := req.Early; e != nil {
		cfg.OmitOversizeEarly = e.OmitOversize
		if e.GiveUp {
			g := &scan.GiveUp{Grace: scan.DefaultGiveUpGrace, Hold: scan.DefaultGiveUpHold}
			if e.GiveUpGraceMs > 0 {
				g.Grace = time.Duration(e.GiveUpGraceMs) * time.Millisecond
			}
			if e.GiveUpHoldMs > 0 {
				g.Hold = time.Duration(e.GiveUpHoldMs) * time.Millisecond
			}
			cfg.GiveUp = g
		}
	}
	var mu sync.Mutex
	enc := json.NewEncoder(stderr)
	cfg.Progress = func(p scan.Progress) {
		mu.Lock()
		defer mu.Unlock()
		_ = enc.Encode(progressLine{Type: "progress", BytesRead: p.BytesRead, StreamedBytes: p.StreamedBytes, MembersDone: p.MembersDone, Phase: p.Phase})
	}

	if ctl != nil {
		go readControl(ctl, httpSrc, cancel)
	}
	return emit(scan.Run(ctx, cfg))
}

// readControl は、途中で届く行（新しい URL・止まれ）を読む。
func readControl(in *bufio.Reader, httpSrc *scan.HTTPSource, cancel context.CancelFunc) {
	for {
		line, err := in.ReadSlice('\n')
		if len(line) > 0 {
			var c control
			if json.Unmarshal(line, &c) == nil {
				switch c.Type {
				case "url":
					if httpSrc != nil && c.URL != "" {
						httpSrc.SetURL(c.URL)
					}
				case "cancel":
					cancel()
				}
			}
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return
		}
	}
}

func fetchConfig(f FetchSpec) scan.FetchConfig {
	c := scan.DefaultFetch()
	if f.Retries != nil {
		c.Retries = *f.Retries
	}
	if f.BackoffMs != nil {
		c.Backoff = nil
		for _, ms := range f.BackoffMs {
			c.Backoff = append(c.Backoff, time.Duration(ms)*time.Millisecond)
		}
	}
	if f.URLWaitMs > 0 {
		c.URLWait = time.Duration(f.URLWaitMs) * time.Millisecond
	}
	if f.AttemptTimeoutMs > 0 {
		c.AttemptTimeout = time.Duration(f.AttemptTimeoutMs) * time.Millisecond
	}
	if f.Parallel != nil {
		c.Parallel = *f.Parallel
	}
	if f.ChunkBytes > 0 {
		c.ChunkBytes = f.ChunkBytes
	}
	return c
}

func engineRetry(ms []int64) []time.Duration {
	if ms == nil {
		return []time.Duration{5 * time.Second, 20 * time.Second}
	}
	out := make([]time.Duration, 0, len(ms))
	for _, v := range ms {
		out = append(out, time.Duration(v)*time.Millisecond)
	}
	return out
}

// prepareWorkDir は、作業のフォルダーに残っていた TerAtlas の物（名前が teratlas- で始まる物）だけを消す。
// TerAtlas は作業のフォルダーに何も書かない。ほかの物には触れない。
func prepareWorkDir(dir string) {
	if dir == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "teratlas-") {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
}
