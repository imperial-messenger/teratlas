# Changelog

- English: this page (first half)
- 日本語：このページの後半（[日本語](#変更履歴)）

## v0.1.0

First release. TerAtlas™ is a carrier for virus scanning of large archives, used together with the ClamAV® antivirus engine.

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

## v0.1.0

最初のリリースです。TerAtlas™ は、ClamAV® のウイルス検査エンジンと組み合わせて使う、大容量向けのウイルスチェックの運び役です。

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
