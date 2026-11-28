# インフラ条件

momo-summit を動かす基盤の構成と、それが実装に求める条件をまとめる。本番を操作する手順は [operations.md](./operations.md)。

## 構成

| 項目 | 内容 |
|---|---|
| 実行基盤 | Fly.io の Machine 1 台で、process を 1 つ常時起動する |
| Machine | region `nrt`、`shared-cpu-1x`、メモリ 256 MB、volume なし |
| DB | Neon の PostgreSQL。`momo-result` と共有し、schema と migration は `momo-db` が持つ |
| 通信 | Bot から Discord と DB へ接続するだけで、外から受ける公開 service はない |
| image | Go の静的 binary 1 つを非 root で動かす |

Machine の設定値は [fly.toml](../fly.toml)、image の作り方は [Dockerfile](../Dockerfile) にある。

## Bot は常に 1 つだけ動かす

Discord Gateway への接続と、時刻で動く処理は process ごとに持つ。Bot が 2 つ動くと募集や通知が重複する。Gateway の接続は HTTP の着信では起動できないので、止めておいて必要なときに起こす構成も取れない。

- Machine を増やさない。`fly deploy` は standby Machine を作らないよう `--ha=false` で実行する。
- deploy の方式は `immediate` にする。`bluegreen` と `canary` は新旧の Machine を並べて動かすので使わない。
- 外部の cron や別の Machine へ処理を分けない。
- 本番と同じ Bot token や DB を使う Bot を、本番の Machine と同時に動かさない。

Machine が 1 台であることは運用を単純にするための前提で、DB の一意制約や排他を省く理由にはしない。誤って 2 つ動いたときも DB の内容が壊れないようにする。

## 状態は DB に置く

Machine の file system は再起動と deploy のたびに image の内容へ戻る。保存が必要な状態はすべて DB に置き、メモリ上の timer や cache は起動時に DB から作り直せるものだけにする。

## 停止と再起動

Fly は Machine を止めるとき process に signal を送り、`kill_timeout` の 30 秒を目安に待って強制終了する。この猶予は保証されず、短く打ち切られることも、host の障害やメモリ不足で猶予なしに止まることもある。deploy で送る signal は `SIGTERM`（`kill_signal`）で、`fly machine stop` と `fly machine restart` は `--signal` を省くと `SIGINT` を送ると help に書かれている。

process が終了した後の扱いは restart policy で決まり、`on-failure` にしている。

| 終了の仕方 | Fly の動作 |
|---|---|
| 0 以外で終了 | Machine を再起動する。再起動は 5 分の間に 10 回までで、それを超えると Machine は停止する |
| 0 で終了 | 再起動せず、Machine は停止する |

公開 service がないので、停止した Machine は着信では起きない。人が起動するまで Bot は止まったままになる。そのため実装は次を守る。

- `SIGTERM` と `SIGINT` のどちらでも、新しい処理の受付と時刻で動く処理を止め、30 秒より短い上限で処理中の仕事を待ち、DB と Discord の接続を閉じて 0 で終了する。
- どの時点で強制終了されても、次の起動時に DB から進行中の募集と未完了の送信を再開できるようにする。
- signal を受けたとき以外は 0 で終了しない。
- DB や Discord の一時的な障害では終了せず、process の中で間隔を空けて再試行する。
- 設定の不備は Discord へ接続する前に検出し、0 以外で終了する。

Fly は公開 service のない常時起動の app に、終了のたびに必ず再起動する `always` を勧めている。これを採らないのは、接続した後に落ちる不具合があると、再起動のたびに Gateway へ新しく接続し、Discord が定める新規接続の上限（24 時間に 1,000 回）を消費し続けるからである。`on-failure` が止めるのは短い間隔で繰り返す終了だけなので、間隔の空いた異常終了が続いていないかはログで確かめる。

## 設定の入力

アプリが受け取る設定は環境変数だけで、起動時に一度読む。本番では 3 つとも Fly の secret として渡す。

| 環境変数 | 内容 |
|---|---|
| `DISCORD_TOKEN` | Bot の token |
| `DATABASE_URL` | DB の接続文字列。Neon の pooler を経由するもの |
| `SUMMIT_CONFIG_TOML` | secret ではない設定の TOML 本文。サーバーとチャンネルの ID、固定メンバー 4 名の ID と表示名 |

