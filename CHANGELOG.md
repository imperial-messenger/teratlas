# Changelog

- English: this page (first half)
- 日本語：このページの後半（[日本語](#変更履歴)）

## v0.2.0

Reports how many members were left out for being too large, and adds two opt-in behaviours for very large archives. A request that does not use the new items behaves as in v0.1.0, with the differences described below: the extra `omitted` line, the `reason` change, and archives that are no longer reported as `clean` (see Changed).

**New**

- **`omitted` in the result.** When members were left out because they exceeded the single-member size limit (`maxMemberBytes`, default 2,000,000,000 bytes), the result now carries `"omitted":{"oversize":3,"other":false}`: how many members were left out, and whether there is also some other reason the archive could not be fully inspected (`other`). It is written only on a `skipped_archive` result and only when the count is 1 or more. A member that is retried after a scan-engine stop is not counted twice. The result is still `skipped_archive`, never `clean`.
- **`early.omitOversize` (request, opt-in).** Members that the table of contents (zip) or the header (tar, tar.gz) already shows to be over the single-member limit are left out *before* anything is streamed. For zip, the bytes of such a member are not even fetched: reading continues from just after it. Left-out members are not added to the expanded total. A single gz stream is unchanged (it is counted while it streams).
- **`early.giveUp` (request, opt-in).** Stops early when the scan is clearly not going to finish within the overall time limit. It compares the share of the archive already read with the time already spent; it ends the run with `time_limit` only when the projected end is past the overall limit **continuously** for the hold time (default 60 s), and it does not look at all during the first grace period (default 120 s). Both can be changed with `early.giveUpGraceMs` and `early.giveUpHoldMs`.

**Changed**

- When members were left out for size **and** there is another reason, `reason` now names the other reason with the highest priority, and `omitted.other` is `true`. When size is the only reason, `reason` is `oversize` as before.
- The default limit of 100,000 members is unchanged.
- Fixed: some malformed or unusual archives could be reported as `clean`; they are now inspected fully or reported as `skipped_archive`.

**Compatibility**

- A request is rejected for unknown items (`bad_request`). **Sending the new `early` item to an older TerAtlas (v0.1.x) is therefore rejected.** Send it only to v0.2.0 or later.
- `"v":1` is unchanged. Result lines gain one optional item, `omitted`.

**Downloads**

- Linux (amd64, arm64), with `SHA256SUMS` to check the files. How to install: see the README.

## v0.1.0

First release. TerAtlas is a carrier for virus scanning of large archives, used together with the ClamAV® antivirus engine.

**What it does**

- Inspects the contents of archives up to 1 TB: zip, tar and gz (including tar.gz), every member streamed one by one to a running ClamAV daemon (clamd).
- Never extracts anything to disk. Memory does not grow with the size of the archive.
- Never says "clean" when it is not sure: it reports "could not fully inspect" or a failure instead.
- Reads a local file, or a signed URL with HTTP Range requests (resumes after a dropped connection, accepts a renewed URL).

**What it cannot do**

- Other archive formats (7z, rar, bz2, xz, zstd, split archives, sparse tar files, …) and encrypted members are reported as "could not fully inspect".
- So is a single file larger than 2,000,000,000 bytes inside an archive.
- It does not recognize malware by itself. ClamAV and its definitions are not included; install them yourself.

**Behaviour worth knowing**

- While the scan engine is working on its answer, the no-progress watch is paused, so a slow answer is not mistaken for a stalled scan.
- If sending data to the scan engine fails, the result is never "clean".

**Downloads**

- Linux (amd64, arm64), with `SHA256SUMS` to check the files. How to install: see the README.

---

# 変更履歴

## v0.2.0

大きすぎて外した中身の数を結果に載せ、とても大きい入れ物のための、頼んだときだけ動く2つの動きを足しました。新しい項目を使わない依頼の動きは v0.1.0 と同じですが、下に書く違いがあります：結果の `omitted` の1行、`reason` の変わり、そして一部の壊れた形や型の違う中身が `clean` にならなくなったことです（「変わったこと」を見てください）。

**新しいこと**

- **結果の `omitted`**：中身1つの大きさの上限（`maxMemberBytes`。初期値 2,000,000,000 バイト）を超えて外した中身があるとき、結果に `"omitted":{"oversize":3,"other":false}` が付きます。外した中身の数と、そのほかにも調べきれなかった理由があるか（`other`）です。付くのは `skipped_archive` のときで、数が1以上のときだけです。検査エンジンが止まって中身をやり直しても、二重に数えません。結果は `skipped_archive` のままで、`clean` にはなりません。
- **`early.omitOversize`（依頼・頼んだときだけ）**：目次（zip）やヘッダー（tar・tar.gz）の大きさで、中身1つの上限を超えると分かる中身を、**流す前に**外します。zip は、その中身のバイトを取り寄せもせず、中身の直後から読みを続けます。外した中身は、展開後の合計に数えません。gz（1本）は今のまま（流しながら数える）です。
- **`early.giveUp`（依頼・頼んだときだけ）**：全体の時間の上限までに終わりそうにないと見えたら、早めにやめます。読んだ割合と経った時間から終わりを見積もり、見積もりが全体の上限を超える状態が、待ち時間（既定 60 秒）のあいだ**続けて**いるときだけ、`time_limit` で終えます。始めの見ない間（既定 120 秒）は、まったく見ません。2つとも `early.giveUpGraceMs`・`early.giveUpHoldMs` で変えられます。

**変わったこと**

- 大きさで外した中身が**あり**、ほかの理由も重なるとき、`reason` には、ほかの理由のうち優先が一番高いものが入り、`omitted.other` が `true` になります。大きさだけが理由のときは、これまでどおり `reason` は `oversize` です。
- 中身の数の上限（既定 100,000）は変えていません。
- 直したこと：一部の壊れた入れ物や変わった形の入れ物を `clean` と判定することがあったのを直しました。今は、全部を検査するか、`skipped_archive` になります。

**互換について**

- 依頼は、知らない項目を断ります（`bad_request`）。**新しい `early` を古い TerAtlas（v0.1.x）に送ると、断られます。** v0.2.0 以降にだけ送ってください。
- `"v":1` は変えていません。結果の行には、省ける項目 `omitted` が1つ増えるだけです。

**配る物**

- Linux（amd64・arm64）の実行ファイルと、確かめ用の `SHA256SUMS`。入れ方は README を見てください。

## v0.1.0

最初のリリースです。TerAtlas は、ClamAV® のウイルス検査エンジンと組み合わせて使う、大容量向けのウイルスチェックの運び役です。

**できること**

- 1TB までの圧縮ファイル（zip・tar・gz。tar.gz を含む）の中身を、1つずつ、動いている ClamAV の常駐の部品（clamd）へ流して調べます。
- 中身をディスクに取り出しません。メモリーは入れ物の大きさに比例しません。
- 調べきれないときは `clean` と言わず、「調べきれず」か「失敗」を返します。
- 手元のファイル、または署名つき URL を読みます（HTTP の Range。途中で切れたら続きから。新しい URL も受け取れます）。

**できないこと**

- そのほかの形式（7z・rar・bz2・xz・zstd・分割・tar の疎なファイルなど）と、暗号つきの中身は「調べきれず」です。
- 入れ物の中の単体のファイルが 2,000,000,000 バイトを超えるときも「調べきれず」です。
- TerAtlas 自身はウイルスを見分けません。ClamAV とその定義は入っていないので、ご自分で入れてください。

**知っておくとよい動き**

- 検査エンジンが答えを出している間は、進みの止まりの見張りを止めます。答えに時間がかかっても、止まったとは見なしません。
- 検査エンジンへ送るのに失敗したときは、`clean` にはしません。

**配る物**

- Linux（amd64・arm64）の実行ファイルと、確かめ用の `SHA256SUMS`。入れ方は README を見てください。
