# アーキテクチャ設計

`momo-summit`（Go 版）のパッケージ構成、依存境界、並行制御、永続化境界、ライフサイクル、設定・チューニング方針、および主要な設計判断の根拠をまとめる。

## この文書の範囲と更新方針

- **本書が正本とするもの**: 設計原則、パッケージ責務と依存グラフ（DAG）、並行制御・障害復旧・シャットダウンの構造、共有 DB / Discord 境界の不変条件、設定分離とチューニングの制約条件、採用ライブラリの選定根拠と却下した代替案。
- **他の正本へ委ねるもの**:
  - 業務仕様: [requirements.md](./requirements.md) / 外部契約: [contracts.md](./contracts.md) / 基盤条件: [infrastructure.md](./infrastructure.md) / 開発手順: [development.md](./development.md) / 運用手順: [operations.md](./operations.md)
  - 現行の実装・関数構成: [main.go](../main.go) および `internal/` のソースコード
  - チューニング既定値: [internal/config/tuning.go](../internal/config/tuning.go)
  - 依存ライブラリの版: [go.mod](../go.mod) / 静的検査規則: [.golangci.yml](../.golangci.yml)
- **更新する契機**: パッケージの追加・統合や依存方向の変更、並行モデル・ライフサイクル・エラー分類の変更、採用ライブラリの入替え、チューニング制約やトレードオフ判断の見直し時に更新する。パッケージ内のファイル分割、既定値の微調整、パッチ版更新では原則更新しない。

---

## 1. 設計原則と品質特性

### 設計原則

