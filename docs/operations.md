# 本番運用の手順

Fly.io と Neon を操作する手順をまとめる。構成と、その理由は [infrastructure.md](./infrastructure.md)。

## 実行の前提

- 本番の操作は、その操作を明示して依頼されたときだけ行う。ここに手順が載っていることは実行の許可ではない。
- 対象の app 名はリポジトリに書いていない。shell 変数 `FLY_APP` に設定し、すべての `fly` コマンドに `-a "${FLY_APP:?}"` を付ける。未設定なら実行前に止まる。別の app の名前が入っていても止まらないので、操作の前に `private/` の記録と照合する。
- **金 17:30〜土 01:00 JST は deploy、再起動、migration、secret の変更をしない。** 金曜の回答締切（21:30）の前から順延の期限（24:00）の後までにあたり、この間に Bot が止まると募集の進行に直接響く。secret の漏洩が疑われるときだけ、この時間帯でも rotation を優先し、後で記録を残す。
- 実際の app 名、ID、接続先、secret の値、作業の記録は `private/` に置き、この文書や commit には書かない。Fly から secret の値は読み出せないので、戻す必要が生じたときに使えるのは `private/` に保管した値だけである。

## ブランチとリリース候補

日常の変更は作業ブランチから `develop` への PR にして squash merge する。リリースする `develop` の commit から `release/*` を切り、同じリポジトリの `main` へ PR を作って merge commit で取り込む。GitHub の default branch は `main` とし、`develop` と `main` の両方に PR 必須・必須チェック `PR / Verify` を設定する。

| タイミング | 検証と成果物 |
|---|---|
| 通常 PR | Linux で本番と同じ `CGO_ENABLED=0` を使い、Go のテストと vet を実行する。Dockerfile、ビルド対象を決める `.dockerignore`、Go の依存定義、CI を変更した PR では最終 image も検査する。 |
| release PR | マージ予定のコードで同じチェックと最終 image の Trivy 検査を行う。修正版のある HIGH・CRITICAL が残るとマージを止める。 |
| `main` へのマージ後 | 実際の commit で再検証し、合格した image アーカイブを GHCR に登録する。Actions の `Release / Verify` のサマリーに commit と image digest が出る。 |

CI には GHCR のパッケージ作成を許可する。PR は読み取り専用で実行し、GHCR への書き込みは `main` のリリース候補だけに許可する。本番への切り替えは次の手順で行う。

Go バイナリの指摘は、本番と同じ Go バージョンで `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 govulncheck ./...` を使うと、影響する関数の呼び出し経路を調べられる。標準ライブラリの修正は builder の Go を更新して取り込む。

## deploy

deploy するのは、起動して Discord に接続したまま動き続けることを確かめた版だけにする。起動直後に 0 で終了する版を出すと、Machine は再起動されず停止したままになる。

1. Machine が 1 台であることを確認する。`--ha=false` は standby を新しく作らないだけで、既にある余分な Machine は消さない。新しく作った app への最初の deploy では 0 台で、3 つの secret を先に登録しておく。

   ```sh
   fly machine list -a "${FLY_APP:?}"
   ```

2. `started` の Machine が使っている image と、それを deploy した commit を `private/` に控える。rollback の戻し先になる。release の一覧には失敗した release も含まれるので、Machine の一覧に出た image と照合する。

   ```sh
   fly releases --image -a "${FLY_APP:?}"
   ```

3. schema の変更を伴う場合は、`momo-db` の migration を先に本番へ適用する。先に適用できるのは、いま動いている Bot と `momo-result` の両方がそのまま動く変更だけである。
4. 設定を変えた場合は、変更前の本文を `private/` に別名で残してから stage する。

   ```sh
   fly secrets set --stage SUMMIT_CONFIG_TOML=- -a "${FLY_APP:?}" < private/config/production.toml
   ```

5. 配備する `main` の commit を checkout し、その commit の成功した `Release / Verify` サマリーから `RELEASE_IMAGE` に `ghcr.io/<owner>/<repo>@sha256:…` を設定する。運用 PC で Skopeo を使い、検査済み image を同じ digest のまま Fly registry にコピーする。非公開の GHCR パッケージには事前に読み取り権限でログインする。以下はリポジトリ直下で実行する。

   ```sh
   (
     set -eu
     : "${FLY_APP:?}" "${RELEASE_IMAGE:?}"
     printf '%s\n' "$RELEASE_IMAGE" | grep -Eq '^ghcr\.io/[a-z0-9._/-]+@sha256:[0-9a-f]{64}$'
     digest=${RELEASE_IMAGE##*@}
     revision=$(git rev-parse HEAD)
     git diff --quiet HEAD -- fly.toml
     test "$(skopeo inspect --format '{{index .Labels "org.opencontainers.image.revision"}}' "docker://$RELEASE_IMAGE")" = "$revision"
     fly auth docker
     skopeo copy --preserve-digests "docker://$RELEASE_IMAGE" "docker://registry.fly.io/$FLY_APP:$revision"
     fly deploy --image "registry.fly.io/$FLY_APP@$digest" --ha=false -a "$FLY_APP"
   )
   ```

6. 結果を確認する。health check を置いていないので、deploy が成功しても Bot が動いているとは限らない。

   ```sh
   fly status -a "${FLY_APP:?}"
   fly logs -a "${FLY_APP:?}"
   ```

   Machine が 1 台だけで `started` になっていること、`fly machine list --json -a "${FLY_APP:?}"` の `image_ref.digest` が配備した digest と一致すること、今回の起動のログに起動処理の完了が出ていること、Discord で Bot がコマンドに応答することを見る。

## 稼働イメージの再検査

最初の Go 版配備時に GitHub Environment `production-read` の対象ブランチを `main` に限定し、secrets に `FLY_APP` と Machines の参照権限を持つ有効期限付き読み取り専用 `FLY_READ_TOKEN` を設定する。`Rescan deployed image` を `main` から手動実行し、参照とスキャンを確認したら repository variable `PRODUCTION_RESCAN=true` を設定する。

毎週火曜 12:23 JST に、稼働中の 1 台の manifest digest を Fly から読み取り、GHCR に保存した同じ image を最新の脆弱性 DB で検査する。修正版のないものも含めて HIGH・CRITICAL があれば失敗として通知対象にする。台数・状態・digest が確認できない場合や、GHCR に対応する image がない場合も失敗する。稼働中と rollback 用の digest は GHCR に保持する。

## rollback

戻す先の image を deploy した commit の `fly.toml` を使い、image を指定して deploy し直す。確認は deploy と同じである。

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

- `fly secrets set` は Machine をすぐに再起動する。変更の後は deploy と同じ確認をする。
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
- 旧 `summit` の image へ戻すときは、旧 `summit` のリポジトリの `fly.toml` を使う。起動 command と環境変数がそこにある。
- 旧 `summit` は、設定があれば `momo-result` からの通知を private network で受けている。切替の前に利用の有無を確認し、続けるなら Go 版に受付を実装して、送る側の接続先と token を揃えてから切り替える。受付のない間に送られた通知は失われる。
- 別の app として動かす場合は、旧 app の Bot が止まったことを確認してから Go 版を起動する。
