# momo-summit の開発方針

## 参照文書（docs/）

作業に関係する文書だけ先に確認し、無関係な文書まで毎回読み込む必要はない。仕様・外部契約・アーキテクチャ境界・運用手順に関わる変更では、該当する文書も同じ変更で更新する。

| 文書 | 扱う内容 | 参照する場面 |
|---|---|---|
| [docs/requirements.md](docs/requirements.md) | 業務仕様・状態遷移・コマンド・メッセージ文面（正本） | 機能実装・仕様確認・受入条件の判定 |
| [docs/contracts.md](docs/contracts.md) | 時刻・Discord・共有 DB（`momo-db`）・outbox・駆動順の外部契約（正本） | DB / Discord / 時刻・排他・通知配送の変更 |
| [docs/infrastructure.md](docs/infrastructure.md) | Fly.io / Neon 構成・設定入力・停止再起動・ログ・ビルド条件（正本） | 環境変数・設定読込・Docker / Fly 設定・ログ設計 |
| [docs/architecture.md](docs/architecture.md) | 設計原則・パッケージ依存境界・不変条件・採用判断（正本） | 境界設計・エラー/停止制御・性能調整・依存選定 |
| [docs/testing.md](docs/testing.md) | テストアーキテクチャ・層分担・TDT/PBT 設計原則・Fuzz 反例と回帰運用（正本） | テスト追加・テスト構成見直し・PBT/Fuzz 設計・反例対応 |
| [docs/development.md](docs/development.md) | 整形・静的検査・統合テスト・`go fix`・ツール管理（[.golangci.yml](.golangci.yml)） | コード変更後の検証・テスト実行・linter 調整 |
| [docs/operations.md](docs/operations.md) | ブランチ運用・承認配備・禁止時間帯・rollback・DB 復元・旧 `summit` 切替（正本） | CI/CD 変更・リリース・本番操作の明示依頼時 |
| [docs/implementation-plan.md](docs/implementation-plan.md) | 進捗状況・残マイルストーンの到達点と完了条件・対象外範囲（計画） | 次の実装単位の把握・スコープ確認・進捗更新 |

## 制約と設計裁量

- **厳守する制約**: 利用者の要求、[docs/requirements.md](docs/requirements.md) の業務仕様、[docs/contracts.md](docs/contracts.md) の外部契約、[docs/infrastructure.md](docs/infrastructure.md) の基盤条件、および本番運用の安全規則は守る。旧 `summit` の挙動と明示された要件が食い違うときは要件を優先する。
- **設計・実装の裁量**: 上記の制約と不変条件を満たす限り、内部設計・モジュール内部の構造・テスト構成・リファクタリングは最も単純で読みやすく堅牢な形を自律的に選んでよい。既存の設計文書や実装計画の記述より良い構成を見つけた場合は、理由を明確にして文書ごと見直す。曖昧な業務要件や外部契約の変更を伴う場合だけ利用者に確認する。
- **根本解決と検証**: 表面的な回避ではなく原因となる処理を直す。変更後は [docs/testing.md](docs/testing.md) に沿って期待する振る舞いをテストや実行で確かめ、Go のコードを変更した場合は [docs/development.md](docs/development.md) の整形と CI 相当の静的検査を通す。
- **一次情報での仕様確認**: 外部ライブラリ・SDK・API・CLI・クラウドサービスの挙動を記憶だけで推測しない。手元の依存ソースや `go doc`、公式ドキュメント、利用可能なドキュメント検索ツール（Context7 等）など、対象バージョンに即した一次情報で確認する。

## コミットと作業の衛生

- 一つの目的に必要な変更・テスト・文書更新をまとめ、検証できた単位でコミットする。
- 他の作業者の未コミット変更がワークツリーにある場合は巻き込まず、自分の変更分だけをステージしてコミットする。

## データの公開範囲と本番操作

- コミット履歴や外部ツールへの問い合わせには公開できる情報だけを含める。認証情報・実データ・内部向けの運用メモなどの非公開資料は、`.gitignore` で除外したリポジトリ直下の `private/` に用途別に置く。
- 設定例とテストデータには架空の値を使い、通常のビルドとテストは `private/` がなくても実行できるようにする。
- 本番環境（Fly.io / Neon / 本番 secrets 等）への操作は、利用者が明示して依頼したときだけ [docs/operations.md](docs/operations.md) に従って行う。
