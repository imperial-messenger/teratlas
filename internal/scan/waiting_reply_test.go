package scan_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/imperial-messenger/teratlas/internal/clamd"
	"github.com/imperial-messenger/teratlas/internal/scan"
	"github.com/imperial-messenger/teratlas/internal/testutil"
)

// runSlowReply は、流し終えてから reply 秒かけて答える まねの clamd に、1件流す。
func runSlowReply(t *testing.T, data []byte, wait time.Duration, lim scan.Limits, memberScan time.Duration) (scan.Result, time.Duration) {
	t.Helper()
	f := testutil.StartFakeClamd(t)
	f.ScanPerMiB = wait * 1024 * 1024 / time.Duration(len(data)) // 受けた大きさ全体で、ちょうど wait
	eng := clamd.New(f.Socket(), clamd.Options{ChunkBytes: 1000, ScanTimeout: memberScan})
	start := time.Now()
	res := scan.Run(context.Background(), scan.Config{Source: newMem(data), Limits: lim, Engine: eng, ChunkBytes: 1000})
	return res, time.Since(start)
}

// 流し終えたあと、答えを待つ間（進みの数は増えない）は、進みの止まりの見張りで止めない。
func TestWaitingForReplyIsNotNoProgress(t *testing.T) {
	for name, data := range map[string][]byte{
		"1本のファイル": fill(5000),
		"tar":     makeTar(t, []ent{{"a", fill(5000), false}}),
		"zip":     makeZip(t, []ent{{"a", fill(5000), true}}),
	} {
		t.Run(name, func(t *testing.T) {
			res, _ := runSlowReply(t, data, 600*time.Millisecond, scan.Limits{NoProgressMs: 150, MemberScanMs: 5000}, 5*time.Second)
			wantResult(t, res, scan.ResultClean, "")
		})
	}
}

// 答えを待つ間に見つけた物は、ちゃんと infected になる。
func TestSlowReplyStillFindsMarker(t *testing.T) {
	res, _ := runSlowReply(t, withMarker(100, 4000), 600*time.Millisecond, scan.Limits{NoProgressMs: 150, MemberScanMs: 5000}, 5*time.Second)
	wantResult(t, res, scan.ResultInfected, "")
}

// 待ちが memberScanMs を超えたら、今までどおり打ち切る（scan_timeout・clean にしない）。
func TestWaitingBeyondMemberScanIsScanTimeout(t *testing.T) {
	res, took := runSlowReply(t, fill(5000), 3*time.Second, scan.Limits{NoProgressMs: 150, MemberScanMs: 400}, 400*time.Millisecond)
	wantResult(t, res, scan.ResultError, scan.ErrScanTimeout)
	if took > 2*time.Second {
		t.Fatalf("打ち切りが遅い: %v", took)
	}
}

// 全体の時間の上限は、答えを待つ間も効く。
func TestWaitingBeyondOverallIsTimeLimit(t *testing.T) {
	res, took := runSlowReply(t, fill(5000), 3*time.Second, scan.Limits{NoProgressMs: 150, OverallMs: 400, MemberScanMs: 5000}, 5*time.Second)
	wantResult(t, res, scan.ResultSkipped, scan.ReasonTimeLimit)
	if took > 2*time.Second {
		t.Fatalf("止めるのが遅い: %v", took)
	}
}

// 待ちの上限（memberScanMs）が見張りより短ければ、今までどおり scan_timeout。
func TestShortMemberScanBeatsNoProgress(t *testing.T) {
	res, _ := runSlowReply(t, fill(5000), 3*time.Second, scan.Limits{NoProgressMs: 2000, MemberScanMs: 200}, 200*time.Millisecond)
	wantResult(t, res, scan.ResultError, scan.ErrScanTimeout)
}

// 書き込みが失敗したあとに、エンジンが clean と答えても、clean にしない。
type failWriteEngine struct{ scan.Engine }

func (failWriteEngine) Open(context.Context) (scan.Session, error) { return failWriteSession{}, nil }

type failWriteSession struct{}

func (failWriteSession) Write([]byte) (int, error) { return 0, errors.New("write failed") }
func (failWriteSession) Finish() scan.Verdict      { return scan.Verdict{Kind: scan.VerdictClean} }
func (failWriteSession) Abort()                    {}

func TestCleanAfterWriteFailureIsNotClean(t *testing.T) {
	f := testutil.StartFakeClamd(t)
	eng := failWriteEngine{Engine: clamd.New(f.Socket(), clamd.Options{})}
	res := scan.Run(context.Background(), scan.Config{Source: newMem(fill(5000)), Engine: eng, ChunkBytes: 1000})
	wantResult(t, res, scan.ResultError, scan.ErrClamdWrite)
}
