# Contributing to TerAtlas / TerAtlas への協力

Thank you for your interest. This page explains how to run the checks and the rules that every change must follow.
協力に関心をもっていただき、ありがとうございます。この文書は、確かめの流し方と、どの変更でも守る決まりを書いています。

## Running the checks / 確かめの流し方

Only the Go standard library is used. Please do not add external dependencies.
Go の標準の部品だけで作っています。外の部品は足さないでください。

```
go build ./...
go test ./...
go test -race -count=1 ./...
go vet ./...
gofmt -l .
```

- `gofmt -l .` must print nothing. `gofmt -l .` が何も出さないこと。
- All tests must pass before you send a change. 変更を出す前に、試験が全部通ること。

### Fuzzing / ファジング

A short fuzzing run over broken zip, tar and gz inputs (Go's built-in fuzzing):
壊れた zip・tar・gz を読ませる短いファジング（Go の fuzz の仕組み）：

```
go test ./internal/scan/ -run '^$' -fuzz FuzzScan -fuzztime 45s -fuzzminimizetime 1s
```

- If the fuzzer finds a failing input, Go saves it under `internal/scan/testdata/fuzz/`. Keep it and add it to your change: it becomes a regression test.
  ファジングが落ちる入力を見つけると、Go が `internal/scan/testdata/fuzz/` に保存します。それを変更に含めてください（再発を防ぐ試験になります）。
- The execution count can sit at 0/sec for a while while Go minimizes an input. `-fuzzminimizetime 1s` shortens that.
  実行数が 0/sec のまま続くのは、Go が入力を小さくしているためです。`-fuzzminimizetime 1s` で短くなります。

## Rules / 決まり

1. **No real malware, and no EICAR files.** Tests use a harmless, self-made byte sequence as the "marker" and a fake scan engine
   (`internal/testutil`). Do not add real virus samples or EICAR strings to the code, the tests, `testdata/`, or an Issue.
   **本物のウイルスも EICAR も使いません。** 試験は、無害な自作の並び（目印）と、まねの検査エンジンを使います。
   コード・試験・`testdata/`・Issue に、本物のウイルスや EICAR の文字列を入れないでください。
2. **Do not bring ClamAV code into this repository.** No copied source, no ported functions, no vendored files, no linking to ClamAV libraries.
   TerAtlas only talks to a running clamd over a Unix socket. Do not add ClamAV itself or its virus definitions either.
   **ClamAV のコードをこのリポジトリに持ち込まないでください。** 写したソース・移した関数・取り込んだファイル・ClamAV のライブラリとの結合は、どれも不可です。
   TerAtlas は、動いている clamd を Unix ソケットで呼ぶだけです。ClamAV 本体も、ウイルスの定義も、入れないでください。
3. **Fail closed.** If TerAtlas is not sure, the result must be "could not fully inspect" or an error — never `clean`.
   迷ったら「調べきれず」か失敗にします。`clean` にしてよいのは、全部のバイトを数えられたときだけです。
4. **Never write archive content to disk, never execute it, never build paths or commands from names inside an archive.**
   中身をディスクに書かない・実行しない・中身の名前から道や命令を作らない。
5. **Do not put URLs, file names or member names into logs, results or progress lines.**
   ログ・結果・進みに、URL・ファイル名・中身の名前を出さない。
6. **Keep the JSON field names of the request, result and progress lines stable.** Other programs call TerAtlas and depend on them.
   `internal/job/wire_test.go` checks this; if you must change a name, change that test deliberately and say so in your change.
   依頼・結果・進みの JSON の項目の名前は変えないでください。呼ぶ側が頼りにしています。`internal/job/wire_test.go` が確かめています。
7. **Do not add a vulnerability report to a public Issue.** See [SECURITY.md](SECURITY.md).
   弱点の知らせは、公開の Issue に書かない。[SECURITY.md](SECURITY.md) を見てください。
8. Keep changes small and focused, with a test for the behavior you changed.
   変更は小さく、変えた動きには試験を付けてください。

## Layout / 構成

- `cmd/teratlas` — the command. コマンド本体。
- `cmd/teratlas-fixture` — a test-only server for huge archives. 大きな入れ物の試験用サーバー。
- `internal/scan` — format detection, opening archives, limits, results. 形式の見分け・開く・上限・結果。
- `internal/clamd` — the clamd engine (Unix socket, INSTREAM). clamd のエンジン。
- `internal/job` — request, result and progress I/O. 依頼・結果・進みの入出力。
- `internal/fixture`, `internal/testutil` — test helpers. 試験の道具。