`SUMMIT_CONFIG_TOML` の書式は [config.example.toml](../config.example.toml) にある。中身は認証情報ではないが、実際の ID と表示名は公開しない。値を入れたファイルは `private/config/` に置き、その本文を環境変数に入れる。本番への反映は [operations.md](./operations.md#設定と-secret-の変更)。ローカルでも同じ 3 つの環境変数を渡して起動する。

- 設定に入れるのは環境ごとに変わる値だけにする。募集の時刻や締切のように仕様で決まっている値は、設定にせずコードに書く。
- 起動時にすべての値を検証する。設定にあって実装が知らない key も不備として扱う。
- 不備を知らせる出力には、理由と、特定できた場合の行番号と、実装が定義した項目名だけを書く。環境変数の値、未知の key の名前、parser が返す診断文は出さない。どれも入力の一部をそのまま含む。

形式は TOML にした。文字列に引用符が必須で値の型を推測しないので、引用符を忘れた Discord ID は整数として読まれ、文字列の項目と型が合わずに読込が失敗する。コメントを書け、`[[members]]` は Go の struct の slice にそのまま対応する。

Go の標準 library は TOML を読めないので、読込には `github.com/pelletier/go-toml/v2` を追加する。ほかの module に依存せず、未知の key を拒否でき、読込の error から行番号と key を取り出せる。

## DB

- 実行時は pooler 経由の `DATABASE_URL` だけを使う。pooler は transaction ごとに接続を割り当てるので、複数の transaction が同じ接続を使い続けることに依存する機能（`SET`、`LISTEN`、session 単位の advisory lock、SQL の `PREPARE`）は使えない。設定と lock は transaction の中で完結させる（`SET LOCAL`、transaction 単位の advisory lock）。
- 仕事のない間は DB へ問い合わせ続けない。Neon の Scale to Zero が有効な compute は問い合わせのない間は止まり、短い周期の polling はこれを妨げる。次に処理する時刻を DB から求め、その時刻に合わせて timer を張る。
- schema と migration は `momo-db` が持つ。このリポジトリに migration の仕組みを置かず、`fly.toml` の `release_command` でも実行しない。schema の変更は app の deploy より先に適用するので、その時点で動いている Bot と `momo-result` の両方がそのまま動く変更にする。
- backup は Neon の PITR に任せ、アプリ側で dump を取らない。固定 4 名が週 1 回使う規模なので、Summit の募集については、復旧に 1 時間ほどかかることと、最悪でその週の状態を失うことを許容する。DB を共有する `momo-result` の記録に、この許容は当てはめない。

## 時刻

業務上の時刻はすべて JST で扱う。image には timezone の設定がなく、process の local time は UTC になるので、実装は JST を明示して計算と表示を行う。時計は Fly の host の同期を信頼し、独自の時刻同期は持たない。

## ログと監視

- ログは構造化した JSON を stdout に出し、`fly logs` で読む。token、接続文字列、`Authorization` の値は出さない。
- 外部の監視 service や healthcheck は置いていない。Bot の停止には `fly status` と Discord 上の反応で気付く。
- 実行時の image に shell がないので、調査にはログを使う。調査に必要な情報はログに出す。

## build と image

- [.dockerignore](../.dockerignore) は許可リストで、`Dockerfile` の `COPY . .` が取り込むのは `go.mod`、`go.sum`、Go のソースだけになる。`private/` は builder へ送られない。
- GitHub Actions が `linux/amd64` の最終 image を build し、Trivy で OS と Go binary の両方を検査する。運用では検査済みの digest を指定する。障害時は以前に動いていた image と、その commit の設定に戻す（[配備と復旧](./operations.md#deploy)）。

## 他の app から受信する場合

Go 版は受信する service を持たない。他の app からの受信が必要になったら Fly の private network（6PN）だけで受ける。`fly-local-6pn` に bind し、`fly.toml` に公開 service を足さない。受け付ける本文の大きさと同時に処理する数は、256 MB に収まることを計測して決める。
