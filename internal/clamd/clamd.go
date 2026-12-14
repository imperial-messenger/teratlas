// Package clamd は、Unix ソケットで clamd を「呼び出す」だけの検査エンジン。
// INSTREAM（「zINSTREAM\0」＋4バイトの長さ＋かたまりの繰り返し＋長さ0で終わり）で中身を流し、
// 返事（\0 まで）を読む。ソケットだけで、TCP は使わない。
package clamd

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"strings"
	"time"

	"github.com/imperial-messenger/teratlas/internal/scan"
)

// Options は、clamd エンジンの設定。0 の項目は初期値。
type Options struct {
	ChunkBytes      int           // かたまりの大きさ（初期値 1MiB）
	StreamMaxLength int64         // clamd が受ける中身1つの最大（初期値 2,000,000,000）
	ScanTimeout     time.Duration // 中身1つを流して答えを得るまでの上限（初期値 10分）
	DialTimeout     time.Duration // つなぐ上限（初期値 10秒）
}

// Engine は、clamd の検査エンジン。
type Engine struct {
	socket string
	opt    Options
}

// New は、clamd のソケットの道から、検査エンジンを作る。
func New(socket string, opt Options) *Engine {
	if opt.ChunkBytes <= 0 {
		opt.ChunkBytes = 1 << 20
	}
	if opt.StreamMaxLength <= 0 {
		opt.StreamMaxLength = 2_000_000_000
	}
	if opt.ScanTimeout <= 0 {
		opt.ScanTimeout = 10 * time.Minute
	}
	if opt.DialTimeout <= 0 {
		opt.DialTimeout = 10 * time.Second
	}
	return &Engine{socket: socket, opt: opt}
}

func (e *Engine) Name() string { return "clamd" }

func (e *Engine) Caps() scan.Caps { return scan.Caps{MaxMemberBytes: e.opt.StreamMaxLength} }

func (e *Engine) dial(ctx context.Context) (net.Conn, error) {
	d := net.Dialer{Timeout: e.opt.DialTimeout}
	return d.DialContext(ctx, "unix", e.socket)
}

// Ping は、clamd が PONG を返すか確かめる。
func (e *Engine) Ping(ctx context.Context) error {
	conn, err := e.dial(ctx)
	if err != nil {
		return &scan.KindError{Kind: scan.ErrClamdUnreach}
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(e.opt.DialTimeout))
	if _, err := conn.Write([]byte("zPING\x00")); err != nil {
		return &scan.KindError{Kind: scan.ErrClamdWrite}
	}
	reply, _ := readReply(conn)
	if strings.TrimRight(reply, "\x00\n ") != "PONG" {
		return &scan.KindError{Kind: scan.ErrClamdClosed}
	}
	return nil
}

// Open は、中身1つの受け皿（1本の接続）を開く。
func (e *Engine) Open(ctx context.Context) (scan.Session, error) {
	conn, err := e.dial(ctx)
	if err != nil {
		return nil, &scan.KindError{Kind: scan.ErrClamdUnreach}
	}
	_ = conn.SetDeadline(time.Now().Add(e.opt.ScanTimeout))
	if _, err := conn.Write([]byte("zINSTREAM\x00")); err != nil {
		_ = conn.Close()
		return nil, &scan.KindError{Kind: scan.ErrClamdWrite}
	}
	s := &session{conn: conn, chunk: e.opt.ChunkBytes}
	s.stop = context.AfterFunc(ctx, func() { _ = conn.Close() })
	return s, nil
}

type session struct {
	conn     net.Conn
	chunk    int
	writeErr error
	stop     func() bool
}

// Write は、バイトをかたまりに区切って流す。
func (s *session) Write(p []byte) (int, error) {
	if s.writeErr != nil {
		return 0, s.writeErr
	}
	total := 0
	for len(p) > 0 {
		n := len(p)
		if n > s.chunk {
			n = s.chunk
		}
		var hdr [4]byte
		binary.BigEndian.PutUint32(hdr[:], uint32(n))
		bufs := net.Buffers{hdr[:], p[:n]}
		if _, err := bufs.WriteTo(s.conn); err != nil {
			s.writeErr = err
			return total, err
		}
		p = p[n:]
		total += n
	}
	return total, nil
}

