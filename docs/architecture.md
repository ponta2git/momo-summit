# アーキテクチャ設計

`momo-summit`（Go 版）の全体構造、並行制御、永続化境界、ライフサイクル、設定・性能チューニング、および品質保証の方針をまとめる。業務仕様は [requirements.md](./requirements.md)、外部との契約は [contracts.md](./contracts.md)、実行基盤の条件は [infrastructure.md](./infrastructure.md)、開発規約は [development.md](./development.md)、本番運用は [operations.md](./operations.md) を参照する。

> **現行のセットアップ範囲と完成時設計の区別**: 本書は完成時のアーキテクチャ設計と受入条件を定義する。現時点のリポジトリは、設定検証（`internal/config`）・時刻と通知モデル（`internal/attendance`）・`custom_id` 解析とコマンド定義（`internal/ui`）・PostgreSQL 接続設定と outbox 基盤（`internal/postgres`）・Discord 境界とメンション/SDK ログ秘匿（`internal/discord`）・単一書込みエンジンとドレイン骨格（`internal/bot`, `main.go`）までを実装済みである。`RecoverStartup`・業務書込み・読取りスナップショット・Gateway イベント変換・Interaction 応答送信・公開募集文面描画の本体は `ErrNotImplemented` または骨格のままのため、現時点でバイナリを起動しても `RecoverStartup` の再試行にとどまり Discord には接続しない。各節では現行範囲と後続実装の受入条件を区別して示す。

## 1. 設計方針と品質特性

### 設計原則

