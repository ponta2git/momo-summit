# アーキテクチャ設計

`momo-summit`（Go 版）の設計原則、パッケージ依存境界、並行制御・永続化・ライフサイクルの不変条件、設定・チューニングの制約条件、および主要な設計判断の根拠をまとめる。

## この文書の範囲と扱い方

- **本書が正本とするもの**: 設計原則、パッケージ責務と依存グラフ（DAG）、並行制御・共有 DB・Discord・起動/停止の不変条件、終了コード、設定分離とチューニングの制約条件、採用ライブラリの選定根拠と却下した代替案。
- **他の正本へ委ねるもの**:
  - 業務仕様: [requirements.md](./requirements.md) / 外部契約: [contracts.md](./contracts.md) / 基盤条件: [infrastructure.md](./infrastructure.md) / テスト設計: [testing.md](./testing.md) / 開発手順: [development.md](./development.md) / 運用手順: [operations.md](./operations.md)
  - 現行の型・関数・ファイル構成: ルートの `main` パッケージ（[main.go](../main.go)・[startup.go](../startup.go)）および `internal/` のソースコード
  - チューニング既定値: [internal/config/tuning.go](../internal/config/tuning.go)
  - 依存ライブラリの版: [go.mod](../go.mod) / 静的検査規則: [.golangci.yml](../.golangci.yml)
- **更新と改善の考え方**: パッケージ内部のファイル分割や非公開構造、既定値の微調整はソースコードを正とし、本書の不変条件と各正本契約を満たす限り、より単純で堅牢な設計へ自律的に改善してよい。パッケージ構成・依存方向・不変条件・終了コード・採用ライブラリ・主要なトレードオフ判断を見直すときは本書も同時に更新する。

---

## 1. 設計原則

