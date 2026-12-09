# Pinned by digest (multi-arch index), like the relay's; bump tag and digest together.
FROM golang:1.26.10@sha256:670bb5aa5349ae03b8516764718486f4f16399134bdc9acd0c46a23f043ab05c AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go build -o /app . && mkdir /data

# :nonroot runs as uid/gid 65532 and carries the CA certificates GitHub and Discord need.
# A fresh named volume mounted on /data takes this directory's owner.
FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
COPY --from=build /app /app
COPY --from=build --chown=65532:65532 /data /data
VOLUME /data
ENTRYPOINT ["/app"]
