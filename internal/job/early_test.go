package job

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/imperial-messenger/teratlas/internal/testutil"
)

const reqBase = `{"type":"scan","v":1,"source":{"kind":"file","path":"/x"},"engines":[{"kind":"clamd","socket":"s"}]`

// 新しい項目（early）が読める。0・無しは初期値、負の値は断る。なくても今までの依頼は通る。
func TestWireRequestEarly(t *testing.T) {
	r, err := ParseRequest([]byte(reqBase + `,"early":{"omitOversize":true,"giveUp":true,"giveUpGraceMs":1000,"giveUpHoldMs":2000}}`))
	if err != nil {
		t.Fatal(err)
	}
	if r.Early == nil || !r.Early.OmitOversize || !r.Early.GiveUp || r.Early.GiveUpGraceMs != 1000 || r.Early.GiveUpHoldMs != 2000 {
		t.Fatalf("%+v", r.Early)
	}
	if r, err = ParseRequest([]byte(reqBase + `}`)); err != nil || r.Early != nil {
		t.Fatalf("early が無い依頼が通らない・動き出している: %v %+v", err, r)
	}
	if r, err = ParseRequest([]byte(reqBase + `,"early":{}}`)); err != nil || r.Early == nil || r.Early.OmitOversize || r.Early.GiveUp {
		t.Fatalf("空の early は何も頼まない: %v %+v", err, r)
	}
	for _, bad := range []string{
		`,"early":{"giveUpGraceMs":-1}}`,
		`,"early":{"giveUpHoldMs":-1}}`,
		`,"early":{"unknown":true}}`,
		`,"early":1}`,
	} {
		if _, err := ParseRequest([]byte(reqBase + bad)); err == nil {
			t.Fatalf("断られていない: %s", bad)
		}
	}
}

// 外した数が、結果の omitted に出る（流す前に外す頼みの有る無しで同じ）。数 0 のときは出ない。
func TestResultOmittedOnTheWire(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range []struct {
		name string
		n    int
	}{{"a", 100}, {"b", 5000}, {"c", 6000}} {
		fw, err := w.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fw.Write(bytes.Repeat([]byte("x"), e.n)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "in.zip")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(extra string) map[string]any {
		var out, errOut bytes.Buffer
		if code := Main([]string{"scan"}, strings.NewReader(request(p, f.Socket(), extra)+"\n"), &out, &errOut); code != ExitOK {
			t.Fatalf("終了コード %d: %s", code, errOut.String())
		}
		return parseResult(t, out.Bytes())
	}
	for _, extra := range []string{
		`,"limits":{"maxMemberBytes":1000}`,
		`,"limits":{"maxMemberBytes":1000},"early":{"omitOversize":true}`,
		`,"limits":{"maxMemberBytes":1000},"early":{"omitOversize":true,"giveUp":true}`,
	} {
		m := run(extra)
		om, ok := m["omitted"].(map[string]any)
		if m["result"] != "skipped_archive" || m["reason"] != "oversize" || !ok || om["oversize"] != float64(2) || om["other"] != false {
			t.Fatalf("%s：%v", extra, m)
		}
		mustKeys(t, "omitted", om, "oversize", "other")
		mustKeys(t, "skipped_archive", m, "type", "result", "reason", "omitted", "scannedBytes", "stats")
	}
	m := run(``) // 上限が足りていれば、数 0 ＝ omitted は出ない
	mustKeys(t, "clean", m, "type", "result", "scannedBytes", "stats")
}
