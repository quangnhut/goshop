# syntax=docker/dockerfile:1
# One Dockerfile for every service: docker build --build-arg SERVICE=order .
FROM golang:1.27.5-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY gen gen
COPY internal internal
COPY cmd cmd
ARG SERVICE
# grpcnotrace drops an unused debug page that keeps the linker from removing dead code;
# it makes the binaries about a third smaller.
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -tags grpcnotrace -trimpath -ldflags="-s -w" -o /out/app ./cmd/${SERVICE}

# No shell and no package manager; runs as uid 65532.
FROM gcr.io/distroless/static-debian13:nonroot
COPY --from=build /out/app /app
EXPOSE 8080 9090 50051
HEALTHCHECK --interval=5s --timeout=3s --start-period=20s CMD ["/app", "healthcheck"]
ENTRYPOINT ["/app"]