1. **正本は PostgreSQL、プロセスは揮発的実行機とする。** 永続化済みの募集と未完了通知は DB から再開する。プロセス内メモリに置くのは次回起床時刻、再描画待ちの Session 集合、受付中コマンドキュー、および送信成功済み未確定 1 件の保護情報に限る。未着手コマンドはプロセス停止時に失われ得て、Discord 送信結果を永続化する前に停止した場合は重複投稿を許容する（[contracts.md](./contracts.md#出欠通知の軽量-outbox-と単一タイマ駆動)）。
2. **純粋なコアと深いモジュールで複雑さを閉じ込める。** 時刻計算・業務ルール（`internal/attendance`）と文面・`custom_id` 生成解析（`internal/ui`）を外部 I/O なしの純粋関数に置き、PostgreSQL トランザクション境界（`internal/postgres`）と Discord 境界（`internal/discord`）をそれぞれ 1 つの深いモジュールへ集約する。不要な中継層やテーブル単位の薄いラッパーは作らない。
3. **重要な不変条件は境界設計と静的検査で守る。**
   - トランザクション内の Discord I/O 禁止: `internal/postgres` から `internal/discord` / `internal/ui` / `internal/bot` への import を [.golangci.yml](../.golangci.yml) の `depguard` で禁止する。
   - `family = 'attendance'` 隔離と Transaction Pooler / DB TimeZone 禁止構文の排除: `internal/postgres/outbox.go` は family 引数を持たず、対象の SQL 文字列に対して `internal/postgres/sql_guard_test.go` が禁止構文と `'attendance'` の記載漏れを検出する。`result` 行を読み書きしないことは実 PostgreSQL 統合テストの受入条件とする。
   - メンション自動パース無効と許可リスト限定: `internal/discord` の非公開フィールド型 `Mentions` と共通ビルダーを通し、完成時は送信・編集・応答・応答編集・follow-up の全 5 経路で明示的な `allowed_mentions` を送る。
   - 秘匿情報の非出力: `config.Secret` 型、`config.Error`（元エラー非保持）、`postgres.Error`、`discord.Error`、および `disgo` 用許可リスト `slog.Handler` で生入力・token・DSN・URL の流出を型と境界で止める。
4. **業務上の拒否・スキップは列挙型の値で返し、`error` は基盤異常に限る。** 期限切れ・古いボタン・金曜自動募集のスキップなどを列挙型（`exhaustive` linter で網羅検証）として扱い、正常な業務拒否が障害リトライや Neon への空転クエリを引き起こさないようにする。
5. **単一プロセス直列化と DB 防衛の二層で整合性を守る。** 通常時は単一書込みエンジン（`engine`）が状態変更と outbox 配送を 1 単位ずつ直列に実行し、誤って 2 プロセスが起動しても DB の一意制約・短い行ロック・期待状態付き条件付き `UPDATE` でデータ破壊を防ぐ。

### ISO/IEC 25010:2023 品質特性モデルとの対応

| 品質特性 | 本設計での具体策と受入・検証基準 |
|---|---|
| **機能適合性** | `internal/attendance` に業務定数・JST 日時・`Date`・`WeekKey`・通知モデル・状態遷移判定を集約し、全境界値（`21:29:59.999999` と `21:30:00`、金曜 08:00、土曜順延期限、10 分省略境界、年跨ぎ ISO 週、旧 `SKIPPED`/`legacy`）を表形式テストで検証する。 |
| **性能効率性** | Discord の初期応答（ack）は専用 `rest.Rest`（`Timeout=2s`, `WithMaxRetries(0)`）で業務 DB・キュー・outbox から独立させる。待機中は `engine` の次回起床用タイマ 1 本とし、仕事のない間は Bot から定期クエリを発行しない。256 MB Machine を対象とし、Go のメモリソフト上限の既定値を `192 MiB` とする（負荷時の実測 RSS・ack 遅延は配備相当環境で検証する）。 |
| **互換性** | `momo-db`（`0103`〜`0106`）と共存し、全通知 SQL に `family = 'attendance'` を固定する。PgBouncer Transaction Pooler 互換（`QueryExecModeExec`, キャッシュ 0, `set_config(..., true)` のみ）。スキーマ検証は依存列・型系統・一意インデックスの部分集合チェックとし、`momo-db` の加法的変更で壊れないようにする。 |
| **インタラクション能力** | 時刻ボタンは公開メッセージ再描画のみで反映し、欠席・`/cancel`・`/cancel_week` は対象固定の確認ダイアログを挟む。業務受付前・停止処理中・投稿確定待ち・期限切れ・権限外は副作用なしの ephemeral で案内する。着手後に commit 結果が不明となった場合は最新表示の確認を案内する。 |
| **信頼性** | どの時点の強制終了後も永続化済みの募集と未完了通知を DB から再開する。起動時に最新募集と親 Session の再描画を自己修復する。一時障害は終了せずジッタ付き指数バックオフで再試行する。`SIGTERM`/`SIGINT` は 27 秒の設計予算内でドレインして終了コード 0 を返し、Gateway 恒久切断時はゾンビ化せずドレイン後に終了コード 5 で終わる。 |
| **セキュリティ** | 入口検証（Guild → Channel → 固定 4 名 → 構文）通過前の DB アクセスは 0。操作主体は Discord 認証済み user ID のみ信用する。全 5 送信経路で `allowed_mentions.parse = []` を明示し固定 4 名外 ID を拒否する。SDK ロガーは許可リストフィルタで `err`/`body`/`endpoint`/`url` を遮断する。非 root distroless と最小依存で Trivy 検査を通す。 |
| **保守性** | 内部 6 パッケージ間の依存は最長 2 辺で循環しない。各パッケージの責務を 1 文で定義し、[.golangci.yml](../.golangci.yml) の `depguard`/`forbidigo`/`sloglint`/`containedctx`/`exhaustive` で規約逸脱を検出する。`private/` なしでビルドと通常テストが完結する。 |
| **柔軟性** | `CGO_ENABLED=0` の静的単一バイナリ（tzdata 非依存）。機密・構造化 TOML・性能チューニング・業務定数の 4 層分離でローカル・検証・本番を同一バイナリで切替可能。将来の 6PN 受信や Webhook 通知追加時は新アダプタ追加でコア無改修とする（初期実装では作らない）。 |
| **安全性** | 設定不備（終了 3）、DB 前提不一致（終了 4）、Discord 事前確認の 401 およびコマンド同期の 401・403・404（終了 5）は Gateway 接続前に非 0 終了する（稼働中のバックグラウンド同期で 401・403・404 を受けた場合はドレイン後終了 5）。`IdentifyRateLimiter`（最小間隔 120 秒・24 時間上限 500 回）と起動時 `SessionStartLimit.Remaining` 保護で Discord の 1,000 回/24h 上限を守る。ack 失敗時は業務書込みを一切開始しない。 |

---

## 2. ディレクトリ構成とパッケージ設計

配備対象は単一バイナリであり、専用のコマンド同期 CLI も持たないため（[contracts.md](./contracts.md#スラッシュコマンド同期)）、実行入口はルート `main.go` とし、実装を `internal/` 配下の 6 パッケージへ分ける。SQL は `internal/postgres` の Go 文字列定数に置くため、既存の [Dockerfile](../Dockerfile)（`go build -trimpath -o /out/momo-summit .`）、[.dockerignore](../.dockerignore)（`!*.go`, `!internal/**/*.go`）、および [fly.toml](../fly.toml) は変更せずに運用できる。

```text
main.go                          Composition Root（設定・メモリ上限・起動前提検査/回復・配線・signal・終了コード）
internal/
  config/                        必須 3 環境変数・TOML 検証・秘匿エラー・検証済み Tuning
    config.go                    Config, DiscordConfig, MemberConfig, Load
    tuning.go                    Tuning, DefaultTuning, Validate（タイムアウト・プール不等式）
    errors.go                    Error, Problem, Field, Reason（元 error 非保持）
    secret.go                    Secret（常に [REDACTED]）
  attendance/                    純粋ドメイン（標準ライブラリのみ）
    types.go                     業務定数、Session, Status, Source, Choice, Slot, Roster, 各種 Outcome
    clock.go                     JST (FixedZone Asia/Tokyo), Date (YYYY-MM-DD), WeekKey, 期限・次回金曜計算
    notice.go                    NoticeKind, SessionNoticeKinds, SessionDedupeKey, WeeklyDisabledDedupeKey, NoticePayload, DiscordNonce
  postgres/                      PostgreSQL アダプタ（全 SQL・ユースケース単位 Tx・スキーマ検証・outbox）
    db.go                        Options, Store, Open (pgx/v5/stdlib), Close, inTx (set_config), readSem
    errors.go                    Error{Op, Kind, SQLState}, ErrPrecondition（生エラー非露出）
    schema.go                    VerifySchema（テーブル存在・暫定切替残存チェック；詳細照合は後続受入）
    queries.go                   読取りスナップショット（LoadStatusSnapshot, LoadSessionView, LoadStartupRenderTargets）
    mutations.go                 ユースケース単位の原子的書込み（Ask, Answer, Confirm*, ProcessDue, EnsureWeeklyAsk, RecoverStartup）
    outbox.go                    discord_notifications 専用（全 SQL に family='attendance' 固定）
  discord/                       Discord アダプタ（disgo 隠蔽・AllowedMentions・SDK ログ隔離）
    types.go                     Options, Message, Button, CommandDef, Interaction, PreflightInfo
    client.go                    Client（ack/通常 2 系統 REST、Preflight、SyncCommands、Gateway Open/Close）
    mentions.go                  Mentions（非公開フィールド）、buildAllowedMentions（非 nil 空 slice 強制）
    limiter.go                   IdentifyRateLimiter（最小間隔 120s・24h 上限 500・Close 時即時解除）
    sdklog.go                    disgo 用許可リスト slog.Handler（err/body/endpoint/url 除外）
    errors.go                    Error{Op, Kind, HTTPStatus, DiscordCode, CloseCode}, ErrPrecondition, IsFatalGatewayClose
  ui/                            Discord 表現・解析（純粋。ネットワーク I/O なし）
    customid.go                  4 形式 custom_id の Format / Parse（canonical UUID 検証）
    commands.go                  4 スラッシュコマンド定義（/ask, /cancel, /cancel_week, /status）
    messages.go                  公開メッセージ・確認ダイアログ・ephemeral の純粋描画
  bot/                           ランタイム統合（受付・単一書込みエンジン・再描画・27 秒ドレイン）
    ports.go                     Options, ReadStore, EngineStore, DiscordClient（呼び出し側定義の小さな interface）
    bot.go                       Bot.Run（起動順・Gateway 監視・コマンド同期補完・27 秒ドレイン）
    router.go                    Interaction 受付順（ack 先行・phase・入口検証・engineDone 回収）
    engine.go                    単一書込みループ（1 単位優先評価・次回起床タイマ・空転防止・劣化状態）
    renderer.go                  公開メッセージ再描画の単一ライタ（dirty 集約・10 分リトライ・起動時修復）
    backoff.go                   ジッタ付き指数バックオフ
```

### パッケージ責務と依存グラフ（DAG）

| パッケージ | 責務（1 文） | 内部 import | 直接外部依存 |
|---|---|---|---|
| `main` | 設定検証・起動前前提チェック/回復・各 `Options` の組立・signal と終了コードを司る | 全 6 パッケージ | なし |
| `internal/config` | 必須 3 環境変数・TOML・`Tuning` 不変条件を検証し、秘匿済み設定またはエラーを返す | なし | `github.com/pelletier/go-toml/v2` |
| `internal/attendance` | 出欠の業務型・JST 日時・`Date`・`WeekKey`・判定・通知モデルを標準ライブラリだけで表現する | なし | なし（stdlib のみ） |
| `internal/postgres` | 共有 DB のスキーマ検証・ユースケース単位 Tx・出欠専用 outbox の全 SQL を閉じ込める | `attendance` | `github.com/jackc/pgx/v5`, `github.com/google/uuid` |
| `internal/discord` | `disgo` の `gateway`・`rest`・`discord` データ型を包み、独立 ack・安全なメンション・Gateway 終了分類・秘匿ログ/エラーを保証する | なし | `github.com/disgoorg/disgo`, `github.com/disgoorg/snowflake/v2`, `github.com/gorilla/websocket` |
| `internal/ui` | 永続状態から Discord 文面・ボタン・コマンドを構築し、`custom_id` を厳密解析する | `attendance`, `discord` | `github.com/google/uuid` |
| `internal/bot` | 稼働中の Interaction 受付・単一書込みループ・再描画・コマンド同期補完・27 秒ドレインを駆動する | `attendance`, `ui`, `discord` | なし |

```text
main ──► config, attendance, postgres, discord, ui, bot

bot  ──► ui ──► attendance, discord
     ├──► discord
     └──► attendance

postgres ──► attendance
config   ──► (stdlib + go-toml/v2)
discord  ──► (stdlib + disgo/gateway, disgo/rest, disgo/discord, snowflake, websocket)
attendance ──► (stdlib ONLY)
```

`main` が `config.Config` / `config.Tuning` から `postgres.Options`・`discord.Options`・`bot.Options` を組み立てて渡すため、アダプタ層と実行層は `internal/config` に依存しない。`*postgres.Store` はアダプタを介さず `bot.EngineStore` と `bot.ReadStore` を暗黙的に満たす。上図は現行の依存関係を示しており、禁止 import および `Prepare` / `PrepareContext` / `time.Local` / `time.LoadLocation` / 純粋層での `time.Now` の検出ルールを [.golangci.yml](../.golangci.yml) に設定している（違反例による検出確認を後続の受入条件とする）。

---

## 3. 並行制御・直列化・単一イベントループ

### goroutine 構成と `containedctx` 準拠

- **Gateway 読取り（`disgo` 内部）**: 低水準 `disgo/gateway` のイベント callback は読取りループ上で同期実行される。callback は `ReceivedAt` を記録して即座に短命ハンドラ goroutine（`handlerWG.Go`）へ逃がし、WebSocket 読取りと heartbeat を一切ブロックしない。
- **自前 goroutine の役割**:
  - `engine`（常駐 1 本）: すべての状態書込み Tx、業務の次回起床用 `time.Timer` 1 本、および outbox 1 試行の REST 送信を直列所有する。
  - `renderer`（常駐 1 本）: 公開募集メッセージの再描画（PATCH）と再描画リトライ用タイマを直列所有する。
  - Gateway 起動用 goroutine: `Client.OpenGateway` を 1 回だけ呼ぶ専用 goroutine（接続完了またはエラー返却で終了し、切断後の再接続は SDK 内部と `WithCloseHandler` が扱う）。
  - コマンド同期補完 goroutine: 起動時の初回 `SyncCommands` が一時障害だった場合のみ起動し、成功または停止時に終了する。
- `containedctx` 規約に従い、`context.Context` は構造体やキュー要素に保持しない。キュー要素には `deadline time.Time` を持たせ、停止合図は `stopCh <-chan struct{}`、完了通知は `engine.Done()`（`<-chan struct{}`）で行う。

### Interaction 受付順と 3 秒 ack 保護（完成時契約）

[contracts.md](./contracts.md#interaction-の受付と検証順) に従い、入力種別ごとに以下の順序を厳守する（現行の `router.go` は ack・`phaseReady` 判定・入口検証・`ParseCustomID` までの骨格であり、各業務コマンド呼び出しと応答本体は後続実装で接続する）。

- **ボタン（Component）**:
  1. 独立 ack REST（ハンドラ内の試行予算 `2s`、`WithMaxRetries(0)`、rate limiter 待機も ctx で中断）で **`DeferUpdate`** を実行する。Discord の 3 秒期限に間に合わなかった場合を含め、応答失敗時は**業務処理を一切開始しない**。
  2. `phase`（`atomic.Int32`: `phaseStarting` / `phaseReady` / `phaseDraining`）が業務受付中（`phaseReady`）でなければ ephemeral follow-up（「起動中または再起動中です」）を返して終了する。
  3. **入口検証**（軽い順・DB 参照 0）: `guild_id` → `channel_id` → 固定 4 名の `user_id`（Discord 認証済み操作者のみ信用）→ `ui.ParseCustomID`。
  4. 確認ダイアログ表示と取りやめ（abort）:
     - 確認ダイアログの取りやめは DB を参照せず、確認を閉じる応答のみ返す。
     - 公開欠席ボタンの初回押下は `ReadStore.LoadSessionView`（`readSem` 経由）を読み、**① 状態（`ASKING`）と期限（`now < deadline_at`）→ ② 保存済み `ask_message_id` が未確定（DB 上 `NULL`）なら投稿確定待ち拒否 → ③ 押下元メッセージ ID が `ask_message_id` と不一致なら古いボタン拒否**の順に検証して、通過時のみ本人だけの確認ダイアログを返す。
  5. 書込み系（公開時刻回答、欠席確定、募集キャンセル確定、週次停止確定。通信形式は [contracts.md](./contracts.md#custom_id-の形式) を参照）は `engine.Enqueue` へ非ブロッキング投入する（キュー容量 16、満杯なら混雑案内、停止中なら再起動案内）。
     - 公開時刻回答は Tx 内で「① 状態・期限 → ② `ask_message_id` 未確定（`NULL`）→ ③ `ask_message_id` 一致」の順に検証する。
     - ephemeral 確認ボタンの確定時は押下元メッセージ ID を `ask_message_id` と照合せず、操作別の条件を再検証する（欠席確定は対象 Session の `ASKING`・締切未満、募集キャンセル確定は対象 Session の進行中 2 状態・各期限未満、週次停止確定は現在週との一致・未生成・未停止）。
  6. 結果待機（`waitCommandReply`）は `replyCh`・`engine.Done()`・`InteractionWaitTimeout`（28 秒）で `select` し、`stopCh` では打ち切らない。`engine.Done()` が選ばれた場合も `replyCh` を非ブロッキングで再読取りし、ドレイン直前に commit 完了した結果を確実に回収する。タイムアウトや着手後の結果不明時は「処理結果を確認できませんでした。最新の表示を確認してください」を返す。
- **スラッシュコマンド（`/ask`, `/cancel`, `/cancel_week`, `/status`）**:
  1. 業務受付中（`phaseReady`）でなければ即座に `ReplyEphemeral`（試行予算 `2s`）で終了する。
  2. 受理時は即座に `DeferReplyEphemeral`（試行予算 `2s`）で初回応答を確保する。応答失敗時は業務処理を開始しない。
  3. 入口検証（`guild_id` → `channel_id` → 固定 4 名 → コマンド名、DB 参照 0）。不一致は `EditReply` で副作用なし拒否。
  4. `/status` と `/cancel` 確認ダイアログ生成は `ReadStore` を読み `EditReply`（`/status` には `engine.Health()` の連続失敗数・最終成功時刻も表示）。`/cancel_week` 確認ダイアログは現在 JST 週キーと新規 UUID の週次停止ボタン用 nonce で生成し `EditReply`。`/ask` は `engine.Enqueue` 経由で実行し `EditReply`。
- 各ハンドラ goroutine の最外周で `recover()` し、プロセスを継続する。

**初期応答の分離**: ボタンの `DeferUpdate` およびコマンドの `ReplyEphemeral` / `DeferReplyEphemeral` は業務処理に先立ち、専用 `rest.Rest`（`WithMaxRetries(0)` + `rest.WithCtx(ackCtx)`）で試行する。この経路に業務 DB・状態ロック・`engine` キュー・outbox REST・公開編集への依存を置かないことで、Neon コールドスタートや outbox 遅延が初回応答を塞がない構造としている。

### 単一書込みエンジン（`engine`）と次回起床タイマ

`engine` は単一 goroutine 上で動き、配送 1 件の設計予算を `Peek(2s) + REST(5s) + CompleteTx(10s) = 17s` とする。投入後 `18s`（`CommandEnqueueDeadline`）を超えて取り出したコマンドは副作用なく期限切れとし、投入済みコマンドの結果待ちは `28s`（`InteractionWaitTimeout`）で打ち切る。フェーズの合間で `stopCh` と `cmdCh` を再評価し、配送 1 件完了後も次行へ進む前にコマンドと停止通知を優先確認する（現行骨格の `runCycle` は `deliverHeadUnit` の直後に `NextWake` を呼んで次周へ戻るため、連続配送時の即座な次行処理と `NextWake` 前のコマンド確認は後続実装の受入条件とする）。

1. **`confirmPending`（送信成功済み未確定の保護）**: Discord REST が 200 と `message_id` を返した直後に `CompleteDelivery` の DB 書込みだけが一時失敗した場合、メモリ上に `pending`（`notificationID`, `sessionID`, `messageID`, `isInitialAsk`）を保持し、次周の最優先で DB 確定のみを再試行する。`DeliveryConfirmed` / `DeliveryAlreadyDeliveredSameMsg`（commit 応答喪失後に DB 上で自分の `message_id` が保存済みだった場合）/ `DeliveryAlreadyTerminal` なら `pending` をクリアする。DB 一時障害が続く間は `deliverHead` をスキップし、Discord への二重送信と追い越しを防ぐ。
2. **`drainCommand`（1 件ずつ）**: 待機中コマンドを 1 件取り出す。着手期限超過なら副作用なくタイムアウト応答を返し、期限内なら `now := clock().In(attendance.JST).Truncate(time.Microsecond)` の単一スナップショットで 1 Tx 実行する。状態変更の commit 後は（commit 結果不明エラー時を含め）**スケジューラの起床（`Wake()`）を先に要求してから**対象 Session を `renderer.MarkDirty` に加える（[contracts.md](./contracts.md#表示更新とメンション制御)。配送と編集の完了順は保証しない）。
3. **`processDue`**: 期日到達の `ASKING` 締切判定と `DECIDED` リマインド到達（`DECIDED → COMPLETED` + `HeldEvent` + 開始時刻未満ならリマインド `PENDING` 登録）を 1 Tx で実行し、変更 Session を `MarkDirty` する。
4. **`ensureWeeklyAsk`（+ 週 1 パージ）**: 金曜 `08:00 <= now < 21:30` の週次自動募集を評価する。金曜 `/ask` 先行や停止済みはエラーではなく `WeeklyAskOutcome` の値として返すため、不要なリトライで Neon を起こさない。`Created` 時は `MarkDirty` し、別単位の Tx で `PurgeHistory(..., 100)`（`LIMIT 100` バッチ）を 1 回実行する。
5. **`deliverHead`（1 単位: Peek + REST 1 試行 + 結果確定）**:
   - `pending != nil` または `stopCh` クローズ済み（ドレイン開始後）なら実行しない。
   - `PeekHeadPending`（`PeekTimeout = 2s`）で `family = 'attendance' AND status = 'PENDING'` の先頭 1 件（`ORDER BY created_at ASC, id ASC LIMIT 1`）を取得し即座に DB 接続を解放する。`next_attempt_at > now` なら送信せず次フェーズへ進み、**後続行を追い越さない**。
   - 配送直前の有効性チェック: `reminder` かつ `now >= start_at` なら送信せず `CancelExpiredNotification`（`status = 'CANCELLED'`, `cancel_reason = 'reminder_expired'`, `terminal_at = now`）で終端化する（[contracts.md](./contracts.md#出欠通知の軽量-outbox-と単一タイマ駆動)）。
   - 有効行は永続状態から `ui` で文面を構築し、通常 REST（`SendTimeout = 5s`, `WithMaxRetries(0)`, 配送 nonce（通知行 ID から算出）+ `EnforceNonce: true`）を 1 回実行する（DB Tx/ロック非保持）。
   - 成功時は `pending` をセットして即 `CompleteDelivery`（初回募集なら `sessions.ask_message_id` と同一 Tx）。確定成功で `pending` をクリアし、初回募集なら `MarkDirty`。0 行更新時でも投稿済みメッセージのボタン無効化は行わず、DB から `ask_message_id` を読み戻して一致確認＋古いボタン拒否で正規 1 通に収束させる。
   - 失敗時は、429 を除く恒久 4xx・payload 復号不能なら即 `FAILED`（`terminal_at = now`）、一時障害（429・5xx・通信・タイムアウト）なら初回送信を 1 回目として `attempt_count` が行の `max_attempts`（既定 10）に達した時点で `FAILED`、それ未満は `JitteredBackoff(5s, 5m, attempt, retryAfter)` で再試行時刻を進める。
6. **`scheduleNextWake`（空転防止・分割スリープ）**:
   - `NextWake` = `min(先頭 PENDING の next_attempt_at, 進行中 Session の deadline_at または reminder_at, 次回金曜 08:00 JST)`。
   - エラー時は基準 1 秒から ±20% ジッタ付き指数バックオフ（上限 5 分）で再試行する。現行骨格では正常終了でも `NextWake <= now` のとき一律 1 秒待つ実装としている。後続の配送本実装では、配送が進んで後続の配送可能行が残る場合の継続と、進捗ゼロ時の空転防止スリープを区別して扱う。
   - 長時間待機は `MaxSleep = 10m` で分割スリープし、早着時（`now.Before(wakeAt)`）は **DB へ一切接続せず**タイマを張り直す。
7. **ドレイン終了処理**: `stopCh` 受信後、実行中 1 単位を終えたら、`pending != nil` のとき残予算で 1 回だけ `CompleteDelivery` を試み（失敗時は `notification_id`・`message_id` を `WARN` 記録して次回起動時の再送へ委ねる）、さらに `cmdCh` に残る未着手コマンドすべてへ `restarting: true` を返してから `close(done)` する。

### 公開メッセージ再描画ライタ（`renderer`）

- `dirty` 集合と容量 1 の `notifyCh`、および再試行用タイマを持つ単一 goroutine（最外周で `recover()`）。4 名の同時押下を集約し、編集直前に `ReadStore.LoadSessionView` で最新永続状態を読んでから PATCH するため、古い編集による上書きが起きない。
- 通常時は対象 Session ごとの初回失敗時刻を保持し、一時エラー（429・5xx・通信）を初回失敗から最大 `RendererMaxRetrySpan`（10 分）まで再試行する。403・404 は再試行せずログのみ残す。停止（ドレイン）時は残存する `dirty` 集合を最大 1 周処理し、失敗分は再登録しない（確定済み DB 状態は戻さない）。
- 起動時に `LoadStartupRenderTargets` で「`ask_message_id != ""` を持つ最新 Session とその親 Session」の最大 2 件を `MarkDirty` し、commit 直後かつ終端編集前のクラッシュや金曜順延直後のクラッシュからもボタン無効化・フッター表示を自己修復する（現行骨格では `LoadStartupRenderTargets` の取得失敗を読み捨てているため、起動時の一時障害に対する再取得は後続実装の受入条件とする）。

### デッドロック不在の論証

待ちが起きる資源は `cmdCh`・`engine`・`readSem`・DB プール・Discord REST の 5 つであり、以下の性質から循環待ちが成立しない。
1. `router → engine`（`Enqueue`）、`engine → router`（容量 1 `replyCh`）、`engine → renderer`（`MarkDirty`）、`Wake()` はすべて非ブロッキング送信である。
2. `engine` は DB 接続を最大 1 本使い、`readSem`（上限 2）が `/status`・確認プレビュー・`renderer` の同時読取りを制限するため、`DBMaxOpenConns = 4` のうち書込み枠が常に残る。
3. すべての DB・Discord 呼出しに有限の `context.WithTimeout` を課し、ドレイン時も `ShutdownGrace` / `ShutdownCancelWait` / `GatewayCloseTimeout` / `ShutdownDBClose` で強制収束する。

---

## 4. データアクセス・トランザクション境界・Neon 対策

### 接続設定と Neon Scale to Zero / Transaction Pooler 対策

`internal/postgres.Open` は `pgx.ParseConfig(dsn)` の後に以下をコード側で強制上書きし、`stdlib.OpenDB(*cfg)` で `*sql.DB` を開く（グローバル登録不要、DSN の記述に依存しない）。

- `cfg.DefaultQueryExecMode = pgx.QueryExecModeExec`（無名 Parse/Bind によるパラメータ分離。名前付き prepared statement を作らない）
- `cfg.StatementCacheCapacity = 0`、`cfg.DescriptionCacheCapacity = 0`
- `cfg.ConnectTimeout = 5s`
- `SetMaxOpenConns(4)`, `SetMaxIdleConns(2)`, `SetConnMaxIdleTime(30s)`（`ConnMaxLifetime` は未設定）

アイドル接続の有効期間は 30 秒とし、期限を過ぎた接続は `database/sql` のプールが順次閉じる。仕事のない間は Bot から定期クエリやバックグラウンド `Ping` を発行せず、Neon Scale to Zero を阻害しない（`pgx/v5/stdlib` の liveness ping は 1 秒超アイドルだった接続を次回クエリで再利用する瞬間のみ発火する）。なお `SetConnMaxIdleTime(d <= 0)` は無期限維持になるため、`config.Tuning.Validate()` で `DBConnMaxIdle > 0` を必須検証する。

### トランザクション境界・型規約・出欠専用 outbox

- **トランザクション設定**: `inTx` は `sql.LevelReadCommitted` を明示し、先頭 1 文でトランザクションローカルのタイムアウトを設定する（`momo-result` を待たせない保護＋PgBouncer 互換）：
  ```sql
  SELECT set_config('statement_timeout', '4000', true),
         set_config('lock_timeout', '3000', true),
         set_config('idle_in_transaction_session_timeout', '10000', true)
  ```
- **読取りスナップショット**: `LoadStatusSnapshot` と `LoadSessionView` は 1 文 SQL または `sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}` で一貫したスナップショットを読む。
- **排他と行ロック順**: 更新対象行は `SELECT ... FOR UPDATE` 後に期待状態・期限条件付き `UPDATE` を行う。複数テーブルを触る行ロック順は **`weekly_ask_schedules` → `sessions` → `discord_notifications`** に統一する。`pg_advisory_xact_lock`, `source_interaction_id`, `sessions.revision`, `sessions.request_id` は使用しない。
- **時刻・日付・週キー・JSONB の型規約**:
  - 瞬間時刻は Go の単一スナップショット `now` を `$n::timestamptz` で渡し、SQL の `now()` 等は禁止する。
  - 開催候補日（`date` 列）は検証済み `YYYY-MM-DD` 値型 `attendance.Date` を書込み時は `$n::date`、**読取り時は `candidate_date::text` → `attendance.ParseDate`** とし、DB セッションの TimeZone に完全非依存にする。
  - ISO 週キー（`attendance.WeekKey`）は符号なし ASCII 数字 4 桁の ISO 週年と 2 桁の週番号（`YYYY-Www`）で、その ISO 週年に実在する週のみを受理する。
  - `jsonb` 引数は `QueryExecModeExec` で `[]byte` が `bytea` として送られるのを防ぐため、**`string` + `$n::jsonb`** で渡す。
- **出欠専用 outbox**:
  - `discord_notifications` の SQL は `internal/postgres/outbox.go`（および起動時切替チェックの `schema.go`）に限定し、全 SQL に `family = 'attendance'` を固定する。
  - 通知 `id` は単調増加テキスト主キー（`att_<19桁us>_<3桁seq>_<8桁hex>`）、`payload` は表示名や描画済み文面を含まない最小 JSON（`attendance.NoticePayload`）、`payload_hash` は直列化バイト列の 64 桁小文字 SHA-256、配送 nonce は `attendance.DiscordNonce(id)`（`sha256(id)` 先頭 25 桁 hex）。
  - Session 単位の通知取消は `attendance.SessionNoticeKinds()` から生成した既知 `dedupe_key` 配列の完全一致（`= ANY($1::text[])`）で行う。
  - `internal/postgres/sql_guard_test.go` は `internal/postgres` 直下の非テスト Go ファイルから `SELECT` / `INSERT` / `UPDATE` / `DELETE` を含む SQL 文字列リテラルを抽出し、`discord_notifications` への `'attendance'` の記載漏れ、RE2 互換の文頭非 LOCAL `SET`（`(?i)(^|;)\s*SET\s+(\w+)` で第 2 捕捉が `LOCAL` 以外なら違反）、および `LISTEN` / `NOTIFY` / `PREPARE` / `pg_advisory` / `now(` / `CURRENT_DATE` / `CURRENT_TIMESTAMP` / `LOCALTIMESTAMP` / `clock_timestamp` / `transaction_timestamp` / `date_trunc` を検出する。`result` 行を読み書きしない最終保証は実 PostgreSQL 統合テストの受入条件とする。

### 起動時スキーマ検証（部分集合チェック + 暫定切替残存チェック）

- 対象は 7 テーブル（`members`, `sessions`, `weekly_ask_schedules`, `responses`, `held_events`, `held_event_participants`, `discord_notifications`）および旧子行整理用の `discord_notification_parts`。`momo-result` 専用テーブルや migration 履歴テーブルは検査しない。
- **現行骨格と完成時の範囲**: 現行の `VerifySchema` は 7 テーブル＋`discord_notification_parts` の存在、および旧版固有の残存状態（`sessions` の `POSTPONE_VOTING` / `CANCELLED`、`discord_notifications` の `family = 'attendance' AND status = 'IN_FLIGHT'`）を検査して不一致時に終了コード 4 を返す。`momo-db` の加法的変更を許容しつつ、必須列の存在・型系統・NULL 互換性・INSERT 先テーブルの未知列の NULL/DEFAULT 性・依存する一意インデックスの存在を照合し、不一致時に終了コード 4 とすることは後続実装の受入条件とする（CHECK 制約の列挙値適合は実 PostgreSQL 統合テストで検証する）。
- **切替残存チェックの位置づけ**: 毎起動時の自動検査が検出するのは旧版固有の残存状態（`POSTPONE_VOTING`・`CANCELLED`・`IN_FLIGHT`）のみである。初回切替および切戻しでは、Bot を停止したうえで、新版でも有効な `ASKING`・`DECIDED`・`PENDING`・未整理 `FAILED` を含む全状態の 0 件確認を [operations.md](./operations.md#旧-summit-からの切替) に従って別途行う。この暫定チェックは同節の削除と同時に撤去する。

---

## 5. 起動・障害復旧・グレースフルシャットダウン

### 起動シーケンスと `main` / `bot.Run` の役割分担

前提検査と起動時バックオフ再試行は `main.go` に集約し、Gateway 接続前の致命エラーを確実に非 0 終了させる（手順 4 以降の業務処理本体は完成時の動作）。

| 順 | 担当 | 処理 | 失敗時の扱い |
|---|---|---|---|
| 1 | `main` | stdout JSON `log/slog`（`slog.SetDefault`）と `signal.NotifyContext(SIGTERM, SIGINT)` を初期化 | — |
| 2 | `main` | `config.Load(os.LookupEnv)`（必須 3 変数・TOML・`DefaultTuning().Validate()`）。Go ランタイムのメモリ上限が無制限相当（`debug.SetMemoryLimit(-1) == math.MaxInt64`）なら `192 MiB` のソフト上限を適用。`FLY_MACHINE_ID` / `FLY_IMAGE_REF` を 1 行記録 | **終了コード 3** |
| 3 | `main` | `postgres.Open` + `VerifySchema`（スキーマ検証＋暫定切替残存チェック） | `postgres.ErrPrecondition`（不一致・残存・SQLSTATE `28P01`/`28000`/`3D000`/`42501`）は **終了コード 4**。一時障害は基準 1〜60s ジッタ付きバックオフで再試行（signal 受信時は **終了コード 0**） |
| 4 | `main` | `RecoverStartup`（完成時: 固定 4 名の `members` 非破壊同期 + `created_at >= now - 24h` の未整理 `FAILED` 復帰） | 一時障害は再試行（signal で **終了コード 0**） |
| 5 | `main` | Discord 事前確認: `Preflight`（`GetGatewayBot` + `GetCurrentApplication`）。`SessionStartRemaining <= 5` なら `ResetAfter` までプロセス内待機（signal で終了 0）。続けて初回 `SyncCommands` を **Gateway 接続前に** 試行 | 事前確認は 401 で **終了コード 5**。コマンド同期は 401・403・404 で **Gateway 未接続のまま終了コード 5**。事前確認の一時障害は再試行。コマンド同期が一時障害なら `CommandSyncPending=true` で手順 6 へ進みバックグラウンド再試行 |
| 6 | `bot.Run` | `phaseStarting` のまま `LoadStartupRenderTargets` を投入し、**`renderer` と `engine` を Gateway より先に開始**（完成時: 期限超過の締切判定・配送を即稼働） | ループ内バックオフ再試行 |
| 7 | `bot.Run` | 専用 goroutine で `OpenGateway` を 1 回呼出（`IntentGuilds` のみ、SDK 内蔵 1〜60s 再接続、`IdentifyRateLimiter`、`WithCloseHandler`）。必要時のみ非ブロッキング `SyncCommands` 再試行も開始 | 初回 `Open` 戻り値または `WithCloseHandler` で再接続不可 close code（4004, 4010〜4014；`discord.ErrGatewayAlreadyConnected` は除外）を検知、またはバックグラウンドのコマンド同期が 401・403・404 を返した場合は **ドレイン経路を通って終了コード 5** |
| 8 | `bot.Run` | 初回 `processDue` + `ensureWeeklyAsk` 完了で業務受付中（**`phaseReady`**）へ遷移（コマンド同期の一時障害や outbox バックオフ消化は待たない） | — |
| 9 | `bot.Run` | signal または致命エラー待機 → 27 秒の設計予算でドレイン | — |

### 終了コード規約

| コード | 意味 |
|---|---|
| `0` | `SIGTERM` / `SIGINT` による正常停止（起動中バックオフの signal 中断およびドレイン完了後） |
| `1` | 想定外の内部終了（signal 未受信で `Run` が `nil` を返した場合を含む） |
| `2` | Go ランタイム panic |
| `3` | 設定不備（必須 3 環境変数・TOML） |
| `4` | DB 前提不一致（スキーマ不一致・暫定切替残存・列挙 SQLSTATE `28P01`/`28000`/`3D000`/`42501`） |
| `5` | Discord 前提不一致（事前確認 401 / コマンド同期 401・403・404 / Gateway 再接続不可 close code） |

Gateway 接続後の通常運用における一時障害および通常配送の 4xx（429 除く）ではプロセスを終了せず、一時障害はプロセス内バックオフ、通常配送の 4xx は当該通知行の `FAILED` 化で継続する（[infrastructure.md](./infrastructure.md#停止と再起動)）。

### グレースフルシャットダウン（27 秒の設計予算 / `kill_timeout = 30s` 目安）

`signalCtx`（受付・タイマ停止用）と `workCtx`（`context.WithoutCancel(signalCtx)` から派生した処理中完了用）を分離する。Fly の `kill_timeout = 30s` は目安であり猶予が保証されない前提で（[infrastructure.md](./infrastructure.md#停止と再起動)）、27 秒の設計予算を配分する。

| 経過 | 動作 |
|---|---|
| `0s` | `phase = phaseDraining`、`StopIdentify`（待機中 `IdentifyRateLimiter.Wait` を即時エラー解除）、`stopCh` クローズ。新規 Interaction は ack＋「再起動中」応答のみ。`engine` は新規配送を開始せず、実行中 1 単位完了後に `pending` 1 回確定試行と残存 `cmdCh` の返却を行い `engine.Done()` を閉じる。`renderer` は残存 dirty を最大 1 周処理して終了する。 |
| `0〜18s` | `engine`・`renderer`・実行中ハンドラ（`handlerWG`）の完了を待つ（`ShutdownGrace = 18s`）。 |
| `18〜21s` | 残存処理があれば `workCtx` をキャンセルし、最大 3 秒待つ（`ShutdownCancelWait = 3s`）。 |
| `21〜24s` | `CloseGateway` を別 goroutine 経由・上限 3 秒（`ShutdownGatewayClose = 3s`）で打ち切り、進行中の WebSocket dial が予算を食い潰すのを防ぐ（進行中 Resume dial は直後のプロセス終了で回収）。 |
| `24〜27s` | `Store.Close()` を上限 3 秒（`ShutdownDBClose = 3s`）で閉じた後に `shutdown complete` を記録し、signal 経路なら exit 0、致命エラー経路なら該当非 0 コードを返す。 |
| `27〜30s` | Fly 強制終了（`SIGKILL`）目安までの安全マージン 3 秒。 |

---

## 6. 設定分離・性能/リソースチューニング・Fly.io 構成

### 4 層の分離

| 層 | 内容 | 配置場所 | 運用・検証ルール |
|---|---|---|---|
| **1. 機密情報** | `DISCORD_TOKEN`, `DATABASE_URL` | Fly secrets | 必須。`config.Secret` 型でラップし、`String` / `GoString` / `LogValue` は常に `[REDACTED]` |
| **2. 環境固有の構造化設定** | `SUMMIT_CONFIG_TOML`（`guild_id`, `channel_id`, 固定 4 名の `user_id`・`display_name`） | Fly secret（実 ID・表示名を非公開保持） | 必須。`go-toml/v2` の `DisallowUnknownFields()`。固定 4 名・重複不可・Snowflake 17〜20 桁 ASCII 数字・`display_name` 1〜32 Unicode 文字 |
| **3. 性能・リソースチューニング** | Go 標準 `GOMEMLIMIT`（任意）＋コード内 `config.Tuning` 構造体 | `internal/config/tuning.go`（必要時のみ Fly 側 `GOMEMLIMIT`） | アプリ独自環境変数は増やさず [infrastructure.md](./infrastructure.md#設定の入力) の 3 変数契約を厳守。Go ランタイムのメモリ上限が無制限相当なら `192 MiB` のソフト上限を適用し、有限値が設定済みならその値を使う |
| **4. 業務仕様定数** | JST、金曜 08:00、締切 21:30、4 時刻枠、15 分前、10 分省略境界、固定 4 名、順延 1 回、試行上限 10 回、30 日パージ、24 時間回復窓 | `internal/attendance` | 設定化しない |

### `config.Tuning` の既定値と検証済み不等式（`Tuning.Validate()`）

| 項目 | 既定値 | 検証される不変条件・根拠 |
|---|---|---|
| `MemoryLimitBytes` | `192 MiB` | `> 0`。256 MB VM で OS/スタック/TLS 用の余白を確保するソフト上限既定値 |
| `DBMaxOpenConns` / `DBMaxIdleConns` / `DBConnMaxIdle` | `4` / `2` / `30s` | `DBConnMaxIdle > 0` 必須（0 以下だと無期限維持になる）。`DBReadConcurrency (2) < DBMaxOpenConns (4)` |
| `DBConnectTimeout` / `DBStatementTimeout` / `DBLockTimeout` / `DBTxTimeout` | `5s` / `4s` / `3s` / `10s` | `DBConnectTimeout + DBStatementTimeout <= DBTxTimeout`、`DBLockTimeout <= DBStatementTimeout` |
| `DBPeekTimeout` / `DiscordAckTimeout` / `DiscordSendTimeout` | `2s` / `2s` / `5s` | `DiscordAckTimeout < 3s` |
| `CommandQueueCap` / `CommandEnqueueDeadline` / `InteractionWaitTimeout` | `16` / `18s` / `28s` | `CommandEnqueueDeadline >= Peek(2s) + Send(5s) + Tx(10s) = 17s`、`InteractionWaitTimeout >= Enqueue(18s) + Tx(10s) = 28s` |
| `ShutdownGrace` / `CancelWait` / `GatewayClose` / `DBClose` | `18s` / `3s` / `3s` / `3s` | `ShutdownGrace >= 17s`、合計 `27s < 30s`（`FlyKillTimeout`） |
| `IdentifyMinInterval` / `IdentifyMaxPer24h` / `SessionStartMinRemain` | `120s` / `500` / `5` | `IdentifyMaxPer24h < 1000`（Discord 24h 上限の半数） |
| `RendererMaxRetrySpan` / `MaxSleep` / `PurgeBatchLimit` | `10m` / `10m` / `100` | 終端再描画の再試行上限、DB 非接続スリープ上限、初回パージの `statement_timeout` 回避 |

### 設定エラーの秘匿設計

`config.Error` は定義済み `Field`・1 始まり `Line`・定義済み `Reason` の組（`[]Problem`）のみを保持し、`Unwrap()` や元エラー参照を持たない。`go-toml/v2` のエラー判定では `errors.AsType[*toml.StrictMissingError]` を `*toml.DecodeError` より先に判定し、`Position()` から行番号のみを取り出して未知キーは `Field: ""` + `Reason: "unknown_key"` へ変換する。未知キー名・入力値・パーサ診断文・DSN 解析エラー文面は一切出力しない。

---

## 7. 採用ライブラリと固定バージョン・外部境界・可観測性・テスト戦略

### 採用ライブラリと固定バージョン

| 用途 | 採用モジュール（[go.mod](../go.mod)） | 選定根拠と運用上の固定設定 |
|---|---|---|
| 設定 TOML | `github.com/pelletier/go-toml/v2 v2.4.3` | 推移依存 0。[infrastructure.md](./infrastructure.md#設定の入力) と [.golangci.yml](../.golangci.yml) の `musttag` 準拠。`DisallowUnknownFields()` と `Position()` で秘匿要件を満たす。 |
| PostgreSQL | `github.com/jackc/pgx/v5 v5.13.0`（`stdlib`） | `database/sql` と統合でき `sqlclosecheck` / `rowserrcheck` がそのまま効く。`stdlib.OpenDB` + `QueryExecModeExec` + キャッシュ 0 で PgBouncer と Scale to Zero の双方に適合。 |
| Discord | `github.com/disgoorg/disgo v0.20.0`（`gateway`・`rest` と `discord` のデータ型） | `rest.WithCtx` が rate limiter 待機にも効き、`WithMaxRetries(0)` + 独立 `http.Client` で 2 秒 ack と 5 秒通常 REST を分離できる。`MessageCreate.Nonce` + `EnforceNonce` を型付きで持ち、音声系 `godave` や `x/crypto` をリンクしない。 |
| UUID | `github.com/google/uuid v1.6.0` | 推移依存 0。新規レコードの `id` / `legacy_id` 用 `uuid.NewRandom()` と、`custom_id` の canonical 検証（`err == nil && u.String() == raw`）に使用。 |

その他（`log/slog`, `time.FixedZone`, `time.Timer`, `math/rand/v2`, `crypto/sha256`, `net/http`, `testing/synctest`）はすべて Go 1.27.4 標準ライブラリで完結させる。脆弱性の受入基準は CI の最終 image 検査（リリース時は修正版のある HIGH・CRITICAL 0 件、[operations.md](./operations.md#ブランチとリリース候補)）および稼働イメージの週次再検査（未修正版を含む HIGH・CRITICAL 0 件、[operations.md](./operations.md#稼働イメージの再検査)）に従う。

### `internal/discord` の境界安全性

- **独立 REST**: ack 用（`Timeout=2s`）と通常用（`Timeout=5s`）の 2 つの `rest.Rest` を独立した `http.Client`（`CheckRedirect: http.ErrUseLastResponse`）で生成し、双方に `rest.WithRateLimiterConfigOpts(rest.WithMaxRetries(0))` と `rest.WithDefaultAllowedMentions(denyAll)` を設定する。
- **全 5 経路での `AllowedMentions` 明示**: `disgo` の既定メンションは編集時に `Content != nil` が条件になるため、既定値は保険にとどめ、送信・編集・応答・応答編集・follow-up の全 5 経路（現行は送信・編集を実装済み、応答系 3 経路は後続実装）で明示的に `buildAllowedMentions`（非 nil 空 slice `Parse: []AllowedMentionType{}`、固定 4 名外 ID 拒否）を渡す。
- **SDK ログ秘匿（`sdklog.go`）**: `disgo` の REST ロガーはエラー時でも `body` や `endpoint`（Interaction token 含有）や `*url.Error` を属性に出し得るため、`allowlistHandler` で `component`/`shard_id`/`op`/`code`/`status`/`reconnect` 以外の属性（`err`/`body`/`endpoint`/`url` 等）をすべて落とし、WARN 以上のみ通過させる。

### 構造化ログと可観測性（`log/slog`）

- stdout への単一 `slog.NewJSONHandler` と `slog.SetDefault` のみを使用し、`sloglint`（静的メッセージ、`snake_case` キー、`*Context` メソッド）を遵守する。
- メンバー識別には設定順の `member_no`（0〜3）のみを出力し、Discord user ID・表示名・token・DSN・Interaction token・`payload`・生ドライバーエラーは一切出さない。
- `runtime.MemStats` や `sql.DBStats`、`engine.Health()` の連続失敗数は起動時・状態遷移時・障害時・`/status` 応答時にのみ観測し、監視目的で DB を起こさない。

### テスト戦略と CI 検証

| テスト層 | 現行（実装済み） | 後続実装での追加予定 |
|---|---|---|
| **常時ユニットテスト**（`go test -vet=all ./...`、DB・Discord・`private/` 不要） | `attendance`（`ParseDate`, `WeekKey` ISO 週年境界・符号付き数字拒否, `DeadlineOf`/`ReminderOf`/`NextFridayAsk`, `NoticePayload`/`DiscordNonce`/`SessionNoticeKinds`）、`config`（`config.example.toml`, 目印文字列秘匿, `Tuning.Validate`）、`ui`（4 形式 `custom_id`, 4 コマンド定義）、`discord`（`AllowedMentions` JSON `"parse":[]`・名簿外拒否, `sdklog`・`Interaction.LogValue` 秘匿, `IdentifyRateLimiter` Close 解除, `IsFatalGatewayClose`）、`postgres`（`go/ast` SQL 静的検査, `classifyError` 秘匿）、`bot`（`JitteredBackoff`, `waitCommandReply` の `replyCh` 回収） | `attendance` 業務判定の表形式網羅、`ui` 文面期待値とファズ、`discord` 模擬 `RoundTripper` による全 5 経路送信 JSON・429/502 単発送信、`bot` `testing/synctest` シナリオ（ack 先行・1 単位優先・`pendingConfirmation` 非再送・追い越し禁止・空転防止・初回 `Open`/切断の終了 5・27 秒ドレイン） |
| **実 PostgreSQL 統合テスト** | 未作成（通常テストは DB なしで完走する） | `internal/postgres/testdata/schema.sql`（`momo-db` `0106` 公開 DDL スナップショット、架空データのみ）と CI 専用 PostgreSQL service ジョブ（`SUMMIT_TEST_DATABASE_URL` + `SUMMIT_REQUIRE_DB_TESTS=1` で skip を失敗扱い）。スキーマ詳細検証、Session 終了理由の `sessions.cancel_reason` CHECK および通知取消理由 3 種（`session_closed` / `session_cancelled` / `reminder_expired`）の `discord_notifications.cancel_reason` CHECK 適合、UTC 以外のセッション TimeZone での日付往復、全原子性境界、`family = 'result'` 非汚染、疑似 2 プロセス競合 |
| **静的検査・ビルド・脆弱性検査** | CI `Verify`（[development.md](./development.md)）: `go mod tidy -diff`、`go test -vet=all ./...`、`go fix -diff ./...`、`go mod tidy -C tools -diff`、`golangci-lint run`（Linux `CGO_ENABLED=0`）。最終 image の Trivy 検査は `develop` 向け通常 PR ではビルド・依存・CI 変更時、release PR と `main` では毎回実行（[operations.md](./operations.md#ブランチとリリース候補)） | 禁止 import および `Prepare` / `PrepareContext` に対する `depguard`/`forbidigo` の違反検出確認、PostgreSQL 統合テストジョブ・race 検査ジョブの追加、256 MB コンテナ相当での実測検証 |

---

## 8. 主なトレードオフと却下した代替案

| 採用しなかった案 | 採用しなかった理由 |
|---|---|
| `internal/service` 層 + 汎用 `Tx` interface + `txAdapter` | 実装が PostgreSQL 1 つだけの規模で 20 メソッド前後の `Tx` interface と中継層を作ると、行ロック順と条件付き UPDATE の不変条件が 2 層へ分断される。`attendance`（純粋判定）+ `postgres`（ユースケース単位 Tx）+ `bot`（小さな ports interface）の 6 パッケージのほうが深く明快。 |
| outbox 配送の別 goroutine 並列化 | 単一プロセス内で `/cancel` と送信開始が競合し、claim/lease 状態が必要になる。単一書込みエンジンが 1 単位ずつ所有し ack と読取りを独立させるほうが、契約に忠実で競合がない。 |
| 任意チューニング用環境変数の追加 | [infrastructure.md](./infrastructure.md#設定の入力) の 3 環境変数契約と矛盾し、タイムアウト間の不変条件を壊す誤設定面を増やす。`config.Tuning.Validate()` で整合性を強制し、メモリ上限のみ Go 標準 `GOMEMLIMIT` を併用する。 |
| `pgxpool` 直接利用 / ORM / `sqlc` | SQL 約 25〜30 文かつスキーマ正本は別リポジトリ（`momo-db`）。`database/sql` + `pgx/v5/stdlib` なら既存の `sqlclosecheck` / `rowserrcheck` と自然に合致し、生成ツールやスキーマ二重管理を避けられる。 |
| `time/tzdata` 埋め込み + `time.LoadLocation` | 業務時刻は DST 対象外の JST 固定（[contracts.md](./contracts.md#時刻)）。`time.FixedZone("Asia/Tokyo", 9*60*60)` は約 450 KB のバイナリ増加と `LoadLocation` 失敗経路を省ける。 |
| 公開 HTTP healthcheck / pprof / 外部 cron | [infrastructure.md](./infrastructure.md#構成) の非公開・単一プロセス前提に反する。 |
