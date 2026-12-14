// teratlas（TerAtlas）は、大きな圧縮ファイルの中身を、ディスクに書かずに検査エンジン（clamd）へ流して運ぶコマンド。
//
//	teratlas scan [-request 依頼の JSON のファイル]
package main

import (
	"os"

	"github.com/imperial-messenger/teratlas/internal/job"
)

func main() {
	os.Exit(job.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
