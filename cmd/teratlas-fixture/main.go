// teratlas-fixture は、大きな入れ物（tar・zip）を、ディスクに置かずに HTTP の Range で返す試験用の小さなサーバー。
// 同じ入れ物を、そのまま標準出力に書き出す（emit）こともできる。
// 127.0.0.1 の上だけで待ち受ける。
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/imperial-messenger/teratlas/internal/fixture"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

// parseSize は、"50GB"（10 の累乗）・"1GiB"（2 の累乗）・数字だけ、を読む。
func parseSize(s string) (int64, error) {
	units := []struct {
		suf string
		mul int64
	}{
		{"KIB", 1 << 10}, {"MIB", 1 << 20}, {"GIB", 1 << 30}, {"TIB", 1 << 40},
		{"KB", 1000}, {"MB", 1000 * 1000}, {"GB", 1000 * 1000 * 1000}, {"TB", 1000 * 1000 * 1000 * 1000},
		{"B", 1},
	}
	u := strings.ToUpper(strings.TrimSpace(s))
	mul := int64(1)
	for _, x := range units {
		if strings.HasSuffix(u, x.suf) {
			u, mul = strings.TrimSuffix(u, x.suf), x.mul
			break
		}
	}
	n, err := strconv.ParseInt(strings.TrimSpace(u), 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("bad size %q", s)
	}
	return n * mul, nil
}

type sizeFlag struct{ v int64 }

func (f *sizeFlag) String() string { return strconv.FormatInt(f.v, 10) }
func (f *sizeFlag) Set(s string) error {
	v, err := parseSize(s)
	f.v = v
	return err
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("teratlas-fixture", flag.ContinueOnError)
	fs.SetOutput(stderr)
	mode := fs.String("mode", "serve", "serve（Range で返す）か emit（標準出力に書き出す）")
	format := fs.String("format", "tar", "tar・zip（無圧縮）。emit なら targz・zipdeflate も")
	members := fs.Int64("members", 0, "中身の数")
	var memberSize, total sizeFlag
	memberSize.v = 1 << 20
	fs.Var(&memberSize, "member-size", "中身1つの大きさ（例 1GB・1MiB）")
	fs.Var(&total, "total", "全体のおよその大きさ。-members が 0 のとき、中身の数をここから決める")
	fill := fs.String("fill", "random", "中身の埋め方：random・zero・text")
	marker := fs.String("marker", "none", "目印を置く中身：none・first・middle・last")
	markerAt := fs.String("marker-at", "end", "中身の中の目印の位置：start・middle・end")
	level := fs.Int("level", 1, "emit の圧縮の強さ（targz・zipdeflate）")
	out := fs.String("out", "", "emit の書き出し先のファイル（なければ標準出力）")
	addr := fs.String("addr", "127.0.0.1:0", "待ち受ける所（127.0.0.1 だけ）")
	expire := fs.Duration("expire-after", 0, "1つの URL が使える時間。過ぎると 403（0 なら期限なし）")
	cutEvery := fs.Int("cut-every", 0, "n 回目ごとの範囲読みを、半分まで返して切る")
	errEvery := fs.Int("error-every", 0, "n 回目ごとの範囲読みに 503 を返す")
	delay := fs.Duration("delay", 0, "返事を始める前の遅れ")
	var bandwidth sizeFlag
	fs.Var(&bandwidth, "bandwidth", "全部の接続を合わせた、1秒に返せる大きさの上限（例 10MB。回線の上限の模擬・0 なら上限なし）")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	n := *members
	if n == 0 {
		n = 1
		if total.v > 0 && memberSize.v > 0 {
			n = max(1, (total.v+memberSize.v/2)/memberSize.v)
		}
	}
	spec := fixture.Spec{
		Format: *format, Members: n, MemberSize: memberSize.v, Fill: *fill,
		MarkerMember: -1,
	}
	switch *marker {
	case "none":
	case "first":
		spec.MarkerMember = 0
	case "middle":
		spec.MarkerMember = (n - 1) / 2
	case "last":
		spec.MarkerMember = n - 1
	default:
		fmt.Fprintln(stderr, "marker must be none, first, middle or last")
		return 2
	}
	mlen := int64(len(fixture.DefaultMarker))
	switch *markerAt {
	case "start":
		spec.MarkerAt = 0
	case "middle":
		spec.MarkerAt = (memberSize.v - mlen) / 2
	case "end":
		spec.MarkerAt = memberSize.v - mlen
	default:
		fmt.Fprintln(stderr, "marker-at must be start, middle or end")
		return 2
	}

	switch *mode {
	case "emit":
		if *out == "" {
			if err := fixture.Emit(stdout, spec, *level); err != nil {
				fmt.Fprintln(stderr, "error:", err)
				return 1
			}
			return 0
		}
		f, err := os.Create(*out)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		bw := bufio.NewWriterSize(f, 4<<20)
		err = fixture.Emit(bw, spec, *level)
		if err == nil {
			err = bw.Flush()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "{\"type\":\"emitted\",\"members\":%d,\"memberSize\":%d}\n", spec.Members, spec.MemberSize)
		return 0
	case "serve":
	default:
		fmt.Fprintln(stderr, "mode must be serve or emit")
		return 2
	}

	img, err := fixture.New(spec)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil || (host != "127.0.0.1" && host != "::1" && host != "localhost") {
		fmt.Fprintln(stderr, "addr must be on 127.0.0.1")
		return 2
	}
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	srv := fixture.NewServer(fixture.ServerOptions{
		Image: img, ExpireAfter: *expire, CutEvery: *cutEvery, ErrorEvery: *errEvery, Delay: *delay,
		BytesPerSec: bandwidth.v,
	})
	srv.Base = "http://" + ln.Addr().String()
	hs := &http.Server{Handler: srv.Handler()}

	enc := json.NewEncoder(stdout)
	_ = enc.Encode(map[string]any{
		"type": "ready", "url": srv.URL(1), "renewUrl": srv.Base + "/renew", "statsUrl": srv.Base + "/stats",
		"size": img.Size(), "info": img.Info(),
	})

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	errc := make(chan error, 1)
	go func() { errc <- hs.Serve(ln) }()
	select {
	case <-ctx.Done():
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
	}
	sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = hs.Shutdown(sctx)
	_ = enc.Encode(map[string]any{"type": "stats", "stats": srv.Stats()})
	return 0
}
