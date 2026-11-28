# 外部との契約

[requirements.md](./requirements.md) の業務仕様を実装するときに、時刻・Discord・共有 DB（`momo-db`）との間で守る契約をまとめる。実行基盤・設定入力・JST と時計同期の基本条件は [infrastructure.md](./infrastructure.md) を参照する。

## 時刻

業務時刻の基準とホスト時計の前提は [infrastructure.md](./infrastructure.md#時刻) に従う。DST は対象外とする。

- **ISO 週キー**: `YYYY-Www` 形式で、ISO 週年と ISO 週番号の組み合わせから求める。暦年と ISO 週番号を混ぜない。
- **順延時の週キー引き継ぎ**: 金曜から土曜への順延では、年跨ぎであっても親（金曜）の週キーを引き継ぎ、土曜側で再計算しない。
- **実在日付の検証**: 候補日の ISO 日付文字列（`YYYY-MM-DD`）は実在する日付だけを許可し、翌月への繰上がり解釈を許さない。`24:00` の扱いは [requirements.md](./requirements.md#順延確認) に従う。
- **単一スナップショット**: `/ask` の作成、開催確定とリマインド省略の判定、`/cancel_week` の週照合、および DB ロック後の判定から書込みまでのように一貫した時点が必要な処理では、開始時に取得した同一の現在時刻を使う。読取りと書込みの間で時刻が変わって境界判定が食い違うのを防ぐためである（ボタン回答の入口検証と DB ロック後の締切判定のように、ロック取得をまたぐ再検証では最新時刻で締切を再判定する）。

## Discord

### 権限と接続

- OAuth2 scopes: `bot`、`applications.commands`
- 最小 Bot Permissions: `View Channel`、`Send Messages`、`Embed Links`、`Read Message History`（起動時に保存済みメッセージ ID を指定してメッセージの存在を確認するため `Read Message History` が必要である）
- Gateway Intents: `Guilds`

### Interaction の受付と検証順

Discord の応答期限（3 秒）に間に合わせつつ、起動時の DB 復旧が完了する前に状態を変更しないため、入力種別ごとに次の順序で処理する。

| 入力種別 | 処理順序 |
|---|---|
| ボタン（Component） | `deferUpdate` で応答を確保 → 未 ready なら ephemeral で再試行を案内して終了 → 入口検証 → DB 状態検証 → 業務処理 → commit 後の再描画 |
| スラッシュコマンド | 未 ready なら即時 ephemeral で再試行を案内して終了 → 受理時は `deferReply` または `reply` → 入口検証 → 業務処理 → 応答更新 |

- 応答（ack）に失敗した場合は業務処理を開始しない。
- 入口検証は軽い順に `設定されたサーバー → 設定されたチャンネル → 固定メンバー → 入力・custom_id の構文 → DB 上の Session・状態・締切` とし、入口検証を通る前に DB を読まない・書き換えない。操作者は常に Discord が認証したユーザー ID を使う。
- 対象外のサーバー・チャンネル・メンバー、不正な形式、古いボタン、未知のコマンド、期限切れは副作用なしの通常の拒否として ephemeral で返し、プロセスエラーにしない。

### 表示更新とメンション制御

- 時刻ボタンの回答と `明日も募集OK` は公開メッセージの更新だけで示し、成功の ephemeral メッセージを重ねない。確認ダイアログを挟む操作は [requirements.md](./requirements.md) に従う。
- 自動パースによるメンション（`@everyone`・ロール・任意ユーザー）は常に無効とし、仕様でメンションする投稿だけ固定 4 名の範囲内で対象ユーザーを許可リストに指定する。メンバー表示名に `@everyone`・ロール・設定外ユーザーのメンション記法が含まれていても発火させず、編集時にも同じ制約を適用する。開発環境でメンションの誤爆を避けるには、設定ファイルに実メンバーの ID を使わない前提とする。
- DB commit 後にスケジューラの起床要求を先に行い、続いて公開メッセージの編集を行う。配送の完了と公開メッセージ編集の完了の前後関係は保証しない。公開メッセージが削除されていた場合（`UnknownMessage`）は再投稿して保存済みメッセージ ID を置換し、同一メッセージの編集は直列化して古い描画の後着を防ぐ。
- `/status` は Discord の 2,000 文字上限に収まるよう、長くなる場合は診断行を行単位で省略して件数を示し、現在週・次回予定・警告合計は残す。

### `custom_id` の形式

ボタンの `custom_id` は次の形式とする。`<sessionId>` は `sessions.legacy_id`（UUID 形式の文字列）と完全一致で照合し、`<nonce>` は UUID、`<weekKey>` は `YYYY-Www` 形式とする。

| 操作 | 形式 |
|---|---|
| 出欠回答 | `ask:<sessionId>:<t2200\|t2230\|t2300\|t2330\|absent>` |
| 欠席の確認 | `ask_absent:<sessionId>:<confirm\|abort>` |
| 順延投票 | `postpone:<sessionId>:<ok\|ng>` |
| 順延不可の確認 | `postpone_ng:<sessionId>:<confirm\|abort>` |
| 進行中募集のキャンセル確認 | `cancel:<sessionId>:<confirm\|abort>` |
| 週次停止の確認 | `cancel_week:<weekKey>:<nonce>:<confirm\|abort>` |

- `/cancel` の確認ボタンには作成時の対象 `<sessionId>` を埋め込み、確定時に対象が進行中 4 状態でなければ副作用なしで拒否する。
- `/cancel_week` の確認ボタンには作成時の `<weekKey>` を埋め込み、確定時の現在週と照合する。

### スラッシュコマンド同期

- サーバー単位の一括上書き（bulk overwrite）で定義を同期する。定義変更時に運用 PC から手動で実行し、Bot の起動処理・Fly の deploy・GitHub Actions には組み込まない（実行 image に shell がないため、Fly 内からも実行しない）。具体的な実行手順は同期機能を実装するときに [operations.md](./operations.md) へ追加する。
- 事前に GET で差分を比較し、一致していれば書き込まない。差分があれば一度だけ PUT し、その後の GET で定義全体の一致を確認できたときだけ同期成功とする。PUT 後に通信断・タイムアウト・再取得不一致で結果が不明になった場合は自動リトライせず、再度 GET で現状を確認してから判断する。

## 共有 DB と通知配送

schema と migration は `momo-db` が所有し、`momo-result` と同じ PostgreSQL を共有する。pooler 経由接続と Scale to Zero の条件は [infrastructure.md](./infrastructure.md#db) に従う。

### スキーマ前提と ID 互換性

主な関連テーブルは `members`、`sessions`、`weekly_ask_schedules`、`responses`、`held_events`、`held_event_participants`、および通知テーブル群（`discord_notifications`、`discord_notification_attendance`、`discord_notification_results`、`discord_notification_settings`、`discord_notification_targets`、`discord_notification_parts`）である。

- **前提とする schema**: `momo-db` の migration `0103`〜`0106` まで適用済みの canonical UUID schema を前提とする。起動時に前提に合わない schema や移行途中の状態を検出した場合は、設定不備と同様に Discord へ接続せず 0 以外で終了する。
- **内部 UUID と `legacy_id`**: canonical schema の主キーは `uuid`、外部参照用エイリアスは `legacy_id`（text）である。新規作成する `sessions`・`responses`・`held_events`・`members` は生成した UUID の文字列表記を `legacy_id` にも保存し、過去の `legacy_id` は変更しない。`discord_notification_attendance.session_id` は `sessions.legacy_id` を参照する。
- **メンバー同期**: `members` は `momo-result` と共有する。`display_name` の上限は 32 文字（`varchar(32)`）であり、起動時の設定検証に含める。起動時に設定の固定 4 名の ID と表示名を整合し、設定から消えた既存行の削除や過去 ID の再利用はしない。
- **旧データ互換**:
  - 旧運用で作られた `SKIPPED` 状態の仮 Session のうち `occupies_date = false` の行だけは日付占有の対象外とし、履歴（`cancel_reason = 'manual_skip'` を含む）を保持する。旧停止履歴から移行した `weekly_ask_schedules.disabled_by` は NULL になり得る。
  - 移行済み旧データの生成元は `legacy` として扱い、曜日から週次自動募集と推測しない。
  - `held_events.session_id` は `ON DELETE SET NULL` とし、Session 整理後も開催履歴・参加者・試合記録を残す。参加者は開催確定時の回答者から記録し、現行設定から再生成しない。
  - 旧リマインド記録（`reminder_sent_at`）が残っていても、未完了の `DECIDED` Session はリマインド配送・`HeldEvent` 確定・`COMPLETED` 遷移へ回復する。
- **旧 `summit` からの切替範囲**: 旧 `summit` からの本番切替および旧 image への切り戻しは、進行中 4 状態の Session と、`PENDING` / `IN_FLIGHT` / 未整理（`purged_at IS NULL`）の `FAILED` 出欠通知が 0 件のときに行う。あわせて、メッセージ ID が未設定のまま残った旧 `POSTPONED` 行がないことを確認するか補完対象外とする。進行中の出欠通知をまたがないため、Go 版で新しく作る出欠通知の内部 `payload` 形式は独立して決められる（既存の `dedupe_key` 履歴とは衝突させない）。

### 一意性と排他制御

プロセス内ロックや事前読込みだけで整合性を担保せず、DB の制約と transaction（`READ COMMITTED`）で守る。

- **DB の一意・整合制約**:
  - `sessions`: 候補日（`occupies_date = true`）、全体で進行中 4 状態（`ASKING` / `POSTPONE_VOTING` / `DECIDED` / `CANCELLED`）最大 1 件、週次自動（`source = 'weekly_auto'` の週キー）、親 Session（`parent_session_id`）、手動操作の `request_id`
  - `weekly_ask_schedules`: 週キー主キー、`auto_session_id` と `disabled_at` の排他
  - `responses`: `(session_id, member_id)` 一意。`source_interaction_id`（Discord snowflake の数値順序）を比較し、遅延した古い操作による上書きを防ぐ
  - `held_events`: `session_id` 一意（NULL 許容）。リマインド完了または省略判定に伴う `DECIDED → COMPLETED` 遷移と同一 transaction で作成する（`/cancel` による `DECIDED → COMPLETED` 遷移では作成しない）
  - `discord_notifications`: `dedupe_key` 一意。`discord_notification_attendance` は所有者ごとの `(aggregate_revision, ordinal)` 一意
- **Transaction 単位の advisory lock**:
  - 共有 DB 全体で次のキーをアプリ間・機能間の排他契約として使う（`momo-db/docs/discord-notifications.md` と揃える）。Discord I/O は transaction の外で行う。

| ロック | 用途 |
|---|---|
| `pg_advisory_xact_lock(19790514, 1)` | OCR・分析通知の受付・設定変更・対象削除取消・配送の共通ゲート（`momo-result` と共有） |
| `pg_advisory_xact_lock(19790514, 2)` | 出欠通知（`attendance` family）の配送・回復・取消ゲート |
| `pg_advisory_xact_lock(19790514, 3)` | 募集生成・週次停止・順延の直列化ゲート |

- **原子性の境界**:
  - 状態遷移・回答保存・必須通知の登録は同一 transaction で確定する。順延時の親終了・土曜回作成・初回通知、および `/cancel_week` の週次停止・停止通知もそれぞれ同一 transaction に含める。
  - `/cancel` の確定では、対象 Session をロックして進行中 4 状態を確認し、`COMPLETED`（`cancel_reason = 'manual_cancelled'`）へ更新する。続いて同一 transaction の末尾で `attendance` ゲート（`key 2`）を取得し、対象 Session の未完了の既存出欠通知（`PENDING` / `IN_FLIGHT` / 未整理 `FAILED`）を `CANCELLED`（`cancel_reason = 'session_cancelled'`）にしたうえで、新しい `aggregate_revision` でキャンセル通知を登録して commit する。出欠配送側は `key 2` 保持中に `sessions` をロックしないため、ロック順序は一貫する。

### 出欠通知の配送とスケジュール回復

必須の新規投稿（募集・順延確認・中止・開催確定・リマインド・キャンセル通知・週次停止通知）は `discord_notifications`（`family = 'attendance'`, `kind = 'send_message'`）へ登録して配送する。

- **所有者（owner）と順序**: 新規登録時の所有者は Session（`session_id`）または週次予定（`week_key`）のどちらか一方のみとする（旧 Session 削除後の履歴では両方 NULL になり得るが、配送対象外とする）。同一所有者の通知は `aggregate_revision` / `ordinal` 順に配送し、先行が `PENDING` / `IN_FLIGHT` / `FAILED` の間は後続を追い越さない。先行が `FAILED` になったら、同じ所有者の `PENDING` / `IN_FLIGHT` の後続を `CANCELLED` にする（既に `DELIVERED` の後続は変えない）。
- **配送保証**: Discord と PostgreSQL の原子的 commit はできないため、送達結果が不明な場合は重複を許容して上限まで再試行する（欠落回避を優先するが、試行上限に達した場合は未送信のまま `FAILED` になり得る）。通知 ID と part 番号から安定した Discord `nonce` を生成して短期の重複抑止に使うが、exactly-once は保証しない。
- **所有権の保護と確定**: 配送中は `claim_token` と期限（`claim_expires_at`）で所有権を管理し、送信直前に有効な所有権と未取消を確認してから送信する。送信後は有効な所有権による確定だけを許し、期限切れの旧所有者の確定は拒否する。送信開始後に親が `CANCELLED` になった場合も、有効な所有権があれば開始済み part の送達結果とメッセージ ID を記録し、親は `CANCELLED` のまま保つ。初回の公開メッセージ ID は NULL 条件の CAS で保存する。試行上限は DB 既定の 10 回を基準とする。
- **リマインド完了**: リマインドは対象 Session が `DECIDED` のままのときだけ送信・完了処理を行い、Discord 送信（または省略判定）後に同一 transaction で `DECIDED → COMPLETED` の CAS と `held_events` / `held_event_participants` を確定する。すでに `/cancel` で `COMPLETED` になっていれば送信・`HeldEvent` 作成を行わない。
- **障害回復と定期再計算**:
  - 通常は DB から次の処理時刻を求めて one-shot タイマを張り、短い周期の polling は行わない（[infrastructure.md](./infrastructure.md#db)）。タイマ見落としや期限切れ claim の回収に備え、低頻度の定期再計算（旧 `summit` では 30 分ごと）を fallback として持つ。
  - 期限切れ claim は試行数に応じて `PENDING` または `FAILED` へ回収する。親が既に `CANCELLED` の場合は、親の状態を変えず `CANCELLED` のまま claim を解放する。
  - 起動時のみ、未整理の出欠 `FAILED`（Session・週次予定の両方）と、同じ所有者に未整理の先行 `FAILED` がある未整理・未 claim の後続 `CANCELLED`（`cancel_reason` が `predecessor_failed` または NULL）を同一 transaction で `PENDING` に戻す。`session_cancelled` などそれ以外の理由で取り消された通知や OCR・分析通知は戻さない。
  - 対象メッセージ ID が NULL のまま残った `ASKING` / `POSTPONE_VOTING` / `POSTPONED` の Session は、起動・再接続時に Session をロックして現在状態を再確認したうえで不足通知を補う。
- **保持と整理（retention）**:
  - 終端時刻から `DELIVERED` は 7 日以上、`FAILED` / `CANCELLED` は 30 日以上（`terminal_at <= cutoff`）経過した通知の本文・parts・targets・`delivery_context`・エラー詳細を整理する。実行契機は禁止時間帯（金 17:30〜土 01:00 JST）を避けたオフピーク（旧 `summit` では毎日 04:00 JST）とする。
  - 親の ID、`dedupe_key`、`kind`、version、`payload_hash`、終端状態は恒久保持し、整理後の再送は禁止する。`PENDING`、`IN_FLIGHT`、および claim または `IN_FLIGHT` の part が残る通知は整理しない。

### OCR・分析完了通知を実装する場合

`momo-result` からの通知受付を Go 版で実装する場合は、`momo-db/docs/discord-notifications.md` の共有契約（通知 ID `result:<kind>:<sourceJobId>`、OCR v2 / 分析 v1、JSONB 8 MiB の共有上限と正規化ハッシュ `jsonb-numeric-sha256-v1`、共通ゲート `(19790514, 1)` による受付・設定変更・取消、初回描画での `part_count`・`renderer_version`・`delivery_context` 固定、未開始部分の取消、適格な `FAILED` の同一 ID 有限再試行、専用運用 HTTP）と、[infrastructure.md](./infrastructure.md#他の-app-から受信する場合)（6PN 限定、256 MB 制約）に従う。

この共有契約の枠内で、Go 版の実装時に確定する項目は次のとおりであり、必要に応じて `infrastructure.md`・`operations.md` を更新する。

- **認証と有効化設定**: 受付用の Bearer token、運用操作用の別 token、Web origin の 3 項目を環境変数へ追加する（部分指定や token 兼用を拒否し、3 項目が揃ったときだけ受信を有効化する）。
- **新規受付と配送の上限値**: 256 MB メモリに収めるため、新規受付の HTTP 本文容量・JSONB 正規化容量・試合数・シーズン数・名称/表示名/メモの文字数・描画後投稿数・同時受付と同時配送の上限を計測して定める。既受理データの互換条件（共有上限 8 MiB や旧大容量通知の単独配送）とは分けて扱う。旧 `summit` の新規基準は HTTP 本文 512 KiB、分析 JSONB 256 KiB / OCR 16 KiB、50 試合・16 シーズン・128 投稿、分析の名称 256 / 表示名 32 / メモ 150 コードポイント（OCR の作品名は共有契約の 201 コードポイント）、通常の同時配送 2 件・合計 512 KiB（超過済みの既受理通知は単独配送）。
- **運用操作の手段**: 共有契約の専用運用 HTTP に対応する操作手順（状態確認、種別ごとの ON/OFF、`FAILED` 通知の再試行）と実行ツールを定める。
