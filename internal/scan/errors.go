package scan

import (
	"errors"
	"strings"
)

// 結果の種類。
const (
	ResultClean    = "clean"
	ResultInfected = "infected"
	ResultSkipped  = "skipped_archive"
	ResultError    = "error"
)

// 「調べきれず」の理由の名前。
const (
	ReasonOversize          = "oversize"           // 中身1つが大きすぎる
	ReasonTooBigTotal       = "too_big_total"      // 展開後の合計が大きすぎる
	ReasonTooMany           = "too_many"           // 中身の数が多すぎる
	ReasonTimeLimit         = "time_limit"         // 全体の時間の上限
	ReasonEncrypted         = "encrypted"          // 暗号つき
	ReasonUnsupportedMethod = "unsupported_method" // 圧縮の方式が対応外
	ReasonUnsupportedFormat = "unsupported_format" // 入れ物として開けない形式
	ReasonUnscannedGap      = "unscanned_gap"      // 数えられない部分が残った
	ReasonNested            = "nested"             // 入れ子の深さ・大きさの上限
	ReasonUnreadable        = "unreadable"         // 読めない・壊れている・食い違い
	ReasonLimitsExceeded    = "limits_exceeded"    // 検査エンジンが上限超えを言った
)

// 失敗（error）の種類の名前。
const (
	ErrDownloadFailed  = "download_failed"
	ErrDownloadTimeout = "download_timeout"
	ErrURLExpired      = "url_expired"
	ErrSizeMismatch    = "size_mismatch"
	ErrNotFound        = "not_found"
	ErrClamdUnreach    = "clamd_unreachable"
	ErrClamdClosed     = "clamd_closed"
	ErrClamdWrite      = "clamd_write_failed"
	ErrScanTimeout     = "scan_timeout"
	ErrEmptyReply      = "empty_reply"
	ErrClamdError      = "clamd_error"
	ErrUnknownReply    = "unknown_reply"
	ErrClamdDown       = "clamd_down"
	ErrNoProgress      = "no_progress"
	ErrCancelled       = "cancelled"
	ErrInternal        = "internal"
)

// KindError は、種類の名前だけを持つ失敗。結果の error に写る。
// メッセージには URL や中身の名前を入れない。
type KindError struct{ Kind string }

func (e *KindError) Error() string { return "teratlas: " + e.Kind }

// 調べきれず（理由つき）。global が真なら、その仕事全体を止める。
type skipErr struct {
	reason string
	global bool
}

func (e *skipErr) Error() string { return "skip: " + e.reason }

func skip(reason string) error       { return &skipErr{reason: reason} }
func skipGlobal(reason string) error { return &skipErr{reason: reason, global: true} }

// retryErr は、検査エンジンが中身の途中で止まった失敗（接続が切れた・書けない・つながらない・空の返事）。
// 中身の初めから流し直せる所では、そこで受けて2回までやり直す。やり直せない所では、そのまま上へ渡す。
type retryErr struct{ kind string }

func (e *retryErr) Error() string { return "teratlas: retry: " + e.kind }

func isRetryKind(kind string) bool {
	switch kind {
	case ErrClamdClosed, ErrClamdWrite, ErrClamdUnreach, ErrEmptyReply:
		return true
	}
	return false
}

// ウイルスが見つかったことを、呼び出しの上へ伝える印。
var errInfected = errors.New("infected")

// 理由の優先順（複数あるとき、結果に出すのは1つ）。
var reasonOrder = []string{
	ReasonOversize, ReasonTooBigTotal, ReasonTooMany, ReasonTimeLimit,
	ReasonEncrypted, ReasonUnsupportedMethod, ReasonUnsupportedFormat,
	ReasonUnscannedGap, ReasonNested, ReasonUnreadable, ReasonLimitsExceeded,
}

func reasonRank(reason string) int {
	base := reason
	if strings.HasPrefix(reason, "nested:") {
		base = ReasonNested
	}
	for i, r := range reasonOrder {
		if r == base {
			return i
		}
	}
	return len(reasonOrder)
}

// 調べた結果のまとめ。優先は infected ＞ error ＞ skipped_archive ＞ clean。
type outcome struct {
	infected string
	err      *KindError
	// skip は、大きさで外した中身（oversize）以外の、検査しきれなかった理由のうち、優先が一番高い物。
	skip string
	// oversize は、1つの大きさの上限を超えて外した中身の数。
	oversize int64
}

func (o *outcome) addSkip(reason string) {
	if reason == ReasonOversize {
		o.oversize++
		return
	}
	if len(reason) > 40 {
		reason = reason[:40]
	}
	if o.skip == "" || reasonRank(reason) < reasonRank(o.skip) {
		o.skip = reason
	}
}
