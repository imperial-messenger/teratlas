package main

import (
	"bytes"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/imperial-messenger/teratlas/internal/job"
)

// version は、版を1行出して終了コード 0。
func TestVersionCommand(t *testing.T) {
	old := version
	defer func() { version = old }()
	version = "v9.8.7"

	var out, errOut bytes.Buffer
	if code := run([]string{"version"}, strings.NewReader(""), &out, &errOut); code != job.ExitOK {
		t.Fatalf("終了コード %d", code)
	}
	if out.String() != "teratlas v9.8.7\n" || errOut.Len() != 0 {
		t.Fatalf("標準出力 %q（標準エラー %q）", out.String(), errOut.String())
	}
}

func TestVersionString(t *testing.T) {
	info := func(v string) *debug.BuildInfo { return &debug.BuildInfo{Main: debug.Module{Version: v}} }
	for _, c := range []struct {
		embedded string
		info     *debug.BuildInfo
		want     string
	}{
		{"v0.1.0", info("v0.0.1"), "v0.1.0"},
		{"", info("v0.1.0"), "v0.1.0"},
		{"", info("(devel)"), "dev"},
		{"", info(""), "dev"},
		{"", nil, "dev"},
	} {
		if got := versionString(c.embedded, c.info); got != c.want {
			t.Errorf("versionString(%q, %v) = %q（期待 %q）", c.embedded, c.info, got, c.want)
		}
	}
}

// version 以外は job.Main にそのまま渡る（scan の動き・使い方の行は job の側で決まる）。
func TestOtherArgsGoToJob(t *testing.T) {
	for _, args := range [][]string{nil, {"other"}, {"version", "extra"}, {"scan"}} {
		var out, errOut, wantOut, wantErr bytes.Buffer
		code := run(args, strings.NewReader("{}\n"), &out, &errOut)
		want := job.Main(args, strings.NewReader("{}\n"), &wantOut, &wantErr)
		if code != want || out.String() != wantOut.String() || errOut.String() != wantErr.String() {
			t.Errorf("%q：終了コード %d（期待 %d）・標準エラー %q（期待 %q）", args, code, want, errOut.String(), wantErr.String())
		}
	}
}
