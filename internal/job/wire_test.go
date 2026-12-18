package job

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/imperial-messenger/teratlas/internal/testutil"
)

// 呼ぶ側（別のプログラム）が頼りにしている JSON の項目の名前が、名前の変更や手直しで変わっていないことを確かめる。
// 項目の名前を変える・消すときは、呼ぶ側と一緒に直すこと。

func keysOf(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func mustKeys(t *testing.T, what string, m map[string]any, want ...string) {
	t.Helper()
	sort.Strings(want)
	if got := keysOf(m); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("%s の項目が違う：got %v want %v", what, got, want)
	}
}

// 依頼：呼ぶ側が送る項目の名前が、そのまま受け付けられる（知らない項目は断られる）。
func TestWireRequestFieldNames(t *testing.T) {
	full := `{"type":"scan","v":1,
 "source":{"kind":"url","url":"http://127.0.0.1:1/x"},
 "size":53687091200,
 "limits":{"maxMembers":100000,"maxExpandedBytes":200000000000,"maxDepth":1,
           "maxMemberBytes":2000000000,"overallMs":7200000,"noProgressMs":300000,"memberScanMs":600000},
 "engines":[{"kind":"clamd","socket":"/run/clamav/clamd.ctl","chunkBytes":1048576}],
 "workDir":"/tmp/w","rangeBytes":67108864,
 "fetch":{"retries":3,"backoffMs":[10,20],"urlWaitMs":1000,"attemptTimeoutMs":1000,"parallel":4,"chunkBytes":1048576},
 "progressMs":5000,"engineRetryMs":[1,2]}`
	r, err := ParseRequest([]byte(full))
	if err != nil {
		t.Fatalf("呼ぶ側の依頼の形が受け付けられない：%v", err)
	}
	if r.Type != "scan" || r.V != 1 || r.Source.Kind != "url" || r.Size != 53687091200 ||
		r.Limits.MaxMembers != 100000 || r.Engines[0].Socket != "/run/clamav/clamd.ctl" || r.WorkDir != "/tmp/w" || r.RangeBytes != 67108864 {
		t.Fatalf("読み取りが食い違う：%+v", r)
	}
	if r.Fetch.Parallel == nil || *r.Fetch.Parallel != 4 || r.Fetch.ChunkBytes != 1048576 {
		t.Fatalf("fetch の並べ方の項目が読めていない：%+v", r.Fetch)
	}
	if _, err := ParseRequest([]byte(`{"type":"scan","v":1,"source":{"kind":"file","path":"a"},"engines":[{"kind":"clamd","socket":"s"}],"unknownField":1}`)); err == nil {
		t.Fatal("知らない項目が断られていない")
	}
}

// 結果：種類ごとの項目の名前。
func TestWireResultFieldNames(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	dir := t.TempDir()

	run := func(path string) map[string]any {
		var out, errOut bytes.Buffer
		code := Main([]string{"scan"}, strings.NewReader(request(path, f.Socket(), "")+"\n"), &out, &errOut)
		if code != ExitOK {
			t.Fatalf("終了コード %d", code)
		}
		return parseResult(t, out.Bytes())
	}

	clean := run(writeZip(t, dir, []byte("hello")))
	if clean["type"] != "result" || clean["result"] != "clean" {
		t.Fatalf("%v", clean)
	}
	mustKeys(t, "clean", clean, "type", "result", "scannedBytes", "stats")
	stats, ok := clean["stats"].(map[string]any)
	if !ok {
		t.Fatalf("stats が入れ物でない：%v", clean["stats"])
	}
	for _, k := range []string{"members", "expandedBytes", "depth", "ms"} {
		if _, ok := stats[k]; !ok {
			t.Fatalf("stats に %s が無い：%v", k, keysOf(stats))
		}
	}

	infected := run(writeZip(t, dir, append([]byte("xx"), testutil.Marker...)))
	if infected["result"] != "infected" || infected["detection"] == nil {
		t.Fatalf("%v", infected)
	}
	mustKeys(t, "infected", infected, "type", "result", "detection", "scannedBytes", "stats")

	var out, errOut bytes.Buffer
	missing := fmt.Sprintf(`{"type":"scan","v":1,"source":{"kind":"file","path":%q},"engines":[{"kind":"clamd","socket":%q}]}`, dir+"/none.zip", f.Socket())
	if code := Main([]string{"scan"}, strings.NewReader(missing+"\n"), &out, &errOut); code != ExitOK {
		t.Fatalf("終了コード %d", code)
	}
	bad := parseResult(t, out.Bytes())
	if bad["result"] != "error" || bad["errorKind"] != "not_found" {
		t.Fatalf("%v", bad)
	}
	mustKeys(t, "error", bad, "type", "result", "errorKind", "scannedBytes", "stats")
}

// 進み：項目の名前（streamedBytes が目安）。
func TestWireProgressFieldNames(t *testing.T) {
	b, err := json.Marshal(progressLine{Type: "progress", BytesRead: 1, StreamedBytes: 2, MembersDone: 3, Phase: "scan"})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	mustKeys(t, "progress", m, "type", "bytesRead", "streamedBytes", "membersDone", "phase")
	if m["type"] != "progress" || m["streamedBytes"] != float64(2) {
		t.Fatalf("%v", m)
	}
}

// 引数なし・scan 以外は、使い方の1行を出して終了コード 2。
func TestUsageLine(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := Main(nil, strings.NewReader(""), &out, &errOut); code != ExitBadReq {
		t.Fatalf("終了コード %d", code)
	}
	if got := errOut.String(); got != "usage: teratlas scan [-request file] | teratlas version\n" || out.Len() != 0 {
		t.Fatalf("使い方の行が違う：%q（標準出力 %q）", got, out.String())
	}
}
