# 本番運用の手順

Fly.io と Neon を操作する手順をまとめる。構成と、その理由は [infrastructure.md](./infrastructure.md)。

## 実行の前提

- 本番の操作は、その操作を明示して依頼されたときだけ行う。ここに手順が載っていることは実行の許可ではない。
- 対象の app 名はリポジトリに書いていない。shell 変数 `FLY_APP` に設定し、すべての `fly` コマンドに `-a "${FLY_APP:?}"` を付ける。未設定なら実行前に止まる。別の app の名前が入っていても止まらないので、操作の前に `private/` の記録と照合する。
- **金 17:30〜土 01:00 JST は通常の deploy、再起動、migration、secret の変更を止める。** 金曜の回答締切（21:30）から開催時間帯にかかり、停止が募集の進行に響く。旧 Bot からの初回切替では、オーナーが時間帯を指定せず実行を許可した場合に限り、切替に必要な設定と検証済みの 1 候補に下記の例外を適用できる。secret の漏洩が疑われるときは rotation を優先し、記録を残す。
- 実際の app 名、ID、接続先、secret の値、作業の記録は `private/` に置き、この文書や commit には書かない。Fly から secret の値は読み出せないので、戻す必要が生じたときに使えるのは `private/` に保管した値だけである。

## ブランチとリリース候補

日常の変更は作業ブランチから `develop` への PR にして squash merge する。リリースする `develop` の commit から `release/*` を切り、同じリポジトリの `main` へ PR を作って merge commit で取り込む。GitHub の default branch は `main` とし、`develop` と `main` の両方に PR 必須・必須チェック `PR / Verify`・会話の解決必須を設定し、force push と削除を禁止する。`main` は管理者にも適用する。`develop` は管理者に適用せず、文書だけの更新などはオーナーが PR を経由せず直接 push してよい。直接 push は CI を通らないため、コードの変更は PR で入れる。

| タイミング | 検証と成果物 |
|---|---|
| 通常 PR | Linux で本番と同じ `CGO_ENABLED=0` を使い、整形と静的検査（[development.md](./development.md)）、Go のテストと vet を実行する。Dockerfile、ビルド対象を決める `.dockerignore`、Go の依存定義、CI を変更した PR では最終 image も検査する。 |
| release PR | マージ予定のコードで同じチェックと最終 image の Trivy 検査を行う。修正版のある HIGH・CRITICAL が残るとマージを止める。 |
| `main` へのマージ後 | 実際の commit で再検証し、合格した image を GHCR に登録する。Actions の `Release / Verify` に commit と digest が表示され、`Deploy to Fly` が本番承認を待つ。 |

CI には GHCR のパッケージ作成を許可する。PR は読み取り専用で実行し、GHCR への書き込みは `main` のリリース候補だけに許可する。本番への切り替えは次の手順で行う。

Go バイナリの指摘は、本番と同じ Go バージョンで `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 govulncheck ./...` を使うと、影響する関数の呼び出し経路を調べられる。標準ライブラリの修正は builder の Go を更新して取り込む。

## deploy

### GitHub の初回設定

Settings → Environments に `production` を作り、**Required reviewers** に本番配備の承認者を登録する。Deployment branches は `main` のみに制限し、管理者による保護ルールのバイパスを無効にする。一人でマージと承認を担当する場合は自分を reviewer に登録し、Prevent self-review をオフにする。

この Environment の secrets に `FLY_APP` と `FLY_API_TOKEN`（対象 app 専用の有効期限付き deploy token）を登録する。週次検査は別の `production-read` を使う。Bot と DB の認証情報は Fly 側に置く。

### リリースごとの承認

deploy するのは、起動して Discord に接続したまま動き続けることを確かめた版だけにする。起動直後に 0 で終了する版を出すと、Machine は再起動されず停止したままになる。

1. Machine が 1 台であることを確認する。`--ha=false` は standby を新しく作らないだけで、既にある余分な Machine は消さない。新しく作った app への最初の deploy では 0 台で、3 つの secret を先に登録しておく。

   ```sh
   fly machine list -a "${FLY_APP:?}"
   ```

2. `started` の Machine が使っている image と、それを deploy した commit を `private/` に控える。rollback の戻し先になる。release の一覧には失敗した release も含まれるので、Machine の一覧に出た image と照合する。

   ```sh
   fly releases --image -a "${FLY_APP:?}"
   ```

