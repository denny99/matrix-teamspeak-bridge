# TeamSpeak (eigene Bridge, mautrix bridgev2): Text-Chat eines TeamSpeak-Servers (TS3 ab 3.3, TS6) über
# die SSH-Query im Matrix-Messenger. Quelltext hier (go.mod, cmd/, pkg/), siehe README.md.
# Verschlüsselung über goolm (reines Go), daher kein libolm. CGO bleibt an, weil mxmain go-sqlite3 einbindet.
FROM golang:1.25-bookworm AS builder
WORKDIR /build
# Sparsam bauen: der Pi läuft nebenher voll weiter.
ENV GOMAXPROCS=2 GOFLAGS=-p=2
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY pkg ./pkg
RUN CGO_ENABLED=1 go build -tags goolm -trimpath -ldflags "-s -w -X main.Tag=v0.1.0" -o /teamspeak ./cmd/teamspeak

FROM debian:bookworm-slim
RUN apt-get update -y && apt-get install -y --no-install-recommends ca-certificates tzdata \
    && rm -rf /var/lib/apt/lists/*
COPY --from=builder /teamspeak /usr/bin/teamspeak
# Gleiche UID wie die mautrix-Images; /opt/data/matrix/teamspeak muss ihr gehören.
USER 1337:1337
WORKDIR /data
ENTRYPOINT ["/usr/bin/teamspeak"]
CMD ["-c", "/data/config.yaml", "-r", "/data/registration.yaml"]