1. **正本は PostgreSQL、プロセスは揮発的実行機とする。** 永続化済みの募集と未完了通知は DB から再開する。プロセス内メモリに持つ状態は再起動時に失われても整合が壊れないものに限る（Discord 送信結果の DB 確定前に停止した場合の重複投稿は許容する。[contracts.md](./contracts.md#出欠通知の軽量-outbox-と単一タイマ駆動)）。
2. **純粋なコアと深いモジュールで複雑さを閉じ込める。** 業務ルール（`internal/attendance`）と文面・`custom_id` 生成解析（`internal/ui`）を外部 I/O なしの純粋関数に置き、PostgreSQL トランザクション境界（`internal/postgres`）と Discord 境界（`internal/discord`）をそれぞれ 1 つの深いモジュールに集約する。テーブル単位の薄いラッパーや不要な中継層は作らない。
3. **不変条件は型・境界・静的検査で構造的に守る。** トランザクション内の Discord I/O 禁止、出欠専用 outbox の `family = 'attendance'` 隔離、メンション自動パース無効と許可リスト限定、秘匿情報の非出力は、呼び出し規約の徹底ではなくパッケージ境界・型・静的検査で防ぐ。
4. **業務上の拒否・スキップは値（列挙型）で返し、`error` は基盤異常に限る。** 期限切れ・古いボタン・金曜自動募集のスキップなどを列挙型（`exhaustive` で網羅検証）として扱い、正常な業務拒否が障害リトライや不要な DB アクセスを引き起こさないようにする。
5. **単一プロセス直列化と DB 防衛の二層で整合性を守る。** 通常時は単一の書込み経路で状態変更と outbox 配送を直列に実行し、誤って 2 プロセスが起動しても DB の一意制約・短い行ロック・期待状態付き条件付き `UPDATE` でデータ破壊を防ぐ。

---

## 2. パッケージ構成と依存境界

配備対象は単一バイナリであり専用 CLI も持たないため（[contracts.md](./contracts.md#スラッシュコマンド同期)）、実行入口はルート [main.go](../main.go)、実装は `internal/` 配下の 6 パッケージとする。将来の 6PN 受信や Webhook 追加が必要になった場合も、新しい境界アダプタを追加しコア層は無改修とする。SQL を Go コード内に持ち、テスト用の schema を複製せず `momo-db` から取得することで、[Dockerfile](../Dockerfile)・[.dockerignore](../.dockerignore)・[fly.toml](../fly.toml) を最小に保つ。

| パッケージ | 責務（1 文） | 内部 import | 主な外部依存 |
|---|---|---|---|
| `main` | 設定検証・起動前前提チェック/回復・各 `Options` の組立・signal と終了コードを司る | 全 6 パッケージ | なし |
| `internal/config` | 必須 3 環境変数・TOML・チューニング不変条件を検証し、秘匿済み設定またはエラーを返す | なし | `go-toml/v2` |
| `internal/attendance` | 出欠の業務型・JST 日時・日付/週キー・判定・通知モデルを標準ライブラリだけで表現する | なし | なし（stdlib のみ） |
| `internal/postgres` | 共有 DB の起動時復旧・ユースケース単位 Tx・出欠専用 outbox の全 SQL を閉じ込める | `attendance` | `pgx/v5`, `google/uuid` |
| `internal/discord` | Discord Gateway / REST を包み、独立 ack・安全なメンション・Gateway 終了分類・秘匿ログ/エラーを保証する | なし | `disgo` |
| `internal/ui` | 永続状態から Discord 文面・ボタン・コマンドを構築し、`custom_id` を厳密解析する | `attendance`, `discord` | `google/uuid` |
| `internal/bot` | 稼働中の Interaction 受付・単一書込みループ・公開再描画・コマンド同期補完・ドレインを駆動する | `attendance`, `ui`, `discord` | `google/uuid` |

```text
main ──► config, attendance, postgres, discord, ui, bot

bot  ──► ui ──► attendance, discord
     ├──► discord
     └──► attendance

postgres   ──► attendance
config     ──► (stdlib + go-toml/v2)
discord    ──► (stdlib + disgo)
attendance ──► (stdlib ONLY)
```

### 境界ルールと静的強制

- **呼び出し側定義の小さなインターフェース**: `internal/bot` が必要最小限の永続化・Discord インターフェースを定義し、アダプタ側が暗黙的に満たす。
- **Discord 操作の所有者**: Bot の組立時に、Gateway 制御、Interaction 応答、公開投稿の新規送信、既存投稿の編集をそれぞれの担当へ渡す。ルーターの Discord インターフェースには Interaction 応答だけを公開する。新規投稿は outbox の送達確定と組にできる書込みループへ、公開編集は最新の永続状態を読む再描画処理へ集約する。
- **設定の非伝播**: 各パッケージが独立した `Options` を定義し、`main` が設定を詰め替えることで `internal/config` への依存拡散を防ぐ。
- **静的検査による保護（[.golangci.yml](../.golangci.yml)）**:
  - `depguard` で上図の禁止 import（`attendance` の外部/内部 import 禁止、`postgres` から `discord`/`ui`/`bot`/`config` 禁止、`bot` から `postgres`/`config` 禁止等）を検査する。
  - `forbidigo` で `sql.(DB|Tx|Conn).Prepare(Context)`、`time.Local`、`time.LoadLocation`、および純粋/永続化層（`attendance`/`ui`/`postgres`）での `time.Now` を禁止する。
- **テスト支援パッケージ**: 統合テスト用の一時 DB を用意する `internal/postgres/pgtest` と、値をフィールドごとに比較して差分を名指しする `internal/fieldtest`（標準ライブラリのみ）は上表の 6 パッケージに数えず、`_test.go` からだけ import する（`depguard` で本番混入を防ぐ）。

---

## 3. 並行制御とライフサイクルの不変条件

Interaction の受付順・検証順は [contracts.md](./contracts.md#interaction-の受付と検証順) に従う。並行処理の内部実装はソースコードに委ね、アーキテクチャとして以下の不変条件を守る。

- **Gateway 読取りの非ブロックと panic 隔離**: Gateway のイベントコールバック上で重い処理や同期 I/O を行わず、WebSocket 読取りと heartbeat を妨げない。各 Interaction ハンドラ最外周で panic を捕捉し、1 件の異常でプロセス全体を落とさない。
- **初期応答（ack）の独立性**: Discord の 3 秒応答（`deferUpdate` / `reply` / `deferReply`）は業務 DB・書込みキュー・outbox から完全に独立した専用 REST 経路（短いタイムアウト・再試行なし）で先行実行する。ack に失敗した場合は業務処理を開始しない。
- **入口検証と DB 状態検証の分離**: サーバー・チャンネル・固定 4 名・構文の入口検証を通過する前に DB へ一切触れない。公開回答・公開欠席ボタンは「状態と期限 → `ask_message_id` 未確定の投稿待ち拒否 → `ask_message_id` 一致」の順に検証し、ephemeral 確認ボタン確定時は `ask_message_id` を照合せず対象 Session の状態・期限や現在週・未作成・未停止を再検証する。
- **単一書込み直列化と送信確定の保護**: すべての状態書込み Tx、次回起床タイマ、および outbox 先頭 1 件の配送は単一の直列ループで実行する。各 Tx は開始時の JST 単一スナップショット時刻を使う。
  - Discord REST が送信成功と `message_id` を返した直後に DB の `DELIVERED` 確定だけが一時失敗した場合は、その送信結果を保持し、再送せず DB 確定のみを最優先で再試行する。確定完了または既終端まで後続の配送と書込みコマンドを待機させる。募集投稿の ID を保存する前に `/cancel` が通知を取り消すと、元投稿のボタンを無効化できなくなるためである。
  - 処理単位の合間で停止合図と受付済みの利用者操作を優先評価する。初回募集送信の DB 確定が 0 行更新でも投稿済みメッセージの無効化は行わず、`ask_message_id` 照合で正規 1 通に収束させる。
  - エラー時はジッタ付き指数バックオフで待機し、進捗がないまま次回起床時刻が現在以前になる周回には最小スリープを入れて Neon への空転クエリを防ぐ。長時間待機は分割スリープし、早着時は DB に接続せず待機し直す。
- **公開メッセージ再描画の分離と起動時修復**: 状態変更の commit 後（commit 結果不明時を含む）は必ずスケジューラ起床を先に要求してから公開メッセージの再描画を依頼する。再描画は対象 Session ごとに集約し、編集直前に最新永続状態から再構築・PATCH することで古い状態による上書きを防ぐ（403・404 は再試行しない）。起動時は `ask_message_id` を持つ最新 Session とその親 Session（最大 2 件、旧版 `source = 'legacy'` を除く）を再描画対象にし、強制終了時のボタン無効化・フッター表示を回復する。
- **デッドロック不在の設計条件**: コンポーネント間の通知・結果返却は非ブロッキングまたは有界キューとし、読取り経路（`/status`・確認プレビュー・再描画）の同時実行数を DB プール上限未満に制限して書込み枠の枯渇を防ぐ。着手が期限を超えた未着手要求は破棄し、投入済み要求の応答待ちはドレイン直前の commit 結果を取りこぼさない。すべての外部 I/O と停止段階に有限タイムアウトを設ける。

---

## 4. 永続化・共有 DB・Neon 対策の不変条件

- **PgBouncer Transaction Pooler 互換**: 接続設定をコード側で強制し、名前付き prepared statement を一切作らない（単純実行モード・statement/description キャッシュ 0）。セッションに依存する `SET`・`LISTEN`・`NOTIFY`・`PREPARE`・session lock は使わない。
- **Scale to Zero 親和**: アイドル接続に正の有限上限時間（`> 0`）を設定して順次解放させ、待機中の定期クエリやバックグラウンド `Ping` は発行しない。
- **トランザクション規律**: 書込み Tx は `READ COMMITTED` を明示し、先頭でトランザクションローカルの `statement_timeout`・`lock_timeout`・`idle_in_transaction_session_timeout` を適用して共有 DB の `momo-result` を待たせない。複数テーブルに触れる行ロック順は **`weekly_ask_schedules` → `sessions` → `discord_notifications`** に統一し、更新対象行は期待状態・期限条件付き `UPDATE` とする。読取りスナップショットは 1 文 SQL または `REPEATABLE READ READ ONLY` とする。省略する旧排他機構は [contracts.md](./contracts.md#一意性と排他制御) に従う。
- **DB TimeZone・型非依存**:
  - 瞬間時刻は Go 側から単一スナップショットの `$n::timestamptz` として渡し、SQL の現在時刻関数（`now()`・`CURRENT_DATE` 等）は使わない。
  - 開催候補日（`date` 列）は検証済み `YYYY-MM-DD` 値型で `$n::date` / `::text` 経由の往復を行い、ISO 週キーは実在する `YYYY-Www` のみ受理する。
  - `jsonb` 引数は単純実行モードでの `bytea` 誤送信を防ぐため文字列＋`$n::jsonb` で渡す。
- **出欠専用 outbox の構造的隔離**:
  - 公開 API に family 引数を持たせず、`discord_notifications` に対する全 SQL に `family = 'attendance'` を固定する。
  - `payload` は表示名・描画済み文面を含まない最小 JSON とし、Session 単位の通知取消は既知の `dedupe_key` の完全一致で行う。
  - 禁止 SQL 構文および `'attendance'` の記載漏れはパッケージ内の静的ガードテストで検出し、`family = 'result'` への非干渉は実 PostgreSQL 統合テストで最終検証する。
- **共有スキーマと切替期間の扱い**:
  - スキーマ定義の正本は `momo-db` に置き、このリポジトリに DDL を複製しない。CI で commit 固定の `momo-db` migration を適用した DB に対して検証し（[development.md](./development.md#統合テスト)）、配備時は対象 DB の適用履歴を確認する（[contracts.md](./contracts.md#スキーマ前提と-id-互換性)）。
  - 旧版との切替期間中は、起動時復旧の前に旧版固有の Session 状態（`POSTPONE_VOTING`・`CANCELLED`）と `family = 'attendance'` の `IN_FLIGHT` 通知の残存を確認し、残っていれば終了コード 4 で停止する。切替手順の撤去と同時にこの暫定検査も外す（[operations.md](./operations.md#旧-summit-からの切替)）。

---

## 5. 起動・エラー分類・グレースフルシャットダウン

### 起動フェーズ

起動前の前提検証と一時障害バックオフは `main` が担い、準備済みのアダプタでランタイムを開始する。

1. **初期化・設定検証**: stdout JSON `log/slog` と `SIGTERM`/`SIGINT` 監視を初期化し、設定とチューニング不変条件を検証する。Go ランタイムのメモリ上限（`GOMEMLIMIT`）が未設定のときだけ既定のソフト上限を適用する。設定不備は **終了コード 3**。
2. **DB 起動時復旧**: 切替期間中の暫定残存チェック、固定 4 名の非破壊同期、作成 24 時間以内の未整理 `FAILED` 出欠通知の復帰、および起動時再描画対象の取得を行う。切替残存や認証・接続先・権限の前提不備は **終了コード 4**、一時障害はプロセス内バックオフで再試行する（signal 中断時は **終了コード 0**）。
3. **Discord 事前確認・初回コマンド同期**: token と `SessionStartLimit` を確認し、残数が閾値以下ならリセットまでプロセス内で待機する。続けて Gateway 接続前に 4 コマンドの初回同期を試行する。事前確認の 401 またはコマンド同期の 401・403・404 は **終了コード 5**。コマンド同期の一時障害は起動を続行しバックグラウンドで再試行する。
4. **ランタイム起動**: 期限超過の締切判定と outbox 配送は Gateway 状態から独立させるため、書込みループと再描画を Gateway 接続より先に開始する。初回の期日判定と週次自動募集判定が完了した時点で業務受付中へ遷移する（コマンド同期の補完や outbox バックオフ消化は待たない）。

### エラー分類と終了コード

| コード | 意味・発生条件 |
|---|---|
| `0` | `SIGTERM` / `SIGINT` による正常停止（起動中バックオフの signal 中断およびドレイン完了後） |
| `1` | 想定外の内部終了（signal 未受信でランタイムが `nil` を返した場合を含む） |
| `2` | Go ランタイム panic |
| `3` | 設定不備（必須 3 環境変数・TOML） |
| `4` | DB 前提不一致（接続設定不備・暫定切替残存・SQLSTATE `28P01`/`28000`/`3D000`/`42501`） |
| `5` | Discord 前提不一致（事前確認 401 / コマンド同期 401・403・404 / Gateway 再接続不可 close code 4004・4010〜4014） |

- 稼働中に再接続不可の Gateway 終了やバックグラウンドコマンド同期の 401・403・404 を検知した場合は、ドレイン経路を通って終了コード 5 で終わる。
- 稼働中の一時障害はプロセス内バックオフで継続し、通常配送の恒久 4xx（429 除く）はプロセスを止めず当該通知行を `FAILED` にする。
- 新規 Identify には最小間隔と 24 時間ローリング上限を課し（Resume は通過）、停止開始時は待機中の Identify も即時解除する。

### グレースフルシャットダウンの段階構造

停止合図と処理中完了用の context を分離し、Fly の `kill_timeout`（[fly.toml](../fly.toml)）より短い総予算（[internal/config/tuning.go](../internal/config/tuning.go)）で段階的に閉じる。

1. **受付停止**: 状態をドレイン中へ遷移させ、待機中 Identify を解除し、新規配送と新規業務処理の開始を止める。
2. **通常ドレイン**: 書込みループが実行中の 1 単位と送信成功済み通知の最終確定試行を終えてから、再描画の最終 1 周を行う。この順序により、停止合図の後に commit した募集も最終描画に含まれる。実行中のハンドラの完了を待ち、書込みループと再描画の停止までは届く Interaction に再試行を案内する。未着手キューにも再起動中を返す。
3. **強制収束**: 通常ドレイン超過時は処理中 context をキャンセルし、短い猶予だけ待つ。
4. **接続解放と終了**: Gateway 切断と DB クローズをそれぞれ有限上限付きで実行し、signal 経路なら 0、致命エラー経路なら該当非 0 コードを返す。

---

## 6. 設定分離とチューニングの制約条件

### 4 層の分離

環境変数の入力契約は [infrastructure.md](./infrastructure.md#設定の入力) に従い、設定を次の 4 層へ分離する。

| 層 | 内容 | 配置先 | 方針 |
|---|---|---|---|
| **1. 機密情報** | `DISCORD_TOKEN`, `DATABASE_URL` | Fly secrets | 必須。秘匿型でラップし書式化・ログ出力を常に `[REDACTED]` に固定する |
| **2. 環境固有の構造化設定** | `SUMMIT_CONFIG_TOML` | Fly secret | 必須。未知キーを拒否する厳密検証を行う |
| **3. 性能・リソースチューニング** | コード内チューニング構造体 + Go 標準 `GOMEMLIMIT`（任意） | [internal/config/tuning.go](../internal/config/tuning.go)（必要時のみ Fly 側 `GOMEMLIMIT`） | アプリ独自環境変数は増やさず 3 変数契約を守る。`GOMEMLIMIT` 未設定時のみ既定ソフト上限を適用する |
| **4. 業務仕様定数** | 募集時刻・締切・時刻枠・リマインド・順延・試行上限・回復窓 | `internal/attendance` | 仕様で固定のため設定化しない |

### チューニング時に守るべき構造的不等式

具体的な既定値は [internal/config/tuning.go](../internal/config/tuning.go) を正本とし、調整時は検証関数が強制する以下の関係を維持する。

- **プール枠の保護**: `DBConnMaxIdle > 0`（Neon アイドル解放）、`1 <= DBReadConcurrency < DBMaxOpenConns`（書込み枠の確保）。
- **Tx 予算の整合**: `DBLockTimeout <= DBStatementTimeout`、`DBConnectTimeout + DBStatementTimeout <= DBTxTimeout`。
- **応答・配送・待機予算の整合**: `DiscordAckTimeout < 3s`、`CommandEnqueueDeadline >= 配送 1 単位（Peek + Send + Tx）`、`InteractionWaitTimeout >= CommandEnqueueDeadline + Tx`。
- **停止予算の整合**: `ShutdownGrace >= 配送 1 単位`、`ShutdownGrace + CancelWait + GatewayClose + DBClose < Fly kill_timeout`。
- **Gateway 上限保護**: `IdentifyMaxPer24h < 1000`（Discord 24h 上限に対する安全余裕）。

### 設定エラーの秘匿

設定不備エラーには定義済みの項目名・特定できた場合の行番号・定義済みの理由のみを含め、元エラー・入力値・未知キー名・パーサ診断文・DSN 解析エラー文面は保持も出力もしない（[infrastructure.md](./infrastructure.md#設定の入力)）。

---

## 7. 外部依存・境界セキュリティ・可観測性・テスト層

### 採用ライブラリの選定根拠

具体的なバージョンは [go.mod](../go.mod) を正本とする。脆弱性の受入基準は [operations.md](./operations.md#ブランチとリリース候補) および [operations.md](./operations.md#稼働イメージの再検査) に従う。

| 用途 | 採用モジュール | 選定根拠と制約 |
|---|---|---|
| 設定 TOML | `github.com/pelletier/go-toml/v2` | 推移依存 0。[infrastructure.md](./infrastructure.md#設定の入力) と [.golangci.yml](../.golangci.yml) の `musttag` 準拠。未知キー拒否と行番号抽出により秘匿要件を満たす。 |
| PostgreSQL | `github.com/jackc/pgx/v5`（`stdlib`） | `database/sql` と統合でき `sqlclosecheck` / `rowserrcheck` が効く。単純実行モードとキャッシュ 0 で PgBouncer と Scale to Zero の双方に適合する。 |
| Discord | `github.com/disgoorg/disgo` | rate limiter 待機を含め context で制御でき、ack 用と通常用で独立した HTTP/REST クライアントを分離できる。`Nonce` + `EnforceNonce` を型付きで持ち、音声系をリンクしない。 |
| UUID | `github.com/google/uuid` | 推移依存 0。新規レコードや確認ボタン nonce の UUID 生成と `custom_id` の canonical UUID 検証に使う。 |

ログ（`log/slog`）・時刻（`time.FixedZone`）・タイマ（`time.Timer`）・ジッタ乱数（`math/rand/v2`）・ハッシュ（`crypto/sha256`）・HTTP（`net/http`）・並行時刻テスト（`testing/synctest`）は Go 標準ライブラリで完結させる。

### Discord 境界の安全制約

- **2 系統独立 REST**: ack 用と通常用で独立した HTTP/REST クライアント（リダイレクト無効・再試行 0・既定メンション全拒否）を持つ。
- **全経路での `AllowedMentions` 明示**: 送信・編集・応答・応答編集・follow-up の全経路で自動パース無効（`"parse":[]`）と固定 4 名照合済みの `AllowedMentions` を明示指定する（既定値任せにしない）。
- **SDK ログとエラーの秘匿**: SDK 内部ロガーは `body`・Interaction token を含む `endpoint`・`*url.Error` を出し得るため、許可リストの安全キーのうちスカラー値だけを通す（グループや任意値は入れ子の属性やエラー文を運び得るため落とす）ハンドラで WARN 以上に絞り、境界エラーも元エラー詳細を露出させない。

### 可観測性（`log/slog`）

- stdout への単一 JSON ハンドラのみを用い、`sloglint`（静的メッセージ、`snake_case`、`*Context`）を守る。
- メンバー識別は設定順の `member_no`（0〜3）に限定し、Discord user ID・表示名・token・DSN・Interaction token・`payload`・生ドライバーエラーを出さない。
- ヒープ使用量や DB プール統計などの内部状態は起動・遷移・障害・`/status` 応答時にのみ観測し、監視目的で DB を起こさない。

### テスト層の役割分担

| テスト層 | 前提条件 | 検証責務 |
|---|---|---|
| **実 PostgreSQL 統合テスト** | 一時 PostgreSQL 18 と commit 固定の `momo-db`（`MOMO_SUMMIT_TEST_DATABASE_URL` 設定時、`private/` 不要。[development.md](./development.md#統合テスト)） | `momo-db` 実スキーマでの読み書き互換、一意制約と条件付き更新、非 JST セッション TimeZone での日付往復、トランザクション原子性境界、`family = 'result'` 非汚染、競合シナリオ |
| **境界・並行テスト** | テスト用の Discord・HTTP・store、明示的な同期点や `testing/synctest` | Bot の受付・ドレイン・再描画の順序、Discord の JSON・メンション・レート制限・close 分類・ログの秘匿。永続化を含む Gateway からのシナリオは実 DB と組み合わせる。 |
| **純粋単体テスト** | DB・Discord・`private/` 不要 | 境界時刻・出欠判定、設定とエラー分類、文面・ボタン ID の外部契約。パッケージの入出力から結果を検証する。 |
| **静的検査・イメージ検査** | CI `Verify`（[development.md](./development.md)・[operations.md](./operations.md)） | SQL と fuzz コーパスのガード、`go mod tidy`・`go fix`・`golangci-lint`（依存境界・`Prepare*` 禁止を含む）・最終 image の Trivy 検査 |

入力の選び方は各層で決める。たとえば締切時刻の境界は単体の表で、タイマ再実行時の履歴と通知の件数は実 DB で検証する。代表例、全列挙、固定シード生成、Go 標準 fuzz の選択基準は [testing.md](./testing.md)、実行コマンドは [development.md](./development.md#テストの実行と反例再現) を参照する。

---

## 8. 主なトレードオフと却下した代替案

| 採用しなかった案 | 採用しなかった理由 |
|---|---|
| `internal/service` 層 + 汎用 `Tx` interface + `txAdapter` | 実装が PostgreSQL 1 つだけの規模で大きな `Tx` interface と中継層を作ると、行ロック順と条件付き `UPDATE` の不変条件が 2 層へ分断される。`attendance`（純粋判定）+ `postgres`（ユースケース単位 Tx）+ `bot`（小さな ports interface）の 6 パッケージのほうが深く明快。 |
| outbox 配送の別 goroutine 並列化 | 単一プロセス内で `/cancel` と送信開始が競合し、claim/lease 状態が必要になる。単一書込み経路が 1 単位ずつ所有し ack と読取りを独立させるほうが、契約に忠実で競合がない。 |
| 任意チューニング用環境変数の追加 | [infrastructure.md](./infrastructure.md#設定の入力) の 3 環境変数契約と矛盾し、タイムアウト間の不変条件を壊す誤設定面を増やす。コード内の検証関数で整合性を強制し、メモリ上限のみ Go 標準 `GOMEMLIMIT` を併用する。 |
| `pgxpool` 直接利用 / ORM / `sqlc` | 小規模な固定 SQL 群かつスキーマ正本は別リポジトリ（`momo-db`）。`database/sql` + `pgx/v5/stdlib` なら `sqlclosecheck` / `rowserrcheck` と自然に合致し、生成ツールやスキーマ二重管理を避けられる。 |
| `time/tzdata` 埋め込み + `time.LoadLocation` | 業務時刻は DST 対象外の JST 固定（[contracts.md](./contracts.md#時刻)）。`time.FixedZone("Asia/Tokyo", 9*60*60)` はバイナリ増加と `LoadLocation` 失敗経路を省ける。 |
| 公開 HTTP healthcheck / pprof / 外部 cron | [infrastructure.md](./infrastructure.md#構成) の非公開・単一プロセス前提に反する。 |
