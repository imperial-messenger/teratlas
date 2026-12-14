package clamd

import (
	"context"
	"testing"

	"github.com/imperial-messenger/teratlas/internal/scan"
	"github.com/imperial-messenger/teratlas/internal/testutil"
)

func TestParseReply(t *testing.T) {
	cases := []struct {
		reply string
		want  scan.Verdict
	}{
		{"stream: OK\x00", scan.Verdict{Kind: scan.VerdictClean}},
		{"stream: Test.Name-1 FOUND\x00", scan.Verdict{Kind: scan.VerdictInfected, Detection: "Test.Name-1"}},
		{"stream: Heuristics.Limits.Exceeded.MaxScanSize FOUND\x00", scan.Verdict{Kind: scan.VerdictLimit}},
		{"INSTREAM size limit exceeded. ERROR\x00", scan.Verdict{Kind: scan.VerdictLimit}},
		{"something ERROR\x00", scan.Verdict{Kind: scan.VerdictError, ErrKind: scan.ErrClamdError}},
		{"\x00", scan.Verdict{Kind: scan.VerdictError, ErrKind: scan.ErrEmptyReply}},
		{"", scan.Verdict{Kind: scan.VerdictError, ErrKind: scan.ErrClamdClosed}},
		{"hello\x00", scan.Verdict{Kind: scan.VerdictError, ErrKind: scan.ErrUnknownReply}},
	}
	for _, c := range cases {
		if got := parseReply(c.reply); got != c.want {
			t.Errorf("%q: %+v（期待 %+v）", c.reply, got, c.want)
		}
	}
}

func TestSafeDetection(t *testing.T) {
	if got := safeDetection("a b$c/é"); got != "a_b_c/__" {
		t.Fatalf("%q", got)
	}
	if got := safeDetection(""); got != "unknown" {
		t.Fatalf("%q", got)
	}
	long := make([]byte, 300)
	for i := range long {
		long[i] = 'x'
	}
	if got := safeDetection(string(long)); len(got) != 100 {
		t.Fatalf("長さ %d", len(got))
	}
}

func TestPingAndStream(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	e := New(f.Socket(), Options{ChunkBytes: 7})
	ctx := context.Background()
	if err := e.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	s, err := e.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write([]byte("hello, ")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Write(append([]byte("this is a long text with "), testutil.Marker...)); err != nil {
		t.Fatal(err)
	}
	v := s.Finish()
	if v.Kind != scan.VerdictInfected || v.Detection != "Test.TerAtlas.Marker" {
		t.Fatalf("%+v", v)
	}
	// 目印なし
	s, err = e.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = s.Write([]byte("nothing here"))
	if v := s.Finish(); v.Kind != scan.VerdictClean {
		t.Fatalf("%+v", v)
	}
}

func TestUnreachable(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	e := New(f.Socket(), Options{})
	f.Stop()
	if _, err := e.Open(context.Background()); err == nil {
		t.Fatal("つながらないはず")
	}
	if err := e.Ping(context.Background()); err == nil {
		t.Fatal("つながらないはず")
	}
}
