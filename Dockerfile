# syntax=docker/dockerfile:1
FROM --platform=$BUILDPLATFORM golang:1.26 AS build
ARG TARGETOS TARGETARCH
ARG VERSION=dev
ARG COMMIT=
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X github.com/chinny-labs/flimsi/internal/buildinfo.Version=${VERSION} -X github.com/chinny-labs/flimsi/internal/buildinfo.Commit=${COMMIT}" \
      -o /out/flimsi ./cmd/flimsi \
 && mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot
ARG VERSION=dev
LABEL org.opencontainers.image.title="flimsi" \
      org.opencontainers.image.description="Self-hosted workspace for publishing and sharing Markdown and HTML documents" \
      org.opencontainers.image.source="https://github.com/chinny-labs/flimsi" \
      org.opencontainers.image.licenses="AGPL-3.0-only" \
      org.opencontainers.image.version="${VERSION}"
COPY --from=build /out/flimsi /usr/local/bin/flimsi
COPY --from=build --chown=65532:65532 /out/data /data
ENV FLIMSI_DATABASE_URL=sqlite:///data/flimsi.db
VOLUME /data
EXPOSE 8080
USER 65532:65532
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s --retries=3 CMD ["/usr/local/bin/flimsi", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/flimsi"]
CMD ["serve"]
