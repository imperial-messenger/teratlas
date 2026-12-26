# TerAtlas

**TerAtlas is a carrier for virus scanning of large archives. It is used together with the ClamAV® antivirus engine.**
TerAtlas streams through an archive and carries each member to ClamAV; ClamAV does the recognizing.
**They run together, but they are distributed separately.**

The name is *Tera* + *Atlas*: the figure who carries something huge on their shoulders.

- English: this page (first half)
- 日本語：このページの後半（[日本語](#日本語)）

## What it does

- **Inspects the contents of archives up to 1 TB.** It opens zip, tar and gz (including tar.gz) and streams every member, one by one, to the scan engine.
- **Never writes to disk.** Members are not extracted anywhere.
- **Memory does not grow with the size of the archive.** It stays at a fixed amount (a read window plus a small budget for small nested archives).
- **Never says "clean" when it is not sure.** A broken, odd or unreadable archive always ends as "could not fully inspect" (`skipped_archive`) or as a failure (`error`) — never as `clean`.
- Works on the archive as a seekable source: a local file, or a signed URL read with HTTP Range requests (resumes from the cut position on a dropped connection; accepts a renewed URL when the old one expires).

## What it cannot do

- Archive formats other than zip, tar and gz (7z, rar, bz2, xz, zstd, split archives, sparse tar files, …) are reported as "could not fully inspect" (`unsupported_format`).
- Encrypted members are reported as "could not fully inspect" (`encrypted`).
- A **single** file larger than 2,000,000,000 bytes inside an archive cannot be inspected completely; it is reported honestly as "could not fully inspect" (`oversize`), and how many such members were left out is reported in `omitted`.
- TerAtlas does not recognize malware by itself. What is found depends entirely on ClamAV and its definitions.

## Measured results

Measured with an unmodified ClamAV (clamd), on one machine.

> ⚠ **These speeds were measured with a clamd whose definitions were a single self-made signature.
> With real, full definitions the scan is slower.** The memory column is the peak memory of the TerAtlas process.

Every run read the whole archive and found a harmless, self-made test pattern placed in the last member.

| Archive | Time | Rate | TerAtlas peak memory |
|---|---|---|---|
| tar 5 GB | 50.5 s | 99 MB/s | 78 MB |
| tar 20 GB | 106.8 s | 187 MB/s | 81 MB |
| tar 50 GB | 249.7 s | 200 MB/s | 85 MB |
| zip 50 GB (stored) | 258.9 s | 193 MB/s | 85 MB |
| tar.gz 50 GB | 387.0 s | 129 MB/s | 112 MB |
| tar 100 GB | 506.6 s | 197 MB/s | 84 MB |
| zip 100 GB (stored) | 507.1 s | 197 MB/s | 87 MB |
| tar 200 GB | 996.6 s | 201 MB/s | 84 MB |
| zip 200 GB (stored) | 998.9 s | 200 MB/s | 87 MB |
| tar 400 GB | 1,988.8 s | 201 MB/s | 84 MB |
| zip 400 GB (stored) | 1,983.2 s | 202 MB/s | 86 MB |
| **tar 1 TB** | 4,946.7 s (about 82 min) | 202 MB/s | **84 MB** |
| **zip 1 TB (stored)** | 4,911.7 s (about 82 min) | 204 MB/s | **87 MB** |

- From 5 GB to 1 TB the memory stays between 78 and 87 MB for tar and zip (tar.gz was measured up to 50 GB only: 112 MB).
- The rate stays at about 200 MB/s from 100 GB to 1 TB: it neither slows down nor grows with size.
- Also checked: a member of exactly 2,000,000,000 bytes is scanned, one byte more is reported as "could not fully inspect"; a scan engine that stops midway and comes back is retried for the member only; one that does not come back ends as `error` (`clamd_down`); a renewed URL lets a scan continue after the old one expires (`url_expired` if none is given); a compression bomb is stopped by the limits.

## Using it with the ClamAV scanner

- TerAtlas only **calls a running ClamAV daemon (clamd) over a Unix socket**. It contains no ClamAV code and does not link to ClamAV.
- **You install ClamAV yourself, from its official source.** Get the virus definitions with the official tool (FreshClam) or with `cvdupdate`.
- **Neither ClamAV nor its definitions are included in this repository or in anything built from it.**
- See [NOTICE](NOTICE).

## Install

**From a release (Linux, amd64 or arm64; Go is not needed).**
Download `teratlas-linux-amd64` or `teratlas-linux-arm64`, together with `SHA256SUMS`, from the
[releases page](https://github.com/imperial-messenger/teratlas/releases). Then check the file, make it executable and run it
(replace `amd64` with `arm64` if that is what you downloaded):

```
sha256sum -c --ignore-missing SHA256SUMS
chmod +x teratlas-linux-amd64
./teratlas-linux-amd64 version
```

The check must print `teratlas-linux-amd64: OK`. If it does not, do not use the file.
Put it wherever you like (for example as `teratlas` in a directory on your `PATH`).

**With Go** (any platform Go can build for):

```
go install github.com/imperial-messenger/teratlas/cmd/teratlas@latest
```

See [CHANGELOG.md](CHANGELOG.md) for what changed.

## Build and test

Only the Go standard library is used (no external dependencies).

```
go build ./cmd/teratlas
go test ./...
go vet ./...
```

Fuzzing with broken zip/tar/gz inputs (Go's built-in fuzzing):

```
go test ./internal/scan/ -run '^$' -fuzz FuzzScan -fuzztime 60s -fuzzminimizetime 1s
```

The execution count may sit at 0/sec for a long time. TerAtlas is not stuck: Go's fuzzer is minimizing an input
that found a new path (up to 60 s by default). `-fuzzminimizetime 1s` shortens it.

See [CONTRIBUTING.md](CONTRIBUTING.md) and [SECURITY.md](SECURITY.md).

### Fixture for huge archives (`teratlas-fixture`)

A small test-only command that serves archives of tens of GB to TB without keeping them on disk
(not for production use). The byte at every position is a function of the position, so it can answer
HTTP Range requests with only what is asked for. It listens on 127.0.0.1 only.

```
go build ./cmd/teratlas-fixture
teratlas-fixture -format tar -members 50 -member-size 1GB -marker last -marker-at end
```

- Formats: `tar` and `zip` (stored) are served by Range. Compressed forms (`targz`, `zipdeflate`) cannot be generated from a position;
  write them to a real file with `-mode emit -out <file>`.
- You can set: total size (`-members`, `-member-size`, `-total`), fill (`-fill random|zero|text`),
  the member and position of the marker (`-marker none|first|middle|last`, `-marker-at start|middle|end`),
  when to start returning 403 (`-expire-after`; a new URL comes from `/renew`), how often to cut a response (`-cut-every`),
  how often to return 503 (`-error-every`), and a delay (`-delay`). Request counts are at `/stats`.
- The only marker is a harmless self-made byte sequence (`TERATLAS-TEST-MARKER-0001`). No real malware is used.

## Usage

```
teratlas scan [-request <JSON file>]
teratlas version
```

- `teratlas version` prints one line, `teratlas <version>` (`dev` when the build carries no version information).
- The request is JSON. Without `-request` it is read from the **first line of standard input**.
- The result is **one JSON line on standard output**.
- Progress is **one JSON line at a time on standard error** (every 5 seconds by default).
- Exit codes: `0` = a result was written (any result) / `2` = bad request / `3` = internal failure.
- After the first line on standard input you can send more lines (not with `-request`):
  - `{"type":"url","url":"<new signed URL>"}` — replace the URL (used when it expired; reading continues from the same position)
  - `{"type":"cancel"}` — stop

### Request

```json
{"type":"scan","v":1,
 "source":{"kind":"url","url":"<signed URL>"},
 "size":53687091200,
 "limits":{"maxMembers":100000,"maxExpandedBytes":200000000000,"maxDepth":1,
           "maxMemberBytes":2000000000,"overallMs":7200000,"noProgressMs":300000,"memberScanMs":600000},
 "engines":[{"kind":"clamd","socket":"/run/clamav/clamd.ctl","chunkBytes":1048576}],
 "workDir":"<working directory>","rangeBytes":67108864}
```

- `source`: `{"kind":"file","path":"…"}` (a local file) or `{"kind":"url","url":"…"}` (a signed URL; `size` is required).
  A URL is read with HTTP Range requests, only where needed. On a dropped connection it retries a few times from the cut position. Nothing is written to disk.
- `limits`: omitted items get defaults derived from the archive size (table below).
- `engines`: the list of scan engines. For now exactly one `clamd`.
- `workDir`: TerAtlas writes nothing there. At start it only removes leftovers whose names begin with `teratlas-`.
- Other optional items: `fetch` (`retries`, `backoffMs`, `urlWaitMs`, `attemptTimeoutMs`, `parallel`, `chunkBytes`), `progressMs`, `engineRetryMs`.
  - `fetch.parallel`: how many Range requests are kept in flight at once while reading a URL from the start (default 8; `1` = one at a time, 1–32). The contents still reach the scan engine strictly in order.
  - `fetch.chunkBytes`: the size of each of those Range requests (default 16 MiB, 64 KiB–256 MiB). Read-ahead holds at most `parallel × chunkBytes` (at most 1 GiB), so memory does not grow with the archive size.
- `early` (v0.2.0 and later; optional, **off unless asked for**): `{"omitOversize":true,"giveUp":true,"giveUpGraceMs":120000,"giveUpHoldMs":60000}`.
  - `early.omitOversize`: members that the table of contents (zip) or the header (tar, tar.gz) already shows to be larger than `limits.maxMemberBytes` are left out **before** they are streamed, and counted in `omitted` (see Result). For zip the bytes of such a member are not fetched at all (reading resumes just after it); for tar and tar.gz they are read and thrown away as before. A single gz stream is unchanged (counted while streaming). Left-out members do not count toward the expanded total. The outcome (the result, `omitted`, the members inspected) is the same as without this item.
  - `early.giveUp`: stop early when the scan will not finish within the overall time limit. From the share of the archive already read (fetched bytes, plus bytes skipped by `omitOversize`, divided by the archive size) and the elapsed time, it projects the end. If the projected end is later than `limits.overallMs` **continuously** for `giveUpHoldMs` (default 60,000), the run ends with `skipped_archive` / `time_limit`. Nothing is checked during the first `giveUpGraceMs` (default 120,000), so a slow start is not mistaken for a slow scan. Once the whole archive has been read, it never gives up. Both values must be 0 or more (0 or absent = the default).
  - Without `early` (or with `{}`), the run behaves exactly as in v0.1.0.
  - ⚠ **Requests reject unknown items (`bad_request`). Sending `early` to an older TerAtlas (v0.1.x) is rejected.** Send it only to v0.2.0 or later.
  - The default for `limits.maxMembers` (100,000) is unchanged. A caller that expects more members passes a larger value itself.

Pass the URL on **standard input**, not as a command-line argument, so it does not show up in the process list.
Logs, results and progress never contain URLs, file names or member names.

### Result

```json
{"type":"result","result":"clean","scannedBytes":53687091200,"stats":{"members":812,"expandedBytes":61234567890,"depth":1,"ms":3120450,"requests":812}}
{"type":"result","result":"infected","detection":"Test.Name-1","scannedBytes":null,"stats":{"members":415}}
{"type":"result","result":"skipped_archive","reason":"unscanned_gap","scannedBytes":53687091200,"stats":{"members":812}}
{"type":"result","result":"skipped_archive","reason":"oversize","omitted":{"oversize":3,"other":false},"scannedBytes":53687091200,"stats":{"members":812}}
{"type":"result","result":"error","errorKind":"clamd_down","scannedBytes":null,"stats":{"members":120}}
```

- `omitted` (v0.2.0 and later) is written only on a `skipped_archive` result, and only when at least one member was left out for being larger than `limits.maxMemberBytes`.
  `oversize` is how many were left out (a member that is retried is not counted twice). `other` is `true` when there is also some other reason the archive could not be fully inspected.
  `reason` keeps the same names as before: it is `oversize` when size is the only reason; when `other` is `true` it names the other reason with the highest priority.
  The result is always `skipped_archive`, never `clean`.
- Priority: `infected` > `error` > `skipped_archive` > `clean`.
- `clean` only when every byte of the archive was accounted for, every member was clean, no limit was hit, and there was no encrypted or unsupported member.
  `scannedBytes` is the archive itself (the size that was fetched).
- If no result line is written, the caller must treat the run as a failure (never as `clean`).

"Could not fully inspect" (`reason`):

| reason | meaning |
|---|---|
| `oversize` | one or more members are too large (default 2,000,000,000 bytes each); how many is in `omitted.oversize` |
| `too_big_total` | the expanded total is too large |
| `too_many` | too many members |
| `time_limit` | the overall time limit |
| `encrypted` | an encrypted member exists |
| `unsupported_method` | unsupported compression method |
| `unsupported_format` | cannot be opened as an archive (7z, rar, bz2, xz, zstd, sparse tar, split, …) |
| `unscanned_gap` | some part is accounted for neither as content nor as structure |
| `nested` | nesting depth or size limit |
| `unreadable` | unreadable, broken or inconsistent |
| `limits_exceeded` | the scan engine reported a limit |
| `nested:<reason>` | a reason inside a nested archive |

Failures (`errorKind`): `download_failed`, `download_timeout`, `url_expired`, `size_mismatch`, `not_found`,
`clamd_unreachable`, `clamd_closed`, `clamd_write_failed`, `scan_timeout`, `empty_reply`, `clamd_error`, `unknown_reply`,
`clamd_down`, `no_progress`, `cancelled`, `internal`.

### Progress

```json
{"type":"progress","bytesRead":10737418240,"streamedBytes":9876543210,"membersDone":812,"phase":"scan"}
```

- **`streamedBytes` (bytes streamed to the scan engine) is the main sign of progress.** `bytesRead` is the number of bytes fetched.
- A caller should treat the run as alive only while `streamedBytes` is increasing. (While a tar.gz is being re-expanded to skip ahead after a retry,
  `streamedBytes` does not increase but `bytesRead` does.)
- **While the scan engine is answering, the no-progress watch is paused.** After the last byte of a member is streamed, the counts do not grow
  until the engine replies. During that wait, `streamedBytes` stays still but the run is alive: how long it may wait is decided by
  `memberScanMs` (then `error` / `scan_timeout`) and `overallMs` (then `time_limit`), not by `noProgressMs`.
  The no-progress watch (`noProgressMs`) applies while streaming, i.e. while a write to the engine stalls.

### Default limits

| item | default |
|---|---|
| members | 100,000 |
| expanded total | min(200 GB, archive size × 50 + 4 GB) |
| nesting depth | outer + 1 |
| compressed nested archives | up to 256 MiB expanded each, 512 MiB in total (in memory only) |
| one member | 2,000,000,000 bytes (TerAtlas counts while streaming and stops) |
| overall time | 30 min + size ÷ 10 MB/s |
| time without progress | 5 min |
| time to stream one member to the engine | 10 min |
| size of the table of contents | 128 MiB |
| `early.giveUpGraceMs` (only with `early.giveUp`) | 120,000 ms (nothing is checked before this) |
| `early.giveUpHoldMs` (only with `early.giveUp`) | 60,000 ms (the projection must stay over the limit this long) |
| `early.omitOversize` / `early.giveUp` | off (v0.1.0 behaviour) |

## Formats

Detected by leading bytes (the extension is not looked at): zip, tar (`ustar` and a header checksum), gz (including tar.gz).
Anything else is streamed to the scan engine as a single file. Every zip is opened the same way
(end record → table of contents → local headers, read in one pass from the start).

## The scan-engine interface

`Engine` in `internal/scan` is the interface for replacing or adding engines. It has a name, what it can do
(the largest single member), a liveness check, opening a sink, and writing to / finishing the sink (which returns the answer).
The current implementation is `internal/clamd` (Unix socket, INSTREAM) only.

### When the scan engine stops midway (retrying the member only)

If, while streaming a member or waiting for the answer, the connection to the engine is cut, a write fails, it cannot be reached,
or it returns an empty reply (`clamd_closed`, `clamd_write_failed`, `clamd_unreachable`, `empty_reply`),
**only the stopped member** is retried, **up to 2 times** (3 attempts in all).

- Before retrying, it checks whether the engine is back (a few waits of `engineRetryMs`). If not, the result is `clamd_down`.
- If it stops again after 2 retries, the whole job ends as `error` (`clamd_down`). **Never `clean`.**
- Where it restarts reading from (nothing is written to disk):
  - zip: from the local header of that member.
  - tar (uncompressed): from the header of that member (including extended headers for long names).
  - gz (including tar.gz): expands again from the start, skips (without streaming) up to just before the stopped member, then continues from it.
  - a single file: streams again from the start.
  - nested (an archive inside a compressed stream): the **outer member** is retried, not the innermost one
    (a compressed stream cannot be re-read from the middle). For zip and stored zip windows held in memory, the inner member is retried.
- Retries do not double-count members, expanded totals or limits (the reason a limit is hit does not change).
  `streamedBytes` only grows. The overall time limit and the no-progress watch (while streaming) keep working during retries.
- If the member has the marker, the result is `infected`. Where parts would be left skipped (for example after a sparse tar, where positions are lost),
  it does not retry and ends as `clamd_down`.
- **Not retried:** `infected`, limits (`limits_exceeded`), `clamd_error`, `unknown_reply`, `scan_timeout`.

## Safety (what it does)

- Never executes content. Never builds paths or commands from names. Never writes to disk.
- Does not trust declared sizes; it counts what it really reads. Overlapping, inconsistent or out-of-range records and trailing leftovers after the end are "could not fully inspect".
- An unexpected panic is caught in one place and reported as `error` (`internal`).
- Privileges, sandboxing and a throw-away process are **not** provided by TerAtlas. Set them up outside, where you deploy it.

## License

MIT License. See [LICENSE](LICENSE). Copyright (c) 2026 Imperial Messenger Co., Ltd.

---

# 日本語

**TerAtlas は、ClamAV® のウイルス検査エンジンと組み合わせて使う、大容量向けのウイルスチェックの運び役**です。
TerAtlas が圧縮ファイルを流し読みして運び、ClamAV が見分けます。**動かすときはセット、配るときは別々**です。

名前は *Tera*（テラ）＋ *Atlas*（アトラス：大きな物を肩に担いで運ぶ者）から。

## 何ができるか

- **1TB までの圧縮ファイルの中身を調べる**：zip・tar・gz（tar.gz を含む）を開き、中身を1つずつ検査エンジンへ流します。
- **ディスクに書きません**。中身をどこにも取り出しません。
- **メモリーが大きさに比例しません**（読み込みの枠と、小さな入れ子の枠だけ。一定です）。
- **壊れた物・おかしい物・調べきれない物は、必ず「調べきれず」（`skipped_archive`）か「失敗」（`error`）**にします。`clean` にはしません。
- 入れ物は、手元のファイル、または署名つき URL（HTTP の Range で必要な所だけ読む。途中で切れたら切れた位置から続ける。期限切れのときは新しい URL を受け取れる）。

## できないこと

- zip・tar・gz 以外の入れ物（7z・rar・bz2・xz・zstd・分割・tar の疎なファイルなど）は、「調べきれず」（`unsupported_format`）。
- 暗号つきの中身は「調べきれず」（`encrypted`）。
- 入れ物の中の **単体の** ファイルが 2,000,000,000 バイトを超えるときは、調べきれません。正直に「調べきれず」（`oversize`）と返し、外した中身の数を `omitted` に載せます。
- TerAtlas 自身はウイルスを見分けません。見つかるかどうかは、ClamAV とその定義しだいです。

## 実測

手を加えていない ClamAV（clamd）で、1台のマシンで測りました。

> ⚠ **この速さは、定義が自作の署名1つだけの clamd での値です。本物の定義を全部入れると、遅くなります。**
> メモリーは TerAtlas のプロセスの最大値です。

どの試しも、最後の中身に置いた無害な自作の目印を、入れ物の最後まで読んで見つけています。

実測の表は、上の英語の節（Measured results）と同じです。要点：

- 5GB〜1TB で、tar・zip のメモリーは 78〜87MB のまま（tar.gz は 50GB まで測り、112MB）。
- 1TB は **tar 約82分（84MB）・zip 約82分（87MB）**。100GB〜1TB で速さはほぼ一定（毎秒 約200MB）。
- 中身1つがちょうど 2,000,000,000 バイトなら調べ、1バイト多いと「調べきれず」。検査エンジンが途中で止まって戻れば、その中身だけやり直す。戻らなければ `error`（`clamd_down`）。期限切れ→新しい URL で続く。圧縮爆弾は上限で止まる、も確かめています。

## ClamAV の検査エンジンと組み合わせる

- TerAtlas は、ClamAV の常駐の部品（clamd）を **Unix ソケットで呼び出すだけ**です。ClamAV のコードは使わず、つないでもいません。
- **ClamAV は、利用者が正規の入手先から自分で入れてください。** ウイルスの定義は、公式の道具（FreshClam）か `cvdupdate` で取ってください。
- **ClamAV 本体も定義ファイルも、このリポジトリにも、ここから作る物にも入っていません。**
- [NOTICE](NOTICE) も見てください。

## 入れ方

**リリースから落とす（Linux の amd64・arm64。Go は要りません）。**
[リリースの頁](https://github.com/imperial-messenger/teratlas/releases) から、`teratlas-linux-amd64` か `teratlas-linux-arm64` と、
`SHA256SUMS` を落とします。改ざんが無いか確かめてから、実行の許可を付けて動かします（arm64 を落としたときは `amd64` を `arm64` に）：

```
sha256sum -c --ignore-missing SHA256SUMS
chmod +x teratlas-linux-amd64
./teratlas-linux-amd64 version
```

確かめの結果が `teratlas-linux-amd64: OK` にならないときは、そのファイルを使わないでください。
置き場所は自由です（たとえば `PATH` の通ったフォルダーに `teratlas` という名前で置く）。

**Go で入れる**（Go で組み立てられる環境ならどれでも）：

```
go install github.com/imperial-messenger/teratlas/cmd/teratlas@latest
```

変わった所は [CHANGELOG.md](CHANGELOG.md) を見てください。

## 作り方・試験

Go の標準の部品だけで作っています（外の部品はありません）。

```
go build ./cmd/teratlas
go test ./...
go vet ./...
```

壊れた zip・tar・gz を読ませるファジング（Go の fuzz の仕組み）：

```
go test ./internal/scan/ -run '^$' -fuzz FuzzScan -fuzztime 60s -fuzzminimizetime 1s
```

「実行数が増えない（0/sec）」時間が長く続くことがあります。止まっているのではなく、Go のファジングが、新しい経路を見つけた入力を
小さくする作業（既定で最大 60 秒）をしているためです。`-fuzzminimizetime 1s` で短くなります。

[CONTRIBUTING.md](CONTRIBUTING.md)・[SECURITY.md](SECURITY.md) も見てください。

### 大きな入れ物の試験道具（teratlas-fixture）

数十 GB〜TB の入れ物を、ディスクに置かずに試すための小さなコマンドです（試験用・本番では使いません）。
入れ物のどの位置のバイトも「位置から決まる」ので、HTTP の Range で必要な所だけ返せます。127.0.0.1 の上だけで待ち受けます。

```
go build ./cmd/teratlas-fixture
teratlas-fixture -format tar -members 50 -member-size 1GB -marker last -marker-at end
```

- 形式：`tar`・`zip`（無圧縮）は Range で返せます。圧縮した形（`targz`・`zipdeflate`）は位置から作れないので、
  `-mode emit -out <ファイル>` で実際のファイルに書き出します。
- 決められること：全体の大きさ（`-members`・`-member-size`・`-total`）・中身の埋め方（`-fill random|zero|text`）・
  目印を置く中身と位置（`-marker none|first|middle|last`・`-marker-at start|middle|end`）・
  403 を返し始める時間（`-expire-after`。新しい URL は `/renew` で受け取る）・途中で切る回数（`-cut-every`）・
  503 を返す回数（`-error-every`）・遅れ（`-delay`）。受けた要求の数は `/stats`。
- 試験の目印は自作の無害な並び（`TERATLAS-TEST-MARKER-0001`）だけです。本物のウイルスは使いません。

## 使い方

```
teratlas scan [-request 依頼の JSON のファイル]
teratlas version
```

- `teratlas version` は `teratlas <版>` を1行出します（版の情報が無い組み立てでは `dev`）。
- 依頼は JSON。`-request` が無ければ、**標準入力の最初の1行**から読みます。
- 結果は、**標準出力に JSON を1行**。
- 進みは、**標準エラーに1行ずつの JSON**（既定は5秒ごと）。
- 終了コード：`0`＝結果を出した（どの結果でも）／`2`＝依頼が正しくない／`3`＝内部の失敗。
- 標準入力の最初の行のあとに、次の行を送れます（`-request` のときは使いません）：
  - `{"type":"url","url":"<新しい署名つき URL>"}` ＝ URL の差し替え（期限切れのとき、同じ位置から続けます）
  - `{"type":"cancel"}` ＝ 止める

依頼・結果・進みの JSON の形と、項目の名前は、上の英語の節（Request・Result・Progress）のとおりです。そのうえで：

- `source`：`{"kind":"file","path":"…"}`（手元のファイル）か `{"kind":"url","url":"…"}`（署名つき URL。`size` が必要）。
  URL は HTTP の Range で、必要な所だけ読みます。途中で切れたら、切れた位置から数回やり直します。中身はディスクに書きません。
- `limits`：書かない項目は、入れ物の大きさから決めた初期値になります。
- `engines`：検査エンジンの一覧。いまは `clamd` を1つだけ指定できます。
- `workDir`：TerAtlas は何も書きません。始めに、名前が `teratlas-` で始まる残り物だけを消します。
- `fetch.parallel`：URL を先頭から読むとき、同時に出しておく Range の数（初期値 8。`1` なら1本ずつ。1〜32）。中身は、検査エンジンへ必ず先頭から順に流れます。
- `fetch.chunkBytes`：その Range 1回の大きさ（初期値 16 MiB。64 KiB〜256 MiB）。先読みで持つのは `parallel × chunkBytes`（最大 1 GiB）までで、入れ物の大きさに比例して増えません。
- `early`（v0.2.0 以降・省略できる・**頼んだときだけ動く**）：`{"omitOversize":true,"giveUp":true,"giveUpGraceMs":120000,"giveUpHoldMs":60000}`。
  - `early.omitOversize`：目次（zip）やヘッダー（tar・tar.gz）の大きさで、`limits.maxMemberBytes` を超えると分かる中身を、**流す前に**外して `omitted` に数えます。
    zip は、その中身のバイトを取り寄せもしません（中身の直後から読みを続けます）。tar・tar.gz は、これまでどおり読み捨てます。gz（1本）は今のまま（流しながら数える）です。
    外した中身は、展開後の合計に数えません。結果（結果の種類・`omitted`・検査した中身）は、この項目が無いときと同じです。
  - `early.giveUp`：全体の時間の上限までに終わりそうにないと見えたら、早めにやめます。読んだ割合（取り寄せたバイト＋`omitOversize` で飛ばしたバイト、÷入れ物の大きさ）と経った時間から終わりを見積もり、
    見積もりが `limits.overallMs` を超える状態が `giveUpHoldMs`（既定 60,000）のあいだ**続けて**いたら、`skipped_archive`／`time_limit` で終えます。
    始めの `giveUpGraceMs`（既定 120,000）の間は何も見ません（立ち上がりの遅さで誤ってやめないため）。入れ物を全部読み終えたあとは、やめません。2つの値は 0 以上（0 や無しは既定）です。
  - `early` が無い（または `{}`）ときは、v0.1.0 とまったく同じ動きです。
  - ⚠ **依頼は、知らない項目を断ります（`bad_request`）。古い TerAtlas（v0.1.x）に `early` を送ると、断られます。** v0.2.0 以降にだけ送ってください。
  - `limits.maxMembers` の既定（100,000）は変えていません。もっと多い中身を持つ入れ物を扱う呼ぶ側は、大きい値を自分で渡してください。
- URL は、プロセス一覧に出ないよう、コマンドの引数ではなく**標準入力**で渡してください。ログ・結果・進みには、URL・ファイル名・中身の名前を出しません。
- `omitted`（v0.2.0 以降）：`skipped_archive` のときだけ、`limits.maxMemberBytes` を超えて外した中身が1つ以上あるときだけ付きます。
  `oversize` は外した中身の数（やり直した中身は二重に数えません）。`other` は、その数のほかにも調べきれなかった理由があるとき `true`。
  `reason` の名前は今までと同じです：大きさだけが理由なら `oversize`、`other` が `true` のときは、ほかの理由のうち優先が一番高いものが入ります。結果は必ず `skipped_archive` で、`clean` にはなりません。
- 優先は `infected` ＞ `error` ＞ `skipped_archive` ＞ `clean`。`clean` は、入れ物の全部のバイトが数えられ、全部の中身が clean で、上限に当たらず、
  暗号つき・対応外の中身が1つも無いときだけ。結果の行が出ないで終わったときは、呼んだ側が「失敗」として扱ってください（`clean` にしないこと）。
- **`streamedBytes`（検査エンジンに流したバイト数）が、進みの目安**です。`bytesRead` は取り寄せたバイト数です。
  呼ぶ側は、`streamedBytes` が増えているときだけ「まだ動いている」と見なせます（tar.gz を先頭から展開し直して読み飛ばしている間は
  `streamedBytes` は増えず、`bytesRead` が増えます）。
- **検査エンジンが答えている間は、進みの止まりの見張りを止めます。** 中身の最後のバイトを流し終えてから、エンジンが答えるまでは、数えが増えません。
  この待ちの間は `streamedBytes` が動かなくても、動いている状態です。待てる長さは、`noProgressMs` ではなく、`memberScanMs`（超えたら `error`／`scan_timeout`）と
  `overallMs`（超えたら `time_limit`）が決めます。進みの止まりの見張り（`noProgressMs`）が効くのは、流している最中（エンジンへの書き込みが止まったとき）です。

「調べきれず」の理由（`reason`）・失敗の種類（`errorKind`）・上限の初期値は、英語の節の表のとおりです。
`early` の初期値：`giveUpGraceMs` 120,000（この間は見ない）・`giveUpHoldMs` 60,000（見積もりが上限を超えたまま、この間続いたらやめる）。`omitOversize`・`giveUp` は、頼まなければ動きません。
「調べきれず」の表の `oversize` は、1つ以上の中身が大きすぎること（初期値は1つ 2,000,000,000 バイト）で、外した数は `omitted.oversize` にあります。

## 形式

先頭の印で見分けます（拡張子は見ません）：zip・tar（`ustar` とヘッダー合計）・gz（tar.gz を含む）。
そのほかは「1本のファイル」として検査エンジンへ流します。zip はすべて同じ道で開きます（末尾の記録→目次→局所ヘッダーの順に、先頭から1本で流し読み）。

## 検査エンジンに渡す口

`internal/scan` の `Engine` が、差し替え・追加ができる口です。名前・できること（中身1つの最大の大きさ）・生きているかの確認・
受け皿を開く、の動きと、受け皿への書き込み・終わり（答えを返す）だけを持ちます。いまの実装は `internal/clamd`（Unix ソケット・INSTREAM）だけです。

### 検査エンジンが途中で止まったとき（中身だけのやり直し）

中身を流している途中・答えを待っている途中に、検査エンジンとの接続が切れた・書けない・つながらない・空の返事
（`clamd_closed`・`clamd_write_failed`・`clamd_unreachable`・`empty_reply`）になったら、
**止まった中身1つだけ**を、**2回まで**（最初の1回のほかに2回＝最大3回流す）やり直します。

- やり直す前に、検査エンジンが戻ったかを確かめます（`engineRetryMs` の待ちで数回）。戻らなければ `clamd_down` です。
- 2回やり直してもまた止まったら、仕事ごと `error`（`clamd_down`）にします。**`clean` にはしません**。
- どこから読み直すか（中身はディスクに書きません）：
  - zip：その中身の局所ヘッダーの位置から、もう一度範囲を読みます。
  - tar（圧縮されていない）：その中身のヘッダー（長い名前などの拡張ヘッダーを含む）の位置から読み直します。
  - gz（tar.gz を含む）：先頭から展開し直し、止まった中身の手前までは検査エンジンに流さずに読み飛ばして、止まった中身から続けます。
  - 1本のファイル：先頭から流し直します。
  - 入れ子（圧縮された流れの中の入れ物）：一番内側の中身ごとではなく、**外側の中身ごと**やり直します
    （圧縮された流れの途中からは読み直せないため）。メモリーの中の zip・無圧縮の zip の窓は、その中の中身ごとです。
- やり直しで、中身の数・展開後の合計・上限の数えを二重に数えません（上限に当たる理由は変わりません）。
  `streamedBytes` は流した分だけ増え、減りません。全体の時間の上限・進みの止まりの見張り（流している最中）は、やり直し中もそのまま効きます。
- やり直した中身に目印があれば `infected` になります。飛ばした所が残る形（疎な tar のあとなど、位置が分からなくなった所）は、
  やり直さず `clamd_down` にします。
- **やり直さない**もの：`infected`・上限（`limits_exceeded`）・`clamd_error`・`unknown_reply`・`scan_timeout`。

## 守り

- 中身を実行しない。名前から道や命令を作らない。ディスクに書かない。
- 申告の大きさを信じず、実際に数える。重なる・食い違う・はみ出す・終わりの後ろの余りは「調べきれず」。
- 想定外のパニックは1か所で受けて `error`（`internal`）にする。
- 権限・箱・使い捨ての起動は、TerAtlas ではしません。置くときに外側で設定してください。

## ライセンス

MIT ライセンスです。[LICENSE](LICENSE) を見てください。Copyright (c) 2026 Imperial Messenger Co., Ltd.

---

TerAtlas is a trademark of Imperial Messenger Co., Ltd. See [TRADEMARKS.md](TRADEMARKS.md).

TerAtlas は、Imperial Messenger Co., Ltd. の商標です。[TRADEMARKS.md](TRADEMARKS.md) を見てください。

ClamAV® is a registered trademark of Cisco Systems, Inc. and/or its affiliates. TerAtlas is not affiliated with or endorsed by Cisco.

ClamAV® は、Cisco Systems, Inc. および／またはその関連会社の登録商標です。TerAtlas は Cisco と関係がなく、その承認を受けたものでもありません。
