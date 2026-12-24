FROM docker.io/library/golang:1.26.10-bookworm@sha256:5de7c99eb78ca5e515a4c340235d0955ec5964a5071c492c15503d7c267da473 AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . ./
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/zbpm ./cmd/zbpm \
    && install -d -o 65532 -g 65532 -m 0700 /out/rootfs/tmp

FROM scratch

COPY --from=build /out/zbpm /usr/local/bin/zbpm
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=65532:65532 /out/rootfs/tmp /tmp

USER 65532:65532
ENV TMPDIR=/tmp

ENTRYPOINT ["/usr/local/bin/zbpm"]