1. **正本は PostgreSQL、プロセスは揮発的実行機とする。** 永続化済みの募集と未完了通知は DB から再開する。プロセス内メモリに持つのは次回起床時刻、再描画待ちの Session 集合、受付中コマンドキュー、および送信成功済み未確定 1 件の保護情報に限る。未着手コマンドは停止時に失われ得て、Discord 送信結果の永続化前に停止した場合は重複投稿を許容する（[contracts.md](./contracts.md#出欠通知の軽量-outbox-と単一タイマ駆動)）。
2. **純粋なコアと深いモジュールで複雑さを閉じ込める。** 業務ルール（`internal/attendance`）と文面・`custom_id` 生成解析（`internal/ui`）を外部 I/O なしの純粋関数に置き、PostgreSQL トランザクション境界（`internal/postgres`）と Discord 境界（`internal/discord`）をそれぞれ 1 つの深いモジュールに集約する。テーブル単位の薄いラッパーや不要な中継層は作らない。
3. **不変条件は境界設計と静的検査で守る。** トランザクション内の Discord I/O 禁止、出欠専用 outbox の `family = 'attendance'` 隔離、メンション自動パース無効と許可リスト限定、および秘匿情報の非出力は、呼び出し規約ではなくパッケージ境界・型・静的検査で構造的に防ぐ。
4. **業務上の拒否・スキップは列挙型の値で返し、`error` は基盤異常に限る。** 期限切れ・古いボタン・金曜自動募集のスキップなどを列挙型（`exhaustive` で網羅検証）として扱い、正常な業務拒否が障害リトライや不要な DB アクセスを引き起こさないようにする。
5. **単一プロセス直列化と DB 防衛の二層で整合性を守る。** 通常時は単一書込みエンジンが状態変更と outbox 配送を直列に実行し、誤って 2 プロセスが起動しても DB の一意制約・短い行ロック・期待状態付き条件付き `UPDATE` でデータ破壊を防ぐ。

### ISO/IEC 25010:2023 品質特性との対応

| 品質特性 | 本アーキテクチャでの担保方法 |
|---|---|
| **機能適合性** | `internal/attendance` の純粋関数と単一スナップショット時刻により、締切・順延・リマインド省略・キャンセルの境界判定を外部 I/O なしで検証可能にする。 |
| **性能効率性** | Discord 初期応答（ack）を専用 REST 経路で業務 DB・キュー・outbox から切り離す。待機中は次回起床用タイマ 1 本のみで定期クエリを発行せず、256 MB Machine と Neon Scale to Zero に適合させる。 |
| **互換性** | `momo-db` 共有 DB の出欠通知を `family = 'attendance'` に隔離し、PgBouncer Transaction Pooler 互換の実行モードを使う。共有 DDL での Bot の読み書きは CI、対象 DB の migration 適用状況は配備時に確認する。 |
| **インタラクション能力** | 公開メッセージ再描画と不可逆操作の確認ダイアログを分離し、業務受付前・停止中・権限外・期限切れ・着手後の結果不明を適切な ephemeral 応答へ振り分ける。 |
| **信頼性** | 強制終了後も DB から完全再開し、起動時に最新募集と親 Session の再描画を修復する。一時障害はプロセス内バックオフで継続し、signal 時は有限予算でドレイン、Gateway 恒久切断時はゾンビ化せず終了する。 |
| **セキュリティ** | 入口検証通過前の DB アクセスを 0 とし、メンション許可リスト・`Secret` 型・元エラー非保持の境界エラー型・SDK ログの属性許可リストで秘匿情報流出を遮断する。 |
| **保守性** | 内部 6 パッケージ間の依存を最長 2 辺の非循環 DAG に保ち、[.golangci.yml](../.golangci.yml) とガードレールテストで境界逸脱を検出する。`private/` なしでビルドと通常テストが完結する。 |
| **柔軟性** | `CGO_ENABLED=0` の静的単一バイナリ（tzdata 非依存）と 4 層の設定分離により環境差を吸収する。将来の 6PN 受信や Webhook 追加時は新アダプタ追加でコア無改修とする。 |
| **安全性** | 設定不備・DB 前提不一致・Discord 事前確認/コマンド同期の前提不一致は Gateway 接続前に非 0 終了し、`IdentifyRateLimiter` と `SessionStartLimit` 保護で接続上限を守る。ack 失敗時は業務書込みを行わない。 |

---

## 2. パッケージ構成と依存境界

配備対象は単一バイナリであり専用 CLI も持たないため（[contracts.md](./contracts.md#スラッシュコマンド同期)）、実行入口はルート [main.go](../main.go)、実装は `internal/` 配下の 6 パッケージとする。SQL を `internal/postgres` の Go 文字列定数に置き、テスト用の schema を複製せず `momo-db` から取得することで、既存の [Dockerfile](../Dockerfile)・[.dockerignore](../.dockerignore)・[fly.toml](../fly.toml) を変更せず維持できる。

| パッケージ | 責務（1 文） | 内部 import | 直接外部依存 |
|---|---|---|---|
| `main` | 設定検証・起動前前提チェック/回復・各 `Options` の組立・signal と終了コードを司る | 全 6 パッケージ | なし |
| `internal/config` | 必須 3 環境変数・TOML・`Tuning` 不変条件を検証し、秘匿済み設定またはエラーを返す | なし | `go-toml/v2` |
| `internal/attendance` | 出欠の業務型・JST 日時・`Date`・`WeekKey`・判定・通知モデルを標準ライブラリだけで表現する | なし | なし（stdlib のみ） |
| `internal/postgres` | 共有 DB の起動時復旧・ユースケース単位 Tx・出欠専用 outbox の全 SQL を閉じ込める | `attendance` | `pgx/v5`, `google/uuid` |
| `internal/discord` | `disgo` の `gateway`・`rest`・`discord` データ型を包み、独立 ack・安全なメンション・Gateway 終了分類・秘匿ログ/エラーを保証する | なし | `disgo`, `snowflake/v2`, `gorilla/websocket` |
| `internal/ui` | 永続状態から Discord 文面・ボタン・コマンドを構築し、`custom_id` を厳密解析する | `attendance`, `discord` | `google/uuid` |
| `internal/bot` | 稼働中の Interaction 受付・単一書込みループ・再描画・コマンド同期補完・ドレインを駆動する | `attendance`, `ui`, `discord` | なし |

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

### 境界ルールと静的強制

- **呼び出し側定義のインターフェース**: `internal/bot` が必要最小限の `EngineStore`・`ReadStore`・`DiscordClient` を定義し、`*postgres.Store` と `*discord.Client` がアダプタなしで暗黙的に満たす。
- **設定の非伝播**: `postgres.Options`・`discord.Options`・`bot.Options` を各パッケージが独立に定義し、`main` が `config.Config` / `config.Tuning` から詰め替えることで `internal/config` への依存拡散を防ぐ。
- **静的検査による保護（[.golangci.yml](../.golangci.yml)）**:
  - `depguard` で上図の禁止 import（`attendance` の外部/内部 import 禁止、`postgres` から `discord`/`ui`/`bot`/`config` 禁止、`bot` から `postgres`/`config` 禁止等）を検査する。
  - `forbidigo` で `sql.(DB|Tx|Conn).Prepare(Context)`、`time.Local`、`time.LoadLocation`、および純粋層（`attendance`/`ui`/`postgres`）での `time.Now` を禁止する。
- **テスト支援パッケージ**: 統合テスト用の一時 DB を用意する `internal/postgres/pgtest` は上表の 6 パッケージに数えず、`_test.go` からだけ import する（`depguard` で検査）。

---

## 3. 並行制御・直列化・イベントループ

### goroutine の役割分担

- **Gateway 読取り（`disgo` 内部）**: 低水準 `disgo/gateway` の callback は読取りループ上で同期実行されるため、受信時刻のみ記録して即座に短命ハンドラ goroutine へ移譲し、WebSocket 読取りと heartbeat をブロックしない。
- **`engine`（常駐 1 本）**: すべての状態書込み Tx、業務の次回起床用 `time.Timer` 1 本、および outbox 1 試行の REST 送信を直列所有する。
- **`renderer`（常駐 1 本）**: 公開募集メッセージの再描画（PATCH）と再描画リトライ用タイマを直列所有する。
- **一時・起動用 goroutine**: Gateway 接続用（`OpenGateway` を 1 回呼ぶ専用 goroutine）と、初回コマンド同期が一時失敗したときのみ成功まで再試行する補完 goroutine。
- `containedctx` 規約に従い、`context.Context` は構造体やキュー要素に持たせず、停止は `stopCh`、完了待機は `Done()` チャネル、コマンド期限は `deadline time.Time` で表す。

### Interaction 受付と初期応答（ack）の分離

受付順と検証順の契約は [contracts.md](./contracts.md#interaction-の受付と検証順) に従う。アーキテクチャ上の要点は以下の 4 点である。

1. **初期応答の独立性**: ボタンの `DeferUpdate` およびコマンドの `ReplyEphemeral` / `DeferReplyEphemeral` は業務処理に先立ち、専用の `rest.Rest`（短い試行予算・`WithMaxRetries(0)`・`rest.WithCtx`）で実行する。DB・キュー・outbox の状態に依存せず、応答失敗時は業務処理を一切開始しない。
2. **入口検証と DB 検証の分離**: サーバー・チャンネル・固定 4 名・構文の入口検証を通る前に DB に触れない。公開回答・公開欠席ボタンは「状態と期限 → `ask_message_id` 未確定（`NULL`）の投稿確定待ち拒否 → `ask_message_id` 一致」の順に検証し、ephemeral 確認ボタン確定時は `ask_message_id` を照合せず操作別の条件（対象 Session 状態・期限、週次停止は現在週・未生成・未停止）を再検証する。
3. **有界キューとドレイン時の結果回収**: 書込み要求は有界キューへ非ブロッキング投入し、着手期限を超えた未着手要求は破棄する。投入済みコマンドの結果待機は `replyCh`・`engine.Done()`・結果待ち上限で `select` し、`stopCh` で早期打ち切りしない。`engine.Done()` と同時成立した際も `replyCh` を非ブロッキングで再読取りし、ドレイン直前の commit 結果を取りこぼさない。
4. **panic 隔離**: 各ハンドラ goroutine 最外周で `recover()` し、プロセスを継続する。

### 単一書込みエンジン（`engine`）の不変条件

1. **`confirmPending` の最優先保護**: Discord REST が 200 と `message_id` を返した直後に `CompleteDelivery` の DB 書込みだけが一時失敗した場合、送信結果 1 件をメモリに保持し、次周の最優先で DB 確定のみを再試行する。保持中は後続の outbox 送信をスキップして二重送信と追い越しを防ぎ、確定成功・同一 `message_id` 既確定・既終端のいずれかで解放する。
2. **1 単位ごとの優先評価と単一スナップショット**: 各コマンド実行・期日到達（`ProcessDue`）・週次自動募集（`EnsureWeeklyAsk` + 作成時の週 1 バッチパージ）・outbox 配送 1 試行の合間で `stopCh` と `cmdCh` を再評価する。各 Tx は開始時に取得した JST マイクロ秒丸めの `now` を単一スナップショットとして通す。
3. **起床要求と再描画の順序**: 状態変更の commit 後（commit 結果不明エラー時を含む）は、必ずスケジューラ起床（`Wake()`）を先に要求してから対象 Session を `renderer.MarkDirty` に積む（配送と編集の完了順は保証しない）。
4. **outbox の追い越し禁止と期限切れ抑止**: `family = 'attendance' AND status = 'PENDING'` の先頭 1 件（`created_at ASC, id ASC`）のみを短い読取りで取得して接続を解放し、取得後に `next_attempt_at <= now` を判定する。リマインドが配送直前に `now >= 開始時刻` なら送信せず `CANCELLED`（`reminder_expired`）へ終端化する。初回募集送信の確定が 0 行更新でも投稿済みメッセージのボタン無効化は行わず、DB の `ask_message_id` 照合と古いボタン拒否で正規 1 通に収束させる。
5. **空転防止と分割スリープ**: エラー時はジッタ付き指数バックオフで待機する。進捗がないまま次回起床時刻が現在以前となる周回では最小スリープを入れて Neon への空転クエリを防ぐ。長時間待機は一定上限で分割スリープし、早着時は DB に接続せずタイマを張り直す。
6. **ドレイン終了処理**: `stopCh` 受信後は新規配送を開始せず、実行中 1 単位を終えたあと `pending` の最終確定を 1 回だけ試行し、残存する未着手コマンドへ再起動中応答を返してから `Done()` を閉じる。

### 公開メッセージ再描画ライタ（`renderer`）

- 複数操作による同一 Session の更新要求を `dirty` 集合で集約し、編集直前に `ReadStore` から最新永続状態を読んで再構築・PATCH することで、古い状態による上書きを防ぐ。
- 一時エラー（429・5xx・通信）は対象ごとの初回失敗時刻から上限時間まで再試行し、403・404 は再試行せずログのみ残す。ドレイン時は残存分を最大 1 周処理して再登録しない。
- 起動時に `ask_message_id` を持つ最新 Session とその親 Session（最大 2 件）を再描画対象へ投入し、commit と終端編集の間の強制終了や金曜順延直後のクラッシュからもボタン無効化・フッター表示を回復する。旧版が投稿・終端編集した `source = 'legacy'` の Session は対象にしない（旧版固有の中止理由や回答を Go 版の文面で上書きしないため）。

### デッドロック不在の根拠

- `router → engine`（`Enqueue`）、`engine → router`（容量 1 `replyCh`）、`engine → renderer`（`MarkDirty`）、`Wake()` はすべて非ブロッキング送信とする。
- `engine` は書込み接続を最大 1 本使い、`readSem` が読取り経路（`/status`・確認プレビュー・`renderer`）の同時実行をプール上限未満に制限するため、書込み枠の枯渇が起きない。
- すべての外部 I/O とシャットダウン各段階に有限タイムアウトを設ける。

---

## 4. 永続化・共有 DB・Neon 対策

### 接続設定と Neon 対策

`internal/postgres` は `database/sql` と `pgx/v5/stdlib`（`stdlib.OpenDB`）を使用し、`pgx.ParseConfig` 後にコード側で以下を強制上書きする（DSN 記述に依存しない）。

- **Transaction Pooler 互換**: `QueryExecModeExec`、`StatementCacheCapacity = 0`、`DescriptionCacheCapacity = 0` で名前付き prepared statement を一切作らない。
- **Scale to Zero 親和**: `SetConnMaxIdleTime` に正の有限期間を設定し（0 以下は無期限維持になるため `Tuning.Validate()` で禁止）、アイドル接続をプールに順次閉じさせる。待機中の定期クエリやバックグラウンド `Ping` は発行しない。

### トランザクション境界・型規約・outbox 隔離

- **トランザクション設定**: 書込み Tx は `READ COMMITTED` を明示し、先頭 1 文の `set_config(..., true)` でトランザクションローカルの `statement_timeout`・`lock_timeout`・`idle_in_transaction_session_timeout` を適用する（共有 DB の `momo-result` を待たせない保護）。読取りスナップショットは 1 文 SQL または `REPEATABLE READ READ ONLY` とする。
- **行ロック順と排他**: 複数テーブルに触れる行ロック順は **`weekly_ask_schedules` → `sessions` → `discord_notifications`** に統一し、更新対象行は `SELECT ... FOR UPDATE` 後に期待状態・期限条件付き `UPDATE` を行う。省略する旧排他機構は [contracts.md](./contracts.md#一意性と排他制御) に従う。
- **DB TimeZone・型非依存の規約**:
  - 瞬間時刻は Go の `now` を `$n::timestamptz` で渡し、SQL の時刻関数は使わない。
  - 開催候補日（`date` 列）は検証済み `YYYY-MM-DD` 値型 `attendance.Date` を書込み時は `$n::date`、読取り時は `::text` → `attendance.ParseDate` とする。
  - ISO 週キー（`attendance.WeekKey`）は符号なし ASCII 数字 4 桁＋2 桁（`YYYY-Www`）で実在する ISO 週のみ受理する。
  - `jsonb` 引数は `QueryExecModeExec` での `bytea` 誤送信を防ぐため `string` + `$n::jsonb` で渡す。
- **出欠専用 outbox の構造的隔離**:
  - `discord_notifications` への SQL は `internal/postgres/outbox.go`（および起動時切替検査の `cutover.go`）に限定し、API に family 引数を持たせず全 SQL に `family = 'attendance'` を固定する。
  - `payload` は表示名・描画済み文面を含まない最小 JSON とし、Session 単位の通知取消は `attendance.SessionNoticeKinds()` から生成した既知 `dedupe_key` 配列の完全一致（`= ANY`）で行う。
  - `internal/postgres/sql_guard_test.go` が `internal/postgres` の SQL 文字列に対して禁止構文（文頭非 LOCAL `SET`、`LISTEN`/`NOTIFY`/`PREPARE`/`pg_advisory`/SQL 時刻関数）と `'attendance'` の記載漏れを静的検査する。`result` 行への非干渉は実 PostgreSQL 統合テストで最終検証する。

### 共有 DB の互換性と切替期間の起動処理

- スキーマ定義の正本は `momo-db` に置き、このリポジトリに DDL を複製しない。CI では commit を固定した `momo-db` の migration を適用した DB に対して Bot の SQL を実行し、保存結果・一意制約による拒否・既存データの読取りを確認する（[development.md](./development.md#統合テスト)）。配備時は対象 DB の migration 適用履歴を確認する。[共有 DB の契約](./contracts.md#スキーマ前提と-id-互換性)
- 旧版との切替期間中は、起動時復旧の前に旧版固有の Session 状態（`POSTPONE_VOTING`・`CANCELLED`）と `family = 'attendance'` の `IN_FLIGHT` 通知を確認し、残っていれば終了コード 4 で停止する。初回切替・切戻し時には運用手順に従って全対象の残存 0 件を別途確認し、切替手順の撤去と同時にこの暫定検査も外す。[旧版からの切替](./operations.md#旧-summit-からの切替)

---

## 5. 起動・エラー分類・グレースフルシャットダウン

### 責務分担と起動フェーズ

起動前の前提検証と一時障害バックオフは `main` が担い、検証・回復済みのアダプタを `bot.Run` へ渡す。

1. **初期化・設定検証（`main`）**: stdout JSON `log/slog`（`slog.SetDefault`）と `SIGTERM`/`SIGINT` 監視を用意し、`config.Load` と `Tuning.Validate` を実行する。Go ランタイムのメモリ上限が無制限相当（`debug.SetMemoryLimit(-1) == math.MaxInt64`）なら既定のソフト上限を適用する（有限値が設定済みならその値を尊重）。設定不備は **終了コード 3**。
2. **DB の起動時復旧（`main`）**　切替期間中は旧版固有の残存状態を先に確認する。`RecoverStartup` でメンバーを非破壊同期し、作成 24 時間以内の未整理 `FAILED` 出欠通知を復帰させる。最新募集とその親の再描画対象もこの段階で読み取り、ランタイム起動時に renderer へ渡す。切替残存・DB の認証、接続先、権限の前提不備は **終了コード 4**、一時障害はプロセス内でバックオフして再試行する（signal 中断時は **終了コード 0**）。
3. **Discord 事前確認・初回コマンド同期（`main`）**: `Preflight`（`GetGatewayBot` + `GetCurrentApplication`）で token と `SessionStartLimit` を確認し、残数が閾値以下ならリセットまでプロセス内待機する。続けて Gateway 接続前に 4 コマンドの初回同期を試行する。事前確認の 401 またはコマンド同期の 401・403・404 は **終了コード 5**。コマンド同期が一時障害なら `CommandSyncPending` として次フェーズへ進みバックグラウンドで再試行する。
4. **ランタイム起動（`bot.Run`）**: `phaseStarting` のまま `renderer` と `engine` を Gateway より先に開始し（期限超過の締切判定・配送を Gateway 状態から独立させる）、専用 goroutine で `OpenGateway` を 1 回呼ぶ（`IntentGuilds` のみ、SDK 内蔵再接続、`IdentifyRateLimiter`、`WithCloseHandler`）。初回 `ProcessDue` と `EnsureWeeklyAsk` が完了した時点で業務受付中（`phaseReady`）へ遷移する（コマンド同期の一時障害や outbox バックオフ消化は待たない）。

### エラー分類と終了コード

| コード | 意味・発生条件 |
|---|---|
| `0` | `SIGTERM` / `SIGINT` による正常停止（起動中バックオフの signal 中断およびドレイン完了後） |
| `1` | 想定外の内部終了（signal 未受信で `Run` が `nil` を返した場合を含む） |
| `2` | Go ランタイム panic |
| `3` | 設定不備（必須 3 環境変数・TOML） |
| `4` | DB 前提不一致（接続設定不備・暫定切替残存・SQLSTATE `28P01`/`28000`/`3D000`/`42501`） |
| `5` | Discord 前提不一致（事前確認 401 / コマンド同期 401・403・404 / Gateway 再接続不可 close code 4004・4010〜4014） |

- Gateway 稼働中に初回 `Open` 戻り値・`WithCloseHandler` の再接続不可 close code（`discord.ErrGatewayAlreadyConnected` は競合ノイズのため除外）、またはバックグラウンドコマンド同期の 401・403・404 を検知した場合は、ドレイン経路を通って終了コード 5 で終わる。
- 稼働中の一時障害はプロセス内バックオフで継続し、通常配送の 4xx（429 除く）はプロセスを止めず当該通知行を `FAILED` にする。
- `IdentifyRateLimiter` は新規 Identify に最小間隔と 24 時間ローリング上限を課し（Resume は通過）、停止開始時は待機中の `Wait` も即時エラー解除する。

### グレースフルシャットダウンの段階構造

`signalCtx`（停止合図）と `workCtx`（処理中完了用）を分離し、Fly の `kill_timeout` 目安（[fly.toml](../fly.toml)）より短い総予算（具体値は [internal/config/tuning.go](../internal/config/tuning.go)）で段階的に閉じる。

1. **受付停止**: `phaseDraining` へ遷移、`StopIdentify` で待機中 Identify を解除、`stopCh` を閉じる。
2. **通常ドレイン**: 実行中の 1 単位・`renderer` の最終 1 周・実行中ハンドラの完了を待つ。`engine`・`renderer` の停止まではドレイン中に届く Interaction にも再試行を案内し、両者の停止後に新規ハンドラ受付を閉じて実行中ハンドラの完了を待つ。
3. **強制収束**: 時間超過時は `workCtx` をキャンセルして短い猶予だけ待つ。
4. **接続解放と終了**: `CloseGateway` を上限付き goroutine 待機で打ち切り（進行中 dial による予算超過を防止）、続いて `Store.Close` を上限付きで閉じてから `shutdown complete` を出力し、signal 経路なら 0、致命エラー経路なら該当非 0 コードを返す。

---

## 6. 設定分離と性能・リソースチューニング

### 4 層の分離

環境変数の入力契約は [infrastructure.md](./infrastructure.md#設定の入力) に従い、設定を次の 4 層へ分離する。

| 層 | 内容 | 配置先 | 方針 |
|---|---|---|---|
| **1. 機密情報** | `DISCORD_TOKEN`, `DATABASE_URL` | Fly secrets | 必須。`config.Secret` 型でラップし書式化・ログ出力を常に `[REDACTED]` に固定する |
| **2. 環境固有の構造化設定** | `SUMMIT_CONFIG_TOML` | Fly secret | 必須。`go-toml/v2` の `DisallowUnknownFields()` で厳密検証する |
| **3. 性能・リソースチューニング** | `config.Tuning` 構造体 + Go 標準 `GOMEMLIMIT`（任意） | [internal/config/tuning.go](../internal/config/tuning.go)（必要時のみ Fly 側 `GOMEMLIMIT`） | アプリ独自環境変数は増やさず 3 変数契約を守る。Go ランタイムのメモリ上限が無制限相当のときだけ既定のソフト上限を適用する |
| **4. 業務仕様定数** | 募集時刻・締切・時刻枠・リマインド・順延・試行上限・パージ・回復窓 | `internal/attendance` | 仕様で固定のため設定化しない |

### チューニング時に守るべき構造的不等式

具体的な既定値は [internal/config/tuning.go](../internal/config/tuning.go) を正本とし、調整時は `Tuning.Validate()` が強制する以下の関係を維持する。

- **プール枠の保護**: `DBConnMaxIdle > 0`（Neon アイドル解放）、`1 <= DBReadConcurrency < DBMaxOpenConns`（書込み枠の確保）。
- **Tx 予算の整合**: `DBLockTimeout <= DBStatementTimeout`、`DBConnectTimeout + DBStatementTimeout <= DBTxTimeout`。
- **応答・配送・待機予算の整合**: `DiscordAckTimeout < 3s`、`CommandEnqueueDeadline >= 配送 1 単位（Peek + Send + Tx）`、`InteractionWaitTimeout >= CommandEnqueueDeadline + Tx`。
- **停止予算の整合**: `ShutdownGrace >= 配送 1 単位`、`ShutdownGrace + CancelWait + GatewayClose + DBClose < Fly kill_timeout`。
- **Gateway 上限保護**: `IdentifyMaxPer24h < 1000`（Discord 24h 上限に対する安全余裕）。

### 設定エラーの秘匿

`config.Error` は定義済みの `Field`・1 始まり `Line`・定義済みの `Reason` のみ保持し、`Unwrap()` や元エラー参照を持たない。`go-toml/v2` の解析エラーでは `*toml.StrictMissingError` を `*toml.DecodeError` より先に判定して行番号のみ抽出し、未知キー名・入力値・パーサ診断文・DSN 解析エラー文面は一切出力しない。

---

## 7. 採用ライブラリ・外部境界・可観測性・テスト層

### 採用ライブラリの選定根拠と利用制約

具体的なバージョンは [go.mod](../go.mod) を正本とする。脆弱性の受入基準は [operations.md](./operations.md#ブランチとリリース候補) および [operations.md](./operations.md#稼働イメージの再検査) に従う。

| 用途 | 採用モジュール | 選定根拠とアーキテクチャ上の制約 |
|---|---|---|
| 設定 TOML | `github.com/pelletier/go-toml/v2` | 推移依存 0。[infrastructure.md](./infrastructure.md#設定の入力) と [.golangci.yml](../.golangci.yml) の `musttag` 準拠。`DisallowUnknownFields()` と `Position()` で秘匿要件を満たす。 |
| PostgreSQL | `github.com/jackc/pgx/v5`（`stdlib`） | `database/sql` と統合でき `sqlclosecheck` / `rowserrcheck` が効く。`stdlib.OpenDB` + `QueryExecModeExec` + キャッシュ 0 で PgBouncer と Scale to Zero の双方に適合する。 |
| Discord | `github.com/disgoorg/disgo`（`gateway`・`rest`・`discord` データ型） | `rest.WithCtx` が rate limiter 待機にも効き、`WithMaxRetries(0)` + 独立 `http.Client` で ack と通常 REST を分離できる。`MessageCreate.Nonce` + `EnforceNonce` を型付きで持ち、音声系パッケージをリンクしない。 |
| UUID | `github.com/google/uuid` | 推移依存 0。新規レコードの `id` / `legacy_id` 用 UUIDv4 生成と `custom_id` の canonical 検証（`err == nil && u.String() == raw`）に使う。 |

ログ（`log/slog`）・時刻（`time.FixedZone`）・タイマ（`time.Timer`）・ジッタ乱数（`math/rand/v2`）・ハッシュ（`crypto/sha256`）・HTTP（`net/http`）・並行時刻テスト（`testing/synctest`）は Go 標準ライブラリで完結させる。

### `internal/discord` の境界制約

- **2 系統独立 REST**: ack 用と通常用で独立した `http.Client`（リダイレクト無効）と `rest.Rest` を持ち、双方に `WithMaxRetries(0)` と `WithDefaultAllowedMentions(denyAll)` を設定する。
- **全 5 経路での `AllowedMentions` 明示**: `disgo` の既定メンションは編集時に `Content != nil` を要するため、既定値は保険にとどめ、送信・編集・応答・応答編集・follow-up の全経路で非 nil 空 slice（`"parse":[]`）と固定 4 名照合済みの `AllowedMentions` を明示指定する。
- **SDK ログ秘匿**: `disgo` の内部ロガーはエラー時に `body`・`endpoint`（Interaction token 含有）・`*url.Error` を出し得るため、許可リスト `slog.Handler` で安全キーのみ通過させ、WARN 以上に絞る。

### 可観測性（`log/slog`）

- stdout への単一 `slog.NewJSONHandler` と `slog.SetDefault` のみを用い、`sloglint`（静的メッセージ、`snake_case`、`*Context`）を守る。
- メンバー識別は設定順の `member_no`（0〜3）に限定し、Discord user ID・表示名・token・DSN・Interaction token・`payload`・生ドライバーエラーを出さない。
- `runtime/metrics` のヒープ使用量・`sql.DBStats`・`engine.Health()` は起動・遷移・障害・`/status` 応答時にのみ観測し、監視目的で DB を起こさない。

### テスト層の役割分担

| テスト層 | 前提条件 | 検証責務 |
|---|---|---|
| **ユニットテスト** | DB・Discord・`private/` 不要（`go test -vet=all ./...` で常時実行） | `attendance` の純粋判定と境界時刻、`config` の秘匿と `Tuning.Validate`、`ui` の文面・`custom_id` 解析、`discord` の `AllowedMentions` JSON・単発送信・SDK ログ秘匿・limiter・close code 分類、`postgres` の SQL 静的検査・エラー分類、`bot` の `testing/synctest` による ack 先行・1 単位優先・`pendingConfirmation`・追い越し禁止・空転防止・ドレイン |
| **実 PostgreSQL 統合テスト** | 一時 PostgreSQL 18 と commit 固定の `momo-db` checkout（`MOMO_SUMMIT_TEST_DATABASE_URL` 設定時のみ。全 migration 適用後に seed を消した雛形を複製、`private/` 不要。手順は [development.md](./development.md#統合テスト)） | 既存行の読取り、重複募集の拒否、Session の中止理由と通知の取消理由（`session_closed` / `session_cancelled` / `reminder_expired`）の保存、UTC 以外のセッション TimeZone での日付往復、全原子性境界、`family = 'result'` 非汚染、疑似 2 プロセス競合 |
| **静的検査・イメージ検査** | CI `Verify`（[development.md](./development.md)・[operations.md](./operations.md)） | `go mod tidy`・`go fix`・`golangci-lint`（依存境界・`Prepare*` 禁止を含む）・最終 image の Trivy 検査 |

---

## 8. 主なトレードオフと却下した代替案

| 採用しなかった案 | 採用しなかった理由 |
|---|---|
| `internal/service` 層 + 汎用 `Tx` interface + `txAdapter` | 実装が PostgreSQL 1 つだけの規模で 20 メソッド前後の `Tx` interface と中継層を作ると、行ロック順と条件付き `UPDATE` の不変条件が 2 層へ分断される。`attendance`（純粋判定）+ `postgres`（ユースケース単位 Tx）+ `bot`（小さな ports interface）の 6 パッケージのほうが深く明快。 |
| outbox 配送の別 goroutine 並列化 | 単一プロセス内で `/cancel` と送信開始が競合し、claim/lease 状態が必要になる。単一書込みエンジンが 1 単位ずつ所有し ack と読取りを独立させるほうが、契約に忠実で競合がない。 |
| 任意チューニング用環境変数の追加 | [infrastructure.md](./infrastructure.md#設定の入力) の 3 環境変数契約と矛盾し、タイムアウト間の不変条件を壊す誤設定面を増やす。`config.Tuning.Validate()` で整合性を強制し、メモリ上限のみ Go 標準 `GOMEMLIMIT` を併用する。 |
| `pgxpool` 直接利用 / ORM / `sqlc` | SQL 約 25〜30 文かつスキーマ正本は別リポジトリ（`momo-db`）。`database/sql` + `pgx/v5/stdlib` なら `sqlclosecheck` / `rowserrcheck` と自然に合致し、生成ツールやスキーマ二重管理を避けられる。 |
| `time/tzdata` 埋め込み + `time.LoadLocation` | 業務時刻は DST 対象外の JST 固定（[contracts.md](./contracts.md#時刻)）。`time.FixedZone("Asia/Tokyo", 9*60*60)` はバイナリ増加と `LoadLocation` 失敗経路を省ける。 |
| 公開 HTTP healthcheck / pprof / 外部 cron | [infrastructure.md](./infrastructure.md#構成) の非公開・単一プロセス前提に反する。 |
