# 出欠確認 Bot の実装計画

固定 4 名の週次出欠確認 Bot を、`develop`（起点: `9f147a0`）の既存骨格（設定・JST 計算・`custom_id`・接続/エンジン/再描画・CI）から **M1〜M6 の 6 本の PR** で完成させる。

仕様の詳細は [要求仕様](./requirements.md)・[外部との契約](./contracts.md)・[アーキテクチャ設計](./architecture.md)、検査と本番配備は [開発の手順](./development.md)・[本番運用の手順](./operations.md) を正本とし、本書には再掲しない。

## マイルストーン一覧

| # | マイルストーン | 到達点 |
|---|---|---|
| M1 | DB 統合テスト基盤と起動時復旧 | 実 PostgreSQL 18 で統合テストが走り、切替残存確認・名簿同期・失敗通知復帰が通る |
| M2 | Discord 境界・`/status`・次回起床 | Gateway 受信・初期応答・入口検証・`/status`・`NextWake` が通る |
| M3 | 通知配送・`/ask`・時刻回答・再描画 | 手動募集の作成から outbox 配送・4 名の回答変更・公開再描画まで一気通貫で動く |
| M4 | 締切判定・開催確定・リマインド・履歴 | 21:30 締切から開催確定・15 分前リマインド・`HeldEvent` 保存まで動く |
| M5 | 欠席確定と `/cancel` | 確認ダイアログ付きの中止・キャンセルと未送信通知の取消が動く |
| M6 | 金曜自動募集・`/cancel_week`・土曜順延と通し試験 | 全 4 コマンドと週次・順延が通常起動でそろい、再起動をまたぐ通し試験が通る |

## 初期実装の対象外

