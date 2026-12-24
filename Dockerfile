FROM --platform=$BUILDPLATFORM golang:1.25 AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -ldflags="-s -w" -o /container-lifecycle ./cmd/container-lifecycle

FROM gcr.io/distroless/static-debian12
COPY --from=builder /container-lifecycle /container-lifecycle
USER 1001:1001
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=5s --retries=3 CMD ["/container-lifecycle", "-healthcheck"]
ENTRYPOINT ["/container-lifecycle"]
