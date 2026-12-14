package job

import (
	"archive/zip"
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/imperial-messenger/teratlas/internal/testutil"
)

func reqWithFetch(fetch string) []byte {
	return []byte(`{"type":"scan","v":1,"source":{"kind":"file","path":"a"},"engines":[{"kind":"clamd","socket":"s"}],"fetch":` + fetch + `}`)
}

// 並べ方の項目は任意。範囲の外・先読みで持つ量が上限を超える値は、依頼が正しくない。
func TestFetchSpreadValidation(t *testing.T) {
	good := []string{
		`{}`, `{"parallel":1}`, `{"parallel":32}`, `{"chunkBytes":65536}`, `{"chunkBytes":268435456,"parallel":4}`,
		`{"parallel":8,"chunkBytes":16777216}`, `{"retries":3}`,
	}
	for _, g := range good {
		if _, err := ParseRequest(reqWithFetch(g)); err != nil {
			t.Errorf("%s：受け付けられない: %v", g, err)
		}
	}
	bad := []string{
		`{"parallel":0}`, `{"parallel":-1}`, `{"parallel":33}`, `{"chunkBytes":-1}`, `{"chunkBytes":65535}`,
		`{"chunkBytes":268435457}`, `{"chunkBytes":268435456,"parallel":5}`, `{"parallel":"4"}`, `{"parallel":2.5}`,
	}
	for _, b := range bad {
		if _, err := ParseRequest(reqWithFetch(b)); err == nil {
			t.Errorf("%s：断られていない", b)
		}
	}
}

// 初期値は、並べる（8 本・16MiB）。依頼で変えられる。先読みで持つ量の最大は、初期値で 128MiB。
func TestFetchConfigDefaultsAndOverrides(t *testing.T) {
	c := fetchConfig(FetchSpec{})
	if c.Parallel != 8 || c.ChunkBytes != 16<<20 { // 初期値を変えるときは、報告のメモリーの見立ても直す
		t.Fatalf("初期値が違う: %+v", c)
	}
	if c.Parallel*int(c.ChunkBytes) != 128<<20 {
		t.Fatalf("先読みで持つ量の最大が 128MiB でない")
	}
	one := 1
	c = fetchConfig(FetchSpec{Parallel: &one, ChunkBytes: 1 << 20})
	if c.Parallel != 1 || c.ChunkBytes != 1<<20 {
		t.Fatalf("依頼の値が使われていない: %+v", c)
	}
}

// zipBytes は、payload を無圧縮（方式 0）で1つ入れた zip。
func zipBytes(t *testing.T, payload []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	fw, err := w.CreateHeader(&zip.FileHeader{Name: "a", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func urlRequest(url, socket string, size int, fetch string) string {
	return fmt.Sprintf(`{"type":"scan","v":1,"source":{"kind":"url","url":%q},"size":%d,"engines":[{"kind":"clamd","socket":%q,"chunkBytes":4096}],"rangeBytes":65536,"fetch":%s}`, url, size, socket, fetch)
}

// URL の依頼が、並べても並べなくても、同じ結果（clean・infected）になる。並べたときは、同時の要求が 2 本以上になる。
func TestURLScanSameResultParallelOrNot(t *testing.T) {
	for _, marker := range []bool{false, true} {
		payload := bytes.Repeat([]byte("abcdefghijklmnop"), 40_000) // 640KB
		if marker {
			payload = append(payload, testutil.Marker...)
		}
		data := zipBytes(t, payload)
		var inflight, maxSeen atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cur := inflight.Add(1)
			defer inflight.Add(-1)
			for {
				m := maxSeen.Load()
				if cur <= m || maxSeen.CompareAndSwap(m, cur) {
					break
				}
			}
			time.Sleep(3 * time.Millisecond)
			http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(data))
		}))
		results := map[string]map[string]any{}
		var seenParallel int64
		for name, fetch := range map[string]string{
			"serial":   `{"parallel":1}`,
			"parallel": `{"parallel":4,"chunkBytes":65536}`,
			"default":  `{}`,
		} {
			f := testutil.StartFakeClamd(t)
			maxSeen.Store(0)
			var out, errOut bytes.Buffer
			code := Main([]string{"scan"}, strings.NewReader(urlRequest(srv.URL, f.Socket(), len(data), fetch)+"\n"), &out, &errOut)
			if code != ExitOK {
				t.Fatalf("%s：終了コード %d", name, code)
			}
			results[name] = parseResult(t, out.Bytes())
			if name == "parallel" {
				seenParallel = maxSeen.Load()
			}
		}
		srv.Close()
		want := "clean"
		if marker {
			want = "infected"
		}
		for name, m := range results {
			if m["result"] != want {
				t.Fatalf("marker=%v %s：%v", marker, name, m)
			}
			if m["scannedBytes"] != results["serial"]["scannedBytes"] {
				t.Fatalf("marker=%v %s：scannedBytes が違う", marker, name)
			}
		}
		if seenParallel < 2 {
			t.Fatalf("並べたのに同時の要求が増えていない: %d", seenParallel)
		}
	}
}