// Finish は、長さ0で流れを終えて、返事を読む。
// clamd が上限超えなどで先に返事して切ることがあるので、書き込みの失敗より、返事を優先する。
func (s *session) Finish() scan.Verdict {
	defer s.close()
	if s.writeErr == nil {
		if _, err := s.conn.Write([]byte{0, 0, 0, 0}); err != nil {
			s.writeErr = err
		}
	}
	if s.writeErr != nil {
		_ = s.conn.SetReadDeadline(time.Now().Add(3 * time.Second))
	}
	reply, rerr := readReply(s.conn)
	v := parseReply(reply)
	if strings.TrimRight(reply, "\x00\n ") == "" {
		switch {
		case s.writeErr != nil:
			v = scan.Verdict{Kind: scan.VerdictError, ErrKind: scan.ErrClamdWrite}
		case isTimeout(rerr):
			v = scan.Verdict{Kind: scan.VerdictError, ErrKind: scan.ErrScanTimeout}
		case reply == "":
			v = scan.Verdict{Kind: scan.VerdictError, ErrKind: scan.ErrClamdClosed}
		}
		return v
	}
	if s.writeErr != nil && v.Kind == scan.VerdictClean {
		// 全部を渡せていないのに clean という返事は信じない。
		return scan.Verdict{Kind: scan.VerdictError, ErrKind: scan.ErrClamdWrite}
	}
	return v
}

// Abort は、答えを待たずに閉じる。
func (s *session) Abort() { s.close() }

func (s *session) close() {
	if s.stop != nil {
		s.stop()
	}
	_ = s.conn.Close()
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// readReply は、\0 までの返事を読む（長さに上限をつける）。
func readReply(conn net.Conn) (string, error) {
	var sb strings.Builder
	buf := make([]byte, 512)
	for sb.Len() < 4096 {
		n, err := conn.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if i := indexByte(chunk, 0); i >= 0 {
				sb.Write(chunk[:i+1])
				return sb.String(), nil
			}
			sb.Write(chunk)
		}
		if err != nil {
			return sb.String(), err
		}
	}
	return sb.String(), nil
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}

// parseReply は、clamd の返事を答えに写す。
//
//	stream: OK                 → clean
//	stream: <名前> FOUND       → infected（Heuristics.Limits.Exceeded で始まる名前は limit）
//	… ERROR                    → error（大きさの上限超えは limit）
func parseReply(reply string) scan.Verdict {
	r := strings.TrimRight(reply, "\x00\n ")
	switch {
	case r == "":
		if reply == "" {
			return scan.Verdict{Kind: scan.VerdictError, ErrKind: scan.ErrClamdClosed}
		}
		return scan.Verdict{Kind: scan.VerdictError, ErrKind: scan.ErrEmptyReply}
	case r == "stream: OK":
		return scan.Verdict{Kind: scan.VerdictClean}
	case strings.HasSuffix(r, " FOUND"):
		name := strings.TrimPrefix(strings.TrimSuffix(r, " FOUND"), "stream: ")
		if strings.HasPrefix(name, "Heuristics.Limits.Exceeded") {
			return scan.Verdict{Kind: scan.VerdictLimit}
		}
		return scan.Verdict{Kind: scan.VerdictInfected, Detection: safeDetection(name)}
	case strings.HasSuffix(r, " ERROR"):
		if strings.Contains(strings.ToLower(r), "size limit exceeded") {
			return scan.Verdict{Kind: scan.VerdictLimit}
		}
		return scan.Verdict{Kind: scan.VerdictError, ErrKind: scan.ErrClamdError}
	}
	return scan.Verdict{Kind: scan.VerdictError, ErrKind: scan.ErrUnknownReply}
}

// safeDetection は、検出の名前を [A-Za-z0-9._:+\-/]{1,100} に絞る。
func safeDetection(name string) string {
	var sb strings.Builder
	for _, c := range []byte(name) {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9',
			c == '.', c == '_', c == ':', c == '+', c == '-', c == '/':
			sb.WriteByte(c)
		default:
			sb.WriteByte('_')
		}
		if sb.Len() >= 100 {
			break
		}
	}
	if sb.Len() == 0 {
		return "unknown"
	}
	return sb.String()
}