3. 配備を承認する前に、Bot の接続先となる本番 DB の `momo-db` 適用履歴で、候補版に必要な migration（Go 版の初回は `0106` まで）が適用済みであることを確認する。未適用分があれば `momo-db` 側で先に適用し、履歴を再確認する。先に適用できるのは、稼働中の Bot と `momo-result` がともに動作する変更に限る。[共有 DB の契約](./contracts.md#スキーマ前提と-id-互換性)
4. 設定を変えた場合は、変更前の本文を `private/` に別名で残してから stage する。

   ```sh
   fly secrets set --stage SUMMIT_CONFIG_TOML=- -a "${FLY_APP:?}" < private/config/production.toml
   ```

5. Actions の対象 run で `Release / Verify` の commit と digest を確認する。初回切替の時刻例外を使う場合は、配備の承認待ちの間に `production` Environment の secret `CUTOVER_WINDOW_CANDIDATE` に `<main の完全な commit SHA>@sha256:<検査済み manifest の digest 64 桁>` を設定する。配備ジョブはこの組が完全に一致する場合に限り禁止時間内の deploy と停止中 Machine の起動を許す。切替の完了・取りやめ時にこの secret を削除する。
   旧版からの初回切替では、先に[旧 Bot を停止して出欠 0 件を確認](#旧-summit-からの切替)する。**Review deployments → production → Approve and deploy** で対象の候補を承認すると、`Deploy to Fly` が同じ digest を Fly registry にコピーし、対象 commit の `fly.toml` で配備する。配備直前にも最新の `main` と時間帯を照合する。通常の時間帯制限で停止した場合は窓が明けてから失敗ジョブを再実行し、新しい commit があれば新しい run を検証・承認する。

6. CI は Machine が 1 台で、検査済み digest を使って `started` になったことを確認する。停止中だった Machine は、配備後も同じ ID で候補の digest になった場合に一度だけ起動する。Bot の機能は、今回の起動ログと Discord コマンドへの応答で確かめる。

   ```sh
   fly status -a "${FLY_APP:?}"
   fly logs -a "${FLY_APP:?}"
   ```

## 稼働イメージの再検査

最初の Go 版配備時に GitHub Environment `production-read` の対象ブランチを `main` に限定し、secrets に `FLY_APP` と Machines の参照権限を持つ有効期限付き読み取り専用 `FLY_READ_TOKEN` を設定する。`Rescan deployed image` を `main` から手動実行し、参照とスキャンを確認したら repository variable `PRODUCTION_RESCAN=true` を設定する。

毎週火曜 12:23 JST に、稼働中の 1 台の manifest digest を Fly から読み取り、GHCR に保存した同じ image を最新の脆弱性 DB で検査する。修正版のないものも含めて HIGH・CRITICAL があれば失敗として通知対象にする。台数・状態・digest が確認できない場合や、GHCR に対応する image がない場合も失敗する。稼働中と rollback 用の digest は GHCR に保持する。

## rollback

緊急の手動 rollback は、戻す先の digest と設定について本番操作の承認を得てから行う。戻す先の image を deploy した commit の `fly.toml` を使い、image を指定して deploy し直す。Machine が 1 台で `started` になり、戻した digest と Discord の応答を確認する。

```sh
fly deploy --image <戻す先の image> --ha=false -a "${FLY_APP:?}"
```

戻るのは image と、手元の `fly.toml` の内容だけである。DB と secret は現在のまま使われる。

- migration を適用した後は、現在の schema で動く image にだけ戻す。
- 戻す先の image が現在の設定を読めない場合は、その image が読める設定を `private/` から入れ直す。token と DB の接続文字列は、現在有効な値を使う。

## 設定と secret の変更

| 名前 | 新しい値の入手元 |
|---|---|
| `DISCORD_TOKEN` | Discord Developer Portal の Bot → Reset Token。reset すると古い token は使えなくなる |
| `DATABASE_URL` | Neon の console に表示される、pooler 経由の接続文字列。漏洩したときは role の password を reset してから取り直し、同じ role を使う他の接続先も更新する |
| `SUMMIT_CONFIG_TOML` | `private/config/production.toml` の本文 |

値は `NAME=-` と書いて標準入力から渡す。値が shell の履歴に残らず、ファイルを読めないときは `fly` が実行されない。

```sh
fly secrets set DISCORD_TOKEN=- -a "${FLY_APP:?}" < private/secrets/discord-token
```

- `fly secrets set` は Machine をすぐに再起動する。変更の後は deploy と同じ確認をする。固定メンバーの入れ替えは、進行中の募集がないときに行う（進行中に変更すると回答者数やメンション対象が食い違う）。
- `--stage` を付けると、その場での再起動を省いて保存だけを行う。保存した値は、その後に起動した Machine へ渡る。`fly deploy` と `fly secrets deploy` のほか、それより前に起きた再起動でも反映される。
- 設定に key を足すような、古い版が読めない変更では、stage から deploy までの間に再起動が起きると Bot は起動に失敗する。stage と deploy を続けて行い、deploy を取りやめるときは、残しておいた変更前の本文を入れ直す。
- 標準入力で渡せるのは 1 回に 1 つで、前後の空白と改行は取り除かれる。

## 停止と起動

```sh
fly machine list -a "${FLY_APP:?}"
fly machine stop <Machine の ID> -a "${FLY_APP:?}"
fly machine start <Machine の ID> -a "${FLY_APP:?}"
fly machine restart <Machine の ID> -a "${FLY_APP:?}"
```

- Machine が意図せず `stopped` になっていたら、`fly logs` で原因を調べて直してから起動する。
- Bot の扱う時刻がずれて見えるときは、まず実装の JST への変換を疑う。Machine の時計そのものがずれている場合は再起動を試し、続くなら Fly に問い合わせる。

## DB の復元

Neon の instant restore（PITR）で、branch を過去の時点へ戻す。操作は [Neon の文書](https://neon.com/docs/introduction/branch-restore) に従う。

- 戻すと、branch からはその時点より後の変更が消える。DB は `momo-result` と共有しているので、`momo-result` の記録も同じ時点へ戻る。残したい記録が後にあるなら、復元ではなく修正で直すことを先に検討する。復元する直前の状態は、Neon が backup 用の branch に残す。
- 戻せるのは Neon の history window の範囲までである。対象の環境での長さは `private/` に記録しておく。
- 復元の前に Bot を止め、`momo-result` 側の書込も止める。`fly machine stop` は既定では停止の完了を待たないので、`--wait-timeout` を付け、`fly machine list` で `stopped` を確かめてから復元に進む。

  ```sh
  fly machine stop <Machine の ID> --wait-timeout 1m -a "${FLY_APP:?}"
  ```

- branch をその場で戻す復元では接続文字列は変わらない。別の branch を作って切り替える場合は、この DB を使うすべての app の接続先を同時に変える。片方だけを変えると書込先が分かれる。
- 復元が済んだら、Bot と `momo-result` の両方が戻した schema で動く版であることを確かめる。そのうえで Bot を `fly machine start` で起動して deploy と同じ確認をし、`momo-result` 側も再開して動作を確認する。

## 旧 summit からの切替

本番を旧 `summit`（Node.js 版）から Go 版へ切り替えるまでの注意。切替が済んだらこの節を削除する。

- 旧 `summit` の image へ戻せるようにしておく間は、旧 `summit` が読む secret を消さない。設定の本文は別の名前（`SUMMIT_CONFIG_YAML`）なので、Go 版の `SUMMIT_CONFIG_TOML` と並べて置ける。
- 旧 `summit` の image へ戻すときは、旧 `summit` のリポジトリの `fly.toml` を使う。起動 command と環境変数がそこにある。Go 版は起動時に Discord のスラッシュコマンド定義を上書き（`/cancel` を追加）するため、旧 `summit` へ切り戻した場合は旧 `summit` 側の手動コマンド同期手順を実行してコマンド定義を元に戻す。
- 切替は**旧 Bot を停止したうえで**、進行中 4 状態（`ASKING` / `POSTPONE_VOTING` / `DECIDED` / `CANCELLED`）の Session と、`PENDING` / `IN_FLIGHT` / 未整理（`purged_at IS NULL`）の `FAILED` 出欠通知が 0 件であることを確認してから Go 版を起動する（旧 image へ切り戻す場合も同様に Go 版を停止して 0 件を確認してから旧 Bot を起動する。[contracts.md](./contracts.md#スキーマ前提と-id-互換性)）。
- 結果通知は旧 Worker の送出を旧 `summit` で受け終えてから旧 Bot を停止し、保存済みの通知・部分ごとの送達状況を照合する。`momo-result` の新 Worker が `family = 'result'` の受付・Discord 配送を引き継いだ後、Go 版の出欠・募集を開始する。旧構成へ戻すときは新 Worker の結果配送を停止し、旧 Bot の受け口が稼働してから旧 Worker の送出を再開する。
- 別の app として動かす場合も、旧 app の Bot が止まった後に上記の 0 件確認を行ってから Go 版を起動する。
