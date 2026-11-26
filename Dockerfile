# ── Stage 1: build ───────────────────────────────────────────────────────────
# MULTI-STAGE BUILD: the Go compiler (~800 MB) is only needed to BUILD.
# The final image copies just the compiled binary, so it ends up ~15 MB.
FROM golang:1.23-alpine AS build
WORKDIR /src

# Copy go.mod/go.sum first and download modules. Docker caches each step, so
# as long as dependencies don't change, this slow step is skipped on rebuilds.
COPY go.mod go.sum ./
RUN go mod download

COPY . .
# CGO_ENABLED=0 → a fully static binary that runs on any Linux, even "scratch".
# -ldflags "-s -w" strips debug symbols to make it smaller.
RUN CGO_ENABLED=0 go build -ldflags "-s -w" -o /out/api ./cmd/api

# ── Stage 2: run ─────────────────────────────────────────────────────────────
# distroless/static has no shell and no package manager: less to attack.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/api /api
EXPOSE 8080
# nonroot: the process does not run as root inside the container.
USER nonroot:nonroot
ENTRYPOINT ["/api"]
