FROM --platform=$BUILDPLATFORM docker.io/library/golang:1.26.10-bookworm@sha256:5de7c99eb78ca5e515a4c340235d0955ec5964a5071c492c15503d7c267da473 AS build

WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . ./
ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev
RUN CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" go build -mod=readonly -trimpath -buildvcs=false \
    -ldflags="-s -w -X main.version=$VERSION" -o /out/zbpm ./cmd/zbpm \
    && install -d -o 65532 -g 65532 -m 0700 /out/rootfs/tmp \
    && install -D -m 0644 LICENSE /out/licenses/ZBPM \
    && if [ -d licenses ]; then cp -R licenses/. /out/licenses/; fi

FROM scratch

COPY --from=build /out/zbpm /usr/local/bin/zbpm
COPY --from=build /out/licenses /licenses
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build --chown=65532:65532 /out/rootfs/tmp /tmp

USER 65532:65532
ENV TMPDIR=/tmp

ENTRYPOINT ["/usr/local/bin/zbpm"]
