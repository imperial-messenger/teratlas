package job

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/imperial-messenger/teratlas/internal/testutil"
)

func writeZip(t *testing.T, dir string, payload []byte) string {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	fw, err := w.Create("a")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "in.zip")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func request(path, socket string, extra string) string {
	return fmt.Sprintf(`{"type":"scan","v":1,"source":{"kind":"file","path":%q},"engines":[{"kind":"clamd","socket":%q}]%s}`, path, socket, extra)
}

func parseResult(t *testing.T, out []byte) map[string]any {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 1 {
		t.Fatalf("結果は1行のはず: %q", out)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestScanFileViaStdin(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	dir := t.TempDir()
	p := writeZip(t, dir, append([]byte("xx"), testutil.Marker...))
	var out, errOut bytes.Buffer
	code := Main([]string{"scan"}, strings.NewReader(request(p, f.Socket(), "")+"\n"), &out, &errOut)
	if code != ExitOK {
		t.Fatalf("終了コード %d", code)
	}
	m := parseResult(t, out.Bytes())
	if m["type"] != "result" || m["result"] != "infected" || m["detection"] != "Test.TerAtlas.Marker" {
		t.Fatalf("%v", m)
	}
}

func TestScanCleanHasScannedBytes(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	p := writeZip(t, t.TempDir(), []byte("nothing"))
	st, _ := os.Stat(p)
	var out, errOut bytes.Buffer
	if code := Main([]string{"scan"}, strings.NewReader(request(p, f.Socket(), "")), &out, &errOut); code != ExitOK {
		t.Fatalf("終了コード %d", code)
	}
	m := parseResult(t, out.Bytes())
	if m["result"] != "clean" || int64(m["scannedBytes"].(float64)) != st.Size() {
		t.Fatalf("%v", m)
	}
}

func TestScanFileViaRequestFile(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	dir := t.TempDir()
	p := writeZip(t, dir, []byte("nothing"))
	rp := filepath.Join(dir, "req.json")
	if err := os.WriteFile(rp, []byte(request(p, f.Socket(), "")), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := Main([]string{"scan", "-request", rp}, strings.NewReader(""), &out, &errOut); code != ExitOK {
		t.Fatalf("終了コード %d", code)
	}
	if m := parseResult(t, out.Bytes()); m["result"] != "clean" {
		t.Fatalf("%v", m)
	}
}

func TestBadRequests(t *testing.T) {
	cases := []string{
		``,
		`not json`,
		`{"type":"scan","v":2}`,
		`{"type":"scan","v":1,"source":{"kind":"file","path":"/x"},"engines":[]}`,
		`{"type":"scan","v":1,"source":{"kind":"file","path":"/x"},"engines":[{"kind":"other","socket":"s"}]}`,
		`{"type":"scan","v":1,"source":{"kind":"url","url":"http://x"},"engines":[{"kind":"clamd","socket":"s"}]}`, // 大きさが無い
		`{"type":"scan","v":1,"source":{"kind":"file","path":"/x"},"engines":[{"kind":"clamd","socket":"s"}],"unknown":1}`,
	}
	for _, c := range cases {
		var out, errOut bytes.Buffer
		if code := Main([]string{"scan"}, strings.NewReader(c+"\n"), &out, &errOut); code != ExitBadReq {
			t.Errorf("%q: 終了コード %d", c, code)
		}
		if out.Len() != 0 {
			t.Errorf("%q: 結果を出してはいけない", c)
		}
	}
	var out, errOut bytes.Buffer
	if code := Main([]string{"other"}, strings.NewReader(""), &out, &errOut); code != ExitBadReq {
		t.Errorf("知らない命令: %d", code)
	}
}

func TestMissingFileIsErrorResult(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	var out, errOut bytes.Buffer
	code := Main([]string{"scan"}, strings.NewReader(request("/no/such/file", f.Socket(), "")), &out, &errOut)
	if code != ExitOK {
		t.Fatalf("終了コード %d", code)
	}
	if m := parseResult(t, out.Bytes()); m["result"] != "error" || m["errorKind"] != "not_found" {
		t.Fatalf("%v", m)
	}
}

func TestSizeMismatchIsError(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	p := writeZip(t, t.TempDir(), []byte("x"))
	var out, errOut bytes.Buffer
	Main([]string{"scan"}, strings.NewReader(request(p, f.Socket(), `,"size":5`)), &out, &errOut)
	if m := parseResult(t, out.Bytes()); m["errorKind"] != "size_mismatch" {
		t.Fatalf("%v", m)
	}
}

func TestEngineDownIsErrorResult(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	sock := f.Socket()
	f.Stop()
	p := writeZip(t, t.TempDir(), []byte("x"))
	var out, errOut bytes.Buffer
	code := Main([]string{"scan"}, strings.NewReader(request(p, sock, `,"engineRetryMs":[]`)), &out, &errOut)
	if code != ExitOK {
		t.Fatalf("終了コード %d", code)
	}
	if m := parseResult(t, out.Bytes()); m["result"] != "error" || m["errorKind"] != "clamd_down" {
		t.Fatalf("%v", m)
	}
}

func TestProgressLinesOnStderr(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	f.DelayPerChunk = 15 * time.Millisecond
	payload := bytes.Repeat([]byte("abcdefgh"), 5000) // 40KB
	p := writeZip(t, t.TempDir(), payload)
	var out, errOut bytes.Buffer
	req := fmt.Sprintf(`{"type":"scan","v":1,"source":{"kind":"file","path":%q},"engines":[{"kind":"clamd","socket":%q,"chunkBytes":2000}],"progressMs":20}`, p, f.Socket())
	if code := Main([]string{"scan"}, strings.NewReader(req), &out, &errOut); code != ExitOK {
		t.Fatalf("終了コード %d", code)
	}
	var last int64 = -1
	count := 0
	for _, line := range strings.Split(strings.TrimSpace(errOut.String()), "\n") {
		var pl struct {
			Type          string `json:"type"`
			StreamedBytes int64  `json:"streamedBytes"`
		}
		if err := json.Unmarshal([]byte(line), &pl); err != nil || pl.Type != "progress" {
			t.Fatalf("標準エラーは進みの JSON の行だけのはず: %q", line)
		}
		if pl.StreamedBytes < last {
			t.Fatalf("流したバイト数が減った")
		}
		last = pl.StreamedBytes
		count++
	}
	if count < 3 || last <= 0 {
		t.Fatalf("進みの行が少ない: %d 行・最後 %d", count, last)
	}
}

func TestCancelLine(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	f.DelayPerChunk = 2 * time.Second
	p := writeZip(t, t.TempDir(), bytes.Repeat([]byte("abcdefgh"), 5000))
	pr, pw := io.Pipe()
	var out, errOut bytes.Buffer
	done := make(chan int)
	go func() { done <- Main([]string{"scan"}, pr, &out, &errOut) }()
	_, _ = io.WriteString(pw, request(p, f.Socket(), "")+"\n")
	time.Sleep(200 * time.Millisecond)
	_, _ = io.WriteString(pw, `{"type":"cancel"}`+"\n")
	select {
	case code := <-done:
		if code != ExitOK {
			t.Fatalf("終了コード %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("止まれの行で止まらない")
	}
	_ = pw.Close()
	if m := parseResult(t, out.Bytes()); m["result"] != "error" || m["errorKind"] != "cancelled" {
		t.Fatalf("%v", m)
	}
}
