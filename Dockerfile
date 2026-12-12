# build に使う Go の版はこの tag が決める。go.mod の go 行と同じ変更で上げる。
FROM golang:1.27.5-trixie AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/momo-summit .

# CA 証明書と非 root の user を持ち、shell と package manager を持たない。
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/momo-summit /momo-summit
ENTRYPOINT ["/momo-summit"]