- **`momo-result` の OCR・分析完了通知**: [要求仕様](./requirements.md#前提)のとおり別設計とする。旧版で利用している場合は切替前に受け口を用意する。
- **通知履歴の 30 日整理（`PurgeHistory`）**: 固定 4 名・週 1 回規模では年間数百行であり、[外部との契約](./contracts.md#出欠通知の軽量-outbox-と単一タイマ駆動)でも任意扱いのため初期実装では作らない。M6 で既存スケルトンの未使用呼び出しを整理し、必要になった時点で追加する。

---

## M1　DB 統合テスト基盤と起動時復旧

- **実装**
  - `momo-db` の 0106 適用済み版（`c3af2d7`）から利用する 7 テーブルの DDL を出典付きで `internal/postgres/testdata/` に固定し、CI に一時 PostgreSQL 18 で走る統合テストを加える（通常の単体テストは DB 不要のまま維持）。
  - Go の順延元定数を DB 契約の `postponed` に合わせる。
  - `VerifySchema` からテーブル一覧照合を取り除き、切替期間中の旧状態・`IN_FLIGHT` 残存確認のみ残す（接続先の migration 適用履歴は配備承認前に確認する）。
  - `RecoverStartup`（固定 4 名の非破壊同期と、作成 24 時間以内の未整理 `FAILED` 出欠通知の復帰）を実装する。
- **完了条件**
  - 固定 4 名を二度同期しても既存 ID・過去メンバーを保持して表示名のみ更新し、新規メンバーは UUID と同じ文字列を `legacy_id` に持つ。
  - 未整理の出欠 `FAILED` は作成から 24 時間以内だけ復帰し、24 時間超・`CANCELLED`・他 `family`（`result` 等）は変更しない。
  - 切替期間中に旧版固有の Session 状態または出欠 `IN_FLIGHT` が残っていれば、Discord 接続前に終了コード 4 で停止する。

## M2　Discord 境界・`/status`・次回起床

- **実装**
  - `internal/discord` に `OpenGateway` の `InteractionCreate` 変換、メッセージ送信・編集へのボタン付与、および応答 5 メソッド（`DeferUpdate` / `DeferReplyEphemeral` / `ReplyEphemeral` / `EditReply` / `FollowupEphemeral`）を実装する。
  - `internal/postgres` に `LoadStatusSnapshot`、`LoadSessionView`、`LoadStartupRenderTargets`、`NextWake` を実装する。
  - `internal/ui` に `/status`・拒否応答・募集メッセージ（横 1 列 5 ボタン・見込み表示・終端フッター）の描画を実装する。
  - `internal/bot` に `router` の入口検証と `/status` 応答を配線する。
- **完了条件**
  - ボタン・スラッシュコマンドとも契約どおりの順序で初期応答し、未 ready・停止中・対象外（サーバー/チャンネル/メンバー）・不正入力では DB に触れず本人だけに拒否を返す。
  - `/status` が JST 現在時刻・当週の自動募集状態（未生成・停止済み［旧実行者 NULL 含む］・生成済み）・進行中募集を本人だけに返す。
  - `NextWake` が `family = 'attendance'` の先頭 `PENDING`・進行中期限・次回金曜 08:00 JST の最早時刻を返し、他 `family` を無視する。

## M3　通知配送・`/ask`・時刻回答・再描画

- **実装**
  - `internal/postgres` に `CompleteDelivery`（`DELIVERED` と初回 `ask_message_id` 保存の同時確定）、`FailDelivery`（バックオフ / 試行上限・恒久 4xx の `FAILED`）、`Ask`（当日 21:30 JST 未満・一意性検証・募集通知の同時登録）、`Answer`（メンバー別上書き・状態/期限/`ask_message_id` 検証）を実装する。
  - `internal/bot` に `engine.deliverHeadUnit`（先頭 1 件配送・追い越し禁止・`confirmPending` 保護）と `router` の `/ask`・時刻回答ボタン処理を配線する。
- **完了条件**
  - `/ask` → outbox 配送（募集本文・5 ボタン・固定 4 名メンション）→ 4 名の同時回答と上書き → 見込み表示（締切まで `ASKING` 維持）が一連で動作する。
  - 重複実行・同日終了済み・進行中ありは拒否し、旧 `SKIPPED`（`occupies_date = false`）や同週別日の作成は許可する。非 JST の DB セッション TimeZone でも候補日が正しく往復する。
  - 公開ボタンは状態・期限・`ask_message_id` 未確定・不一致の順で検証し、重複投稿時の古いボタンを拒否する。投稿・編集ともメンション自動パースは無効。
  - outbox は作成・ID 順で先頭 1 件を処理し、他 `family` を拾わない。429・一時障害で追い越さず、恒久 4xx・不正 payload・試行上限で `FAILED` にして次へ進む。送信成功後に DB 確定だけ失敗した場合は再送せず DB 確定のみ再試行する。

## M4　締切判定・開催確定・リマインド・履歴

- **実装**
  - `internal/attendance` に締切判定・開始時刻決定・リマインド省略判定（残り 10 分未満 / 開始済み）の純粋関数を実装する。
  - `internal/postgres` に `ProcessDue`（`ASKING` 締切の未回答中止・開催確定、`DECIDED` リマインド到達時の完了・`HeldEvent` と確定時参加者保存・リマインド通知登録、および未送信募集通知の `session_closed` 取消）を実装する。
  - `engine.deliverHeadUnit` にリマインド配送直前の期限切れ取消（`reminder_expired`）を加え、`internal/ui` に開催確定（内訳付き）・リマインド・未回答中止の文面を追加する。
- **完了条件**
  - 単一スナップショット時刻で、未回答中止（`deadline_unanswered`）、21:30 ちょうどの `DECIDED`（履歴 0 件）、残りちょうど 10 分 vs 10 分未満のリマインド省略（即時完了・履歴 1 件）、開始前リマインド（完了・履歴 1 件・通知 1 件）、開始後復旧（リマインド省略・履歴 1 件）、配送直前の `reminder_expired` 取消が期待どおりに動く。
  - 締切後に元投稿のボタンが無効化され、締切と回答の競合やタイマ再実行でも履歴・通知が二重化しない。

## M5　欠席確定と `/cancel`

- **実装**
  - `internal/postgres` に `ConfirmAbsent`（回答保存・即時中止・未送信募集通知の `session_closed` 取消・中止通知登録）と `ConfirmCancel`（`ASKING` 締切前 / `DECIDED` リマインド前のキャンセル・対象 Session の未送信出欠通知の `session_cancelled` 取消・キャンセル通知登録）を実装する。
  - `internal/bot` と `internal/ui` に本人向け確認ダイアログ（対象 Session 固定、確定時の再検証、`ask_message_id` 非照合）と中止・キャンセル通知を配線する。
- **完了条件**
  - 確認の取りやめ・二度押し・別 Session への確認・期限ちょうどの確定はすべて無変更で拒否する。
  - 欠席・`/cancel` とも順延・リマインド・`HeldEvent` を作らず、元投稿のボタンを無効化して中止フッターを表示する。
  - 通知取消は対象 Session の `PENDING` と未整理 `FAILED` に限り、別 Session・週次予定・他 `family` を保持する。締切と `/cancel` の競合でも結果が一意になる。

## M6　金曜自動募集・`/cancel_week`・土曜順延と通し試験

- **実装**
  - `internal/postgres` に `EnsureWeeklyAsk`（金曜 08:00〜21:30 JST の自動募集生成、起動時・タイマ・先行募集終了直後の再判定）と `ConfirmCancelWeek`（ISO 週照合・週次停止・停止通知登録）を実装する。
  - `ConfirmAbsent` と `ProcessDue` に金曜自動募集から土曜回への順延（土曜 21:30 JST 未満のみ、親 `POSTPONED`・旧募集通知取消・子作成［親の週キー引き継ぎ］・メンションなし中止通知・4 名メンション土曜募集通知の同一トランザクション確定）を組み込む。
  - `internal/bot` と `internal/ui` に `/cancel_week` 確認ダイアログと土曜回中止（`saturday_cancelled`）・週次停止の文面を配線し、未実装だった `PurgeHistory` のスケルトン呼び出しを削除する。
- **完了条件**
  - 金曜の手動先行・自動先行・`/cancel_week` との競合で枠が二重にならず、週次停止後も進行中の手動回を保持し新たな `/ask` を許す。21:30 ちょうど以降と翌日に金曜分を補完しない。
  - 順延は金曜自動回の欠席・未回答かつ土曜 21:30 未満に限り、手動回・旧 `legacy` 回・土曜回・`/cancel`・土曜締切以降は順延しない。途中失敗時は全体がロールバックされる。
  - **再起動をまたぐ通し試験**: 実 PostgreSQL・制御できる時計・テスト用 Discord で「金曜自動募集 → 欠席または未回答で順延確定 → Discord 送信・編集前に停止して再起動 → 土曜回の 4 名回答 → 開催確定 → 15 分前リマインド」を通し、親のボタン無効化・中止通知後の土曜募集配送・Session 2 件・土曜の `HeldEvent` 1 件（参加者 4 名）を確認する。

---

## 進め方とリリース

- **PR と検査**: 各マイルストーンは実装・配線・テストをまとめた 1 本の `develop` 向け PR とし、[開発の手順](./development.md)の静的検査・単体テスト・統合テストを CI で通す。M1 の DB 準備と M2 の Discord 変換は並行できる。
- **テストの原則**: 契約上のトランザクション原子性と、競合で結果が変わる箇所（同日募集の一意性、締切と回答・キャンセル、週次生成と停止）を実 PostgreSQL で検証する。通常起動で全機能がそろう M6 の通し試験をもってリリース候補の自動受入とする。
- **リリースと切替**: M6 完了後に `release/*` → `main` のリリース PR を作成し、検証用接続先での実 Discord 疎通（接続継続と `/status` 応答）を確認したうえで、[本番運用の手順](./operations.md)に従って承認配備・旧版切替を行う。
