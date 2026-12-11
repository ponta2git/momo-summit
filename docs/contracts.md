# 外部との契約

[requirements.md](./requirements.md) の業務仕様を実装するときに、時刻・Discord・共有 DB（`momo-db`）との間で守る契約をまとめる。実行基盤・設定入力・JST と時計同期の基本条件は [infrastructure.md](./infrastructure.md) を参照する。

## 時刻

業務時刻の基準とホスト時計の前提は [infrastructure.md](./infrastructure.md#時刻) に従う。DST は対象外とする。

- **ISO 週キー**: `YYYY-Www` 形式で、ISO 週年と ISO 週番号の組み合わせから求める。暦年と ISO 週番号を混ぜない。
- **順延時の週キー引き継ぎ**: 金曜から土曜への順延では、年跨ぎであっても親（金曜）の週キーを引き継ぎ、土曜側で再計算しない。
- **実在日付の検証**: 候補日の ISO 日付文字列（`YYYY-MM-DD`）は実在する日付だけを許可し、翌月への繰上がり解釈を許さない。
- **単一スナップショット**: `/ask` の作成、締切判定とリマインド省略の判定、`/cancel` の期限確認、`/cancel_week` の週照合、および DB 書込を伴う判定では、処理開始時に取得した同一の現在時刻を使う。読取りと書込みの間で時刻が変わって境界判定が食い違うのを防ぐためである。

## Discord

### 権限と接続

- OAuth2 scopes: `bot`、`applications.commands`
- 最小 Bot Permissions: `View Channel`、`Send Messages`、`Embed Links`
- Gateway Intents: `Guilds`

### Interaction の受付と検証順

Discord の応答期限（3 秒）に間に合わせつつ、起動時の DB 復旧が完了する前に状態を変更しないため、入力種別ごとに次の順序で処理する。

| 入力種別 | 処理順序 |
|---|---|
| ボタン（Component） | `deferUpdate` で応答を確保 → 業務受付前または停止処理中（未 ready）なら ephemeral で再試行を案内して終了 → 入口検証 → DB 状態検証 → 業務処理 → commit 後の再描画 |
| スラッシュコマンド | 業務受付前または停止処理中（未 ready）なら即時 ephemeral で再試行を案内して終了 → 受理時は `deferReply` または `reply` → 入口検証 → DB 状態検証 → 業務処理 → 応答更新 |

- 応答（ack）に失敗した場合は業務処理を開始しない。
- **入口検証**は軽い順に `設定されたサーバー → 設定されたチャンネル → 固定メンバー → 入力・custom_id の構文` とし、入口検証を通る前に DB を読まない・書き換えない。操作者は常に Discord が認証したユーザー ID を使う。
- 入口検証を通過した後に **DB 状態検証**（対象 Session・状態・期限、回答ボタンの場合は保存済み `ask_message_id` との一致）を行う。応答喪失による重複投稿などで押下元のメッセージ ID が保存済みの `ask_message_id` と異なる場合は古いボタンとして拒否し、正規の 1 通に収束させる。
- 対象外のサーバー・チャンネル・メンバー、不正な形式、古いボタン、未知のコマンド、期限切れは副作用なしの通常の拒否として ephemeral で返し、プロセスエラーにしない。

### 表示更新とメンション制御

- 時刻ボタンの回答は公開メッセージの更新だけで示し、成功の ephemeral メッセージを重ねない。確認ダイアログを挟む操作は [requirements.md](./requirements.md) に従う。
- 自動パースによるメンション（`@everyone`・ロール・任意ユーザー）は常に無効とし、仕様でメンションする投稿だけ固定 4 名の範囲内で対象ユーザーを許可リストに指定する。メンバー表示名に `@everyone`・ロール・設定外ユーザーのメンション記法が含まれていても発火させず、編集時にも同じ制約を適用する。開発環境でメンションの誤爆を避けるには、設定ファイルに実メンバーの ID を使わない前提とする。
- DB commit 後にスケジューラの起床要求を先に行い、続いて公開メッセージの編集を行う。配送の完了と公開メッセージ編集の完了の前後関係は保証しない。通常編集の失敗（メッセージ削除を含む）はログに記録し、確定済みの DB 状態は戻さない。起動時の既存メッセージ存在確認や自動再投稿は行わない。

### `custom_id` の形式

ボタンの `custom_id` は次の 4 形式とする。`<sessionId>` は `sessions.legacy_id`（UUID 形式の文字列）と完全一致で照合し、`<nonce>` は UUID、`<weekKey>` は `YYYY-Www` 形式とする。

| 操作 | 形式 |
|---|---|
| 出欠回答 | `ask:<sessionId>:<t2200\|t2230\|t2300\|t2330\|absent>` |
| 欠席の確認 | `ask_absent:<sessionId>:<confirm\|abort>` |
| 進行中募集のキャンセル確認 | `cancel:<sessionId>:<confirm\|abort>` |
| 週次停止の確認 | `cancel_week:<weekKey>:<nonce>:<confirm\|abort>` |

- 公開の欠席ボタンは保存済みの `ask_message_id` を照合して、実行者だけに確認を表示する。欠席・キャンセルの確定では、確認先のメッセージ ID は照合せず、ボタンに固定した Session の状態と期限を再検証する。取りやめでも確定でも、確認メッセージを結果の文面に更新してボタンを外す。
- `/cancel` の確認ボタンには作成時の対象 `<sessionId>` を埋め込み、確定時に対象が進行中 2 状態かつ期限未満（`ASKING` なら `now < deadline_at`、`DECIDED` なら `now < reminder_at`）でなければ副作用なしで拒否する。
- `/cancel_week` の確認ボタンには作成時の `<weekKey>` を埋め込み、確定時の現在週と照合する。

### スラッシュコマンド同期

コマンドは 4 つ固定（`/ask`・`/cancel`・`/cancel_week`・`/status`）であるため、Bot の起動ごとにサーバー単位の一括上書き（bulk overwrite）で同期する。初回は Gateway 接続前に試行し、一時失敗時は起動を続けてバックグラウンドで再試行する。専用の同期 CLI や事前比較・再取得検証器は持たない。

## 共有 DB と通知配送

schema と migration は `momo-db` が所有し、`momo-result` と同じ PostgreSQL を共有する。pooler 経由接続と Scale to Zero の条件は [infrastructure.md](./infrastructure.md#db) に従う。

### スキーマ前提と ID 互換性

Go 版が読み書きするテーブルは `members`、`sessions`、`weekly_ask_schedules`、`responses`、`held_events`、`held_event_participants`、`discord_notifications` の 7 つである（履歴整理時の旧子行削除のみ `discord_notification_parts` も対象にする）。

- **前提とする schema**　`momo-db` の migration `0103`〜`0106` 適用済みの canonical UUID schema を使用する。Bot の SQL と共有 DB の互換性は、その DDL を適用した PostgreSQL で読み書きして確かめる。対象 DB に必要な migration が適用済みであることは、配備の承認前に `momo-db` の適用履歴で確認する。[配備手順](./operations.md#リリースごとの承認)
- **内部 UUID と `legacy_id`**: canonical schema の主キーは `uuid`、外部参照用エイリアスは `legacy_id`（text）である。新規作成する `sessions`・`responses`・`held_events`・`members` は生成した UUID の文字列表記を `legacy_id` にも保存し、過去の `legacy_id` は変更しない。
- **メンバー同期**: `members` は `momo-result` と共有する。`display_name` の上限は 32 文字（`varchar(32)`）であり、起動時の設定検証に含める。起動時に設定の固定 4 名の ID と表示名を整合し、設定から消えた既存行の削除や過去 ID の再利用はしない。固定メンバーの入れ替えは進行中の募集がないときに行う（[operations.md](./operations.md#設定と-secret-の変更)）。
- **旧データ互換**:
  - 旧運用で作られた `SKIPPED` 状態の仮 Session のうち `occupies_date = false` の行だけは日付占有の対象外とし、履歴（`cancel_reason = 'manual_skip'` を含む）を保持する。旧停止履歴から移行した `weekly_ask_schedules.disabled_by` は NULL になり得る。
  - 移行済み旧データの生成元は `legacy` として扱い、曜日から週次自動募集と推測しない。
  - `held_events.session_id` は `ON DELETE SET NULL` とし、Session 整理後も開催履歴・参加者・試合記録を残す。参加者は開催確定時の回答者から記録し、現行設定から再生成しない。
- **旧 `summit` からの切替範囲**: 旧 `summit` からの本番切替は、**旧 Bot を停止したうえで**進行中 4 状態（`ASKING` / `POSTPONE_VOTING` / `DECIDED` / `CANCELLED`）の Session と、`PENDING` / `IN_FLIGHT` / 未整理（`purged_at IS NULL`）の `FAILED` 出欠通知が 0 件であることを確認してから Go 版を起動する（切り戻す場合も同様に Go 版を停止して 0 件を確認し、旧版コマンド同期を行う。[operations.md](./operations.md#旧-summit-からの切替)）。進行中の通知をまたがないため、Go 版で新しく作る出欠通知の内部 `payload` と `dedupe_key` は Go 版の形式で独立して決められる（既存の `dedupe_key` 履歴とは衝突させない）。

### 一意性と排他制御

常時単一プロセス（[infrastructure.md](./infrastructure.md#bot-は常に-1-つだけ動かす)）の前提を活かし、Go 側で出欠の状態変更と通知処理を直列化しつつ、DB の一意制約・条件付き UPDATE・transaction（`READ COMMITTED`）で整合性を守る。誤って 2 プロセスが同時に動いた場合も DB の内容が壊れないよう、`sessions` の状態遷移および `discord_notifications` の配送確定・取消は期待状態を `WHERE` 条件に含めた条件付き UPDATE とする。

- **DB の一意・整合制約**:
  - `sessions`: 候補日（`occupies_date = true`）、全体で進行中（`ASKING` / `POSTPONE_VOTING` / `DECIDED` / `CANCELLED`）最大 1 件、週次自動（`source = 'weekly_auto'` の週キー）、親 Session（`parent_session_id`）
  - `weekly_ask_schedules`: 週キー主キー、`auto_session_id` と `disabled_at` の排他
  - `responses`: `(session_id, member_id)` 一意（最新の回答で上書き）
  - `held_events`: `session_id` 一意（NULL 許容）。リマインド時刻到達時の `DECIDED → COMPLETED` 遷移、またはリマインド省略を伴う開催確定（`ASKING → COMPLETED`）と同一 transaction で作成する（`/cancel` では作成しない）
  - `discord_notifications`: `dedupe_key` 一意
- **省略する排他機構**: 単一プロセス内での直列化と DB の一意制約・条件付き UPDATE で整合性が保てるため、出欠系での `pg_advisory_xact_lock`、`responses.source_interaction_id` の snowflake 順序比較、`sessions.revision` 採番、`sessions.request_id` による冪等再利用は行わない（`source_interaction_id`・`request_id` は NULL、`revision` は 0 のまま）。
- **原子性の境界**:
  - 状態遷移・回答保存・必須通知（`discord_notifications` への `PENDING` 登録）は同一 transaction で確定する。
  - 週次自動募集の生成と `/cancel_week` は、当週の `weekly_ask_schedules` 行を確保してロックしてから判定する。週次生成では、`sessions` の作成、未停止かつ未生成の週への `auto_session_id` 登録、募集通知の `PENDING` 登録を同一 transaction で確定する。
  - `ASKING` が欠席・締切で終了（`POSTPONED` / `DECIDED` / `COMPLETED`）するときは、同一 transaction 内でその Session に残る未送信の募集通知（`family = 'attendance'`、`PENDING` または未整理 `FAILED`）を `CANCELLED`（`cancel_reason = 'session_closed'`、`terminal_at = now`）にする。金曜自動募集から土曜回へ順延するときは、親の `POSTPONED` 化、旧募集通知の取消、土曜回（`ASKING`）の作成、中止通知と土曜回募集通知の `PENDING` 登録を同一 transaction で確定する。
  - `/cancel` の確定では、対象 Session を `COMPLETED`（`cancel_reason = 'manual_cancelled'`）へ条件付き UPDATE し、同一 transaction 内でその Session に紐づく `PENDING` および未整理 `FAILED` の出欠通知を `CANCELLED`（`cancel_reason = 'session_cancelled'`、`terminal_at = now`）にしたうえで、キャンセル通知を `PENDING` 登録して commit する。
  - `/cancel_week` では、`weekly_ask_schedules` の停止と停止通知の `PENDING` 登録を同一 transaction で確定する。Discord I/O はすべて transaction の外で行う。

### 出欠通知の軽量 outbox と単一タイマ駆動

開催確定・中止・募集・リマインド・キャンセル・週次停止の必須投稿は、すべて `discord_notifications`（`family = 'attendance'`, `kind = 'send_message'`）へ登録し、単一ワーカーで順に配送する。**配送抽出・タイマ計算・起動時回復・履歴整理のすべての SQL に `family = 'attendance'` を明示し、他の family（`result` 等）の行を読み書きしない。**

- **簡略化した outbox 契約**:
  - `momo-db` の既存 CHECK 制約に合わせ、`status` は `PENDING` → `DELIVERED` / `FAILED`（取消時は `CANCELLED`）のみを使う。単一プロセス・単一ワーカーのため `IN_FLIGHT`、`claim_token`、`claim_expires_at`、heartbeat は使わない（常に NULL）。
  - 出欠通知はすべて単発投稿のため `discord_notification_parts` と `discord_notification_attendance` への新規書込みは行わず、`part_count = 0`・`renderer_version = NULL` のままとする。
  - 新規登録時は、`id`（既定値なしの text 主キー。同一 transaction で複数登録しても登録順が保たれる単調増加の識別子。例: 時刻＋連番または UUIDv7）、`dedupe_key`（Session 単位は `<sessionId>:<通知種別>`、週次停止は `<weekKey>:weekly_ask_disabled`）、送信に必要な最小 JSON の `payload`、SHA-256（64 桁小文字 16 進）の `payload_hash` を保存する。
  - 終端状態（`DELIVERED` / `FAILED` / `CANCELLED`）へ更新するときは必ず `terminal_at = now` を同時に設定する（`DELIVERED` 時は `delivered_at = now` も設定）。
  - ワーカーは `family = 'attendance' AND status = 'PENDING'` の**先頭 1 件**（`created_at` 昇順、`id` 昇順）だけを対象とし、`next_attempt_at <= now` なら送信する。リマインド通知の配送直前にすでに `now >= 開始時刻` となっている場合は事後の冗長通知になるため送信せず、`status = 'CANCELLED'`（`cancel_reason = 'reminder_expired'`、`terminal_at = now`）へ終端化して次へ進む。初回送信を 1 回目と数え、一時失敗後の `attempt_count` がその行の `max_attempts`（DB 既定 10）に達したら `FAILED`（`terminal_at = now`）として次へ進み、それ未満なら指数バックオフで `next_attempt_at` を進めて追い越さずに待機する（金曜中止通知と土曜募集通知などの送信順序を守る）。恒久的な 4xx 応答（429 を除く）または payload 復号不能の場合は試行上限を待たず `FAILED`（`terminal_at = now`）にして次へ進む。
  - 送信成功時は `WHERE family = 'attendance' AND id = $1 AND status = 'PENDING'` の条件付き UPDATE で `DELIVERED` にする。募集メッセージの初回投稿であれば、`sessions.ask_message_id`（`WHERE ask_message_id IS NULL`）の保存と `DELIVERED` 更新を**同一 transaction** で確定する。
  - Discord と PostgreSQL の原子的 commit はできないため、送達結果が不明な場合は重複を許容して再試行する（通知 ID 由来の安定 `nonce` を補助に使えるが、exactly-once は保証しない）。
- **単一ループと 1 本のタイマ**:
  - 定期的なポーリングや外部 cron ライブラリは使わず、次回処理時刻まで待機する単一のタイマ駆動ループで動かす。
  - 起動時、タイマ到達時、および Discord 操作の DB commit 後（起床通知）にループを 1 回回し、次の順で処理する。
    1. 期日に達した進行中 Session の処理（`ASKING` の締切判定、`DECIDED` のリマインド時刻到達時の `DECIDED → COMPLETED` + `HeldEvent` 作成 + 開始時刻未満ならリマインド通知の `PENDING` 登録）
    2. 金曜 08:00 以上 21:30 未満かつ当週の自動募集が未作成・未停止で進行中 Session がなければ、週次自動募集を作成（1 で古い進行中募集が終了した直後にも同じサイクルで取りこぼしなく作成する）
    3. `family = 'attendance' AND status = 'PENDING'` の先頭 1 件が `next_attempt_at <= now` の間、順に送信
    4. 次の起床時刻 = `min(family = 'attendance' の先頭 PENDING の next_attempt_at, 進行中 Session の締切またはリマインド時刻, 次回の金曜 08:00 JST)` を計算し、タイマを再設定して待機（待機中は DB へ接続しない）
  - DB の一時障害時はループ内の指数バックオフで再試行し、30 分ごとの定期監視（supervisor）は持たない。
- **起動時の回復と履歴整理**:
  - 起動時は、失敗理由を問わず、`family = 'attendance' AND status = 'FAILED' AND purged_at IS NULL AND created_at >= now - interval '24 hours'` の行（ちょうど 24 時間前を含む）を同じ行のまま `status = 'PENDING'`、`attempt_count = 0`、`retry_cycle = retry_cycle + 1`、`last_error = NULL`、`terminal_at = NULL`、`next_attempt_at = now` へ更新して再試行する。作成から 24 時間を超えた `FAILED` 行は古いメンション通知の再送や先頭詰まりを防ぐため復帰させず、`FAILED` のまま終端から 30 日以上経過した後に履歴整理の対象とする。`CANCELLED` は戻さない。
  - 独立した日次整理 cron は持たない。必要であれば週 1 回の金曜自動募集処理のついでに、`family = 'attendance' AND status IN ('DELIVERED','FAILED','CANCELLED') AND purged_at IS NULL AND claim_token IS NULL AND terminal_at <= cutoff`（終端から 30 日以上経過、かつ `IN_FLIGHT` の part が残っていない行）を対象に、同一 transaction で旧履歴の `discord_notification_parts` 行を削除し、親の `payload = NULL`、`delivery_context = NULL`、`last_error = NULL`、`purged_at = now` を更新する。親の ID・`dedupe_key`・`payload_hash`・終端状態は保持し、`PENDING` は整理しない。
