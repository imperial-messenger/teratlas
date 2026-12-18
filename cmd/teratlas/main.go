// teratlas（TerAtlas）は、大きな圧縮ファイルの中身を、ディスクに書かずに検査エンジン（clamd）へ流して運ぶコマンド。
//
//	teratlas scan [-request 依頼の JSON のファイル]
//	teratlas version
package main

import (
	"io"
	"os"
	"runtime/debug"

	"github.com/imperial-messenger/teratlas/internal/job"
)

// version は、配る物を組み立てるときに -ldflags "-X main.version=v0.1.0" で埋め込む。
var version string

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

// run は、version だけをここで受け持ち、ほかは job.Main にそのまま渡す。
func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 1 && args[0] == "version" {
		info, _ := debug.ReadBuildInfo()
		if _, err := io.WriteString(stdout, "teratlas "+versionString(version, info)+"\n"); err != nil {
			return job.ExitFailure
		}
		return job.ExitOK
	}
	return job.Main(args, stdin, stdout, stderr)
}

// versionString は、埋め込んだ版、Go が持つ版の情報（go install …@v0.1.0 など）、"dev" の順に選ぶ。
func versionString(embedded string, info *debug.BuildInfo) string {
	if embedded != "" {
		return embedded
	}
	if info != nil && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "dev"
}
