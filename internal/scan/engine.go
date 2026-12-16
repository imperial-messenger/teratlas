package scan

import "context"

// VerdictKind は、検査エンジンが中身1つについて返す答えの種類。
type VerdictKind int

const (
	VerdictClean    VerdictKind = iota // 見つからなかった
	VerdictInfected                    // 見つけた（Detection に名前）
	VerdictLimit                       // 上限を超えて調べられなかった
	VerdictError                       // 失敗（ErrKind に種類）
)

// Verdict は、中身1つの検査の答え。
type Verdict struct {
	Kind      VerdictKind
	Detection string
	ErrKind   string
}

// Caps は、検査エンジンが申告する「できること」。
type Caps struct {
	// MaxMemberBytes は、中身1つとして受けられる最大のバイト数。
	MaxMemberBytes int64
}

// Session は、中身1つの受け皿。バイトの流れを Write で受け、Finish で答えを返す。
type Session interface {
	Write(p []byte) (int, error)
	// Finish は、流れの終わりを伝えて答えを受け取る。受け皿は閉じられる。
	// 答えを待つ間は、本体は進みの止まりを見張らない。そのため、待ちに上限をつける（待ちの期限を過ぎたら
	// エラーの答えを返す）のは、エンジンの務め。Abort か、本体の止める合図で、待ちは解かれる。
	Finish() Verdict
	// Abort は、答えを待たずに受け皿を閉じる。
	Abort()
}

// Engine は、検査エンジンに渡す口。TerAtlas の本体は、エンジンが何かを知らない。
// 差し替え・追加は、この4つの動き（名前・できること・開く・書き込みと終わり）で足す。
type Engine interface {
	Name() string
	Caps() Caps
	// Ping は、エンジンが生きているか確かめる。
	Ping(ctx context.Context) error
	// Open は、中身1つの受け皿を開く。失敗は *KindError で返す。
	Open(ctx context.Context) (Session, error)
}
