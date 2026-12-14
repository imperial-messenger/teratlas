# Security Policy / セキュリティの方針

## Reporting a vulnerability / 弱点の知らせ方

If you find a security problem in TerAtlas, please report it **privately**.

- Preferred: use **Report a vulnerability** on the repository's **Security** tab on GitHub (private vulnerability reporting).
- If you cannot use GitHub, email: `info@imperial-messenger.co.jp`

TerAtlas の安全に関わる問題を見つけたときは、**公開せずに**知らせてください。

- 第一の窓口：GitHub のこのリポジトリの **Security** タブの **Report a vulnerability**（非公開の報告）から知らせてください。
- GitHub を使えない場合は、メールで：`info@imperial-messenger.co.jp`

## Please do not / 書かないでください

- **Do not open a public Issue or Pull Request, or post in a public forum, about a vulnerability.**
  Details in public before a fix puts other users at risk.
- Do not attach real malware to a report. A harmless sample, or a description of how to build one, is enough.
  (TerAtlas itself never needs real malware or EICAR files for its tests.)
- Do not include secrets, signed URLs, or other people's files in a report.

- **弱点のことを、公開の Issue・Pull Request・掲示板に書かないでください。** 直す前に細かい手順が公開されると、ほかの利用者が危険になります。
- 本物のウイルスを添えないでください。無害な見本か、その作り方の説明で足ります。
- 秘密の値・署名つき URL・他人のファイルを入れないでください。

## What happens next (target; may change) / このあとの流れ（目安・案）

1. **Acknowledgement:** we aim to reply that we received your report within **5 business days**.
2. **Assessment:** we confirm the problem, decide how serious it is, and tell you what we found.
3. **Fix:** we prepare a fix and test it (including a regression test with a harmless input).
4. **Release and disclosure:** we publish the fixed version, then describe the problem and credit you if you wish.
   We will agree on the timing of disclosure with you.

1. **受け付けた知らせ**：**営業日で5日以内**を目安に、受け取ったと返します。
2. **確かめ**：問題を確かめ、重さを決め、分かったことを知らせます。
3. **直す**：直して試験します（無害な入力での、再発を防ぐ試験を含みます）。
4. **公開**：直した版を公開し、そのあとで問題の内容を書きます。ご希望があれば、見つけた方のお名前を載せます。公開の時期は、相談して決めます。

## Scope / 対象

TerAtlas is meant to be hardened against malformed or hostile archives (it never executes content, never writes content to disk,
and does not trust declared sizes). Problems we would like to hear about include: a crash or hang on a crafted archive,
memory use that grows with archive size, a way to make TerAtlas report `clean` for an archive it did not fully account for,
or a way to make it write to disk or run something.

Whether a virus is detected depends on ClamAV and its definitions. Please report ClamAV problems to the ClamAV project.

TerAtlas は、壊れた・悪意のある圧縮ファイルに耐えるように作っています（中身を実行しない・ディスクに書かない・申告の大きさを信じない）。
知らせてほしいのは、たとえば次のような物です：作られた圧縮ファイルで落ちる・止まる／大きさに比例してメモリーが増える／
全部を数えていないのに `clean` を返す／ディスクに書かせる・何かを実行させる、ことができる。

ウイルスを見つけられるかは、ClamAV とその定義しだいです。ClamAV の問題は、ClamAV のプロジェクトへ知らせてください。
