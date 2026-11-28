# 開発の手順

コードの整形と静的検査の方法をまとめる。CI の `Verify` は同じ検査を Linux と `CGO_ENABLED=0` で行い、どれかが失敗すると merge できない。

## 検査の一覧

リポジトリ直下で実行する。CI は表の上から順に検査する。

| 目的 | 手元で直す | CI での検査 |
|---|---|---|
| アプリの依存の整理 | `go mod tidy` | `go mod tidy -diff` |
| テストと vet | — | `go test -vet=all ./...` |
| 新しい言語機能と標準 library への書き換え | `go fix ./...` | `go fix -diff ./...` |
| 道具の依存の整理 | `go mod tidy -C tools` | `go mod tidy -C tools -diff` |
| 整形 | `go tool -modfile=tools/go.mod golangci-lint fmt` | 次の行の `run` が整形の差分も指摘する |
| 静的検査 | `go tool -modfile=tools/go.mod golangci-lint run` | 同じ |

`go test -vet=all` は、テストと同時に `go vet` の既定の analyzer をすべて実行する。テストのない package も vet の対象になる。

commit の前に整形と `go fix ./...` を適用し、CI と同じ検査を通す。

本番と同じ Linux 向けに検査するときは、`go tool` に `GOOS` を渡さない。`GOOS` を付けると golangci-lint 自体がその OS 向けに build され、手元で起動できない。`go tool -n` で手元向けの実行ファイルの場所を得て、それに `GOOS` を渡す。

```sh
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 "$(go tool -n -modfile=tools/go.mod golangci-lint)" run
```

## 道具の版

golangci-lint は `tools/go.mod` に置く。`require` 行が版を固定し、`tool` 行で `go tool` から呼び出せるようにする。取得した module の内容は `tools/go.sum` の checksum で検証される。別に install する必要はなく、初回の実行で手元の Go が build し、以後は Go の build cache から起動する。

golangci-lint の公式は配布されている実行ファイルを推奨している。このリポジトリでは、手元と CI で同じ版を追加の install なしに使い、アプリと同じ Go で build するために、source から build する。`tools/go.mod` をアプリの `go.mod` と分けているのは、開発用の依存がアプリの依存の版選択に影響しないようにするためである。`tools/` には golangci-lint だけを置く。

更新は `tools/` の中で、golangci-lint 本体の版だけを指定して行う。`-u` を付けると依存まで上がり、golangci-lint が検証した組み合わせから外れる。

```sh
cd tools
go get -tool github.com/golangci/golangci-lint/v2/cmd/golangci-lint@<版>
go mod tidy
```

リポジトリ直下で `-modfile=tools/go.mod` を付けて `go mod tidy` を実行すると、アプリの依存まで `tools/go.mod` に入る。版を上げたら release notes で linter の追加と既定値の変更を確かめ、`.golangci.yml` を見直す。

## 整形

`gofumpt` で整形し、import を `goimports` で標準 library、外部の module、`momo-summit` の順に分ける。`gofumpt` は `gofmt` の規則をすべて含み、さらに空行や import の分け方などを揃える。

エディタで保存時に整形するときは、gopls の設定 `gofumpt` と `local` を合わせ、整形と Organize Imports の両方を保存時に実行する。VS Code では `settings.json` に次のように書く。gopls は module path を `go.mod` から読んで `gofumpt` に渡す。gopls が持つ `gofumpt` の版は CI と異なることがあるので、commit の前には上の `golangci-lint fmt` を実行する。

```json
{
  "gopls": {
    "gofumpt": true,
    "local": "momo-summit"
  }
}
```

## go fix

`go fix` は Go の toolchain が持つ書き換えで、各ファイルで使える Go の版に応じて、新しい言語機能と標準 library の関数へ置き換える（`interface{}` を `any` に、添字の for 文を整数の range に、など）。CI は `go fix -diff ./...` で書き換えが残っていないことを確かめ、古い書き方の追加を止める。

- 書き換えは安全に適用できるものとして作られているが、例外がある。たとえば struct の field から効果のない `omitempty` を外す書き換えは、`encoding/json/v2` では出力を変える。手元で適用したら差分をレビューし、テストで動作を確かめる。
- Go の版を上げると書き換えの種類が増える。依存先が `//go:fix inline` を付けた関数も、呼び出し側の書き換えになる。どちらも、その変更の PR で `go fix ./...` を適用する。
- 採らない書き換えがあれば、その analyzer を CI と手元の両方で `-<名前>=false`（例: `go fix -stringsbuilder=false -diff ./...`）で外し、理由をここに書く。`go fix` には箇所ごとに抑える方法がない。

## 静的検査の方針

設定は [.golangci.yml](../.golangci.yml) にあり、選んだ理由をコメントに書いている。

- 誤りの検出、標準 library と Go の慣習への寄せ、このリポジトリの約束の検査に使う。約束には [infrastructure.md](./infrastructure.md) の JSON ログや設定の TOML struct tag、[architecture.md](./architecture.md) のパッケージ依存境界や Transaction Pooler / 時刻制約がある。
- 関数の長さや複雑さの数値で制限するもの、Go の慣習と異なる書き方を求めるものは入れない。
- `Close` を含め、戻り値の error はすべて扱う。意図して捨てるときは `_ =` で明示する。
- 指摘を抑えるときは `//nolint:<linter> // 理由` と書く。linter 名と理由がないと `nolintlint` が指摘する。
