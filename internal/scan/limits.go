package scan

import "time"

// Limits は、1件の仕事の上限。0 の項目は、初期値で埋める。
type Limits struct {
	MaxMembers       int64 `json:"maxMembers"`       // 中身の数
	MaxExpandedBytes int64 `json:"maxExpandedBytes"` // 展開後の合計
	MaxDepth         int   `json:"maxDepth"`         // 入れ子の深さ
	MaxMemberBytes   int64 `json:"maxMemberBytes"`   // 中身1つの大きさ
	OverallMs        int64 `json:"overallMs"`        // 全体の時間
	NoProgressMs     int64 `json:"noProgressMs"`     // 進みが止まってよい時間
	MemberScanMs     int64 `json:"memberScanMs"`     // 中身1つを検査エンジンに流す時間
	MaxDirBytes      int64 `json:"maxDirBytes"`      // 目次の大きさ
	MaxNestedBytes   int64 `json:"maxNestedBytes"`   // 圧縮された入れ子1つの展開後の大きさ
	MaxNestedTotal   int64 `json:"maxNestedTotal"`   // 圧縮された入れ子の合計
}

const (
	miB = int64(1) << 20
	giB = int64(1) << 30
)

// DefaultLimits は、入れ物の大きさから決める初期値。
func DefaultLimits(size int64) Limits {
	var l Limits
	return l.withDefaults(size)
}

func (l Limits) withDefaults(size int64) Limits {
	if l.MaxMembers <= 0 {
		l.MaxMembers = 100000
	}
	if l.MaxExpandedBytes <= 0 {
		// 入れ物の大きさ×50＋4GB と 200GB の小さい方。
		const hardCap = int64(200_000_000_000)
		v := hardCap
		if size >= 0 && size < (hardCap-4_000_000_000)/50 {
			v = size*50 + 4_000_000_000
		}
		l.MaxExpandedBytes = v
	}
	if l.MaxDepth <= 0 {
		l.MaxDepth = 1
	}
	if l.MaxMemberBytes <= 0 {
		l.MaxMemberBytes = 2_000_000_000
	}
	if l.OverallMs <= 0 {
		// 30分＋大きさ÷10MB/秒。
		l.OverallMs = int64(30*time.Minute/time.Millisecond) + size/10_000_000*1000
	}
	if l.NoProgressMs <= 0 {
		l.NoProgressMs = int64(5 * time.Minute / time.Millisecond)
	}
	if l.MemberScanMs <= 0 {
		l.MemberScanMs = int64(10 * time.Minute / time.Millisecond)
	}
	if l.MaxDirBytes <= 0 {
		l.MaxDirBytes = 128 * miB
	}
	if l.MaxNestedBytes <= 0 {
		l.MaxNestedBytes = 256 * miB
	}
	if l.MaxNestedTotal <= 0 {
		l.MaxNestedTotal = 512 * miB
	}
	return l
}

// WithDefaults は、0 の項目を初期値で埋めた物を返す。
func (l Limits) WithDefaults(size int64) Limits { return l.withDefaults(size) }
