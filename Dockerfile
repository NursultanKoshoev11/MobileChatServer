FROM golang:1.26.11-alpine3.24 AS builder

WORKDIR /src
ENV CGO_ENABLED=0 \
    GOOS=linux \
    GOMAXPROCS=1 \
    GOMEMLIMIT=512MiB \
    GOFLAGS=-mod=readonly
COPY go.mod go.sum ./
# Never run `go mod tidy` in the image build: the build must use exactly the
# committed go.mod/go.sum, verified against the checksum database records.
RUN go mod download && go mod verify
COPY . .
RUN go build -mod=readonly -p=1 -trimpath -ldflags='-s -w' -o /out/koom-server ./cmd/server
RUN go build -mod=readonly -p=1 -trimpath -ldflags='-s -w' -o /out/koom-migrate ./cmd/migrate

FROM alpine:3.24

# Apply the branch's security patches at build time. The base image's packages
# are only as new as its last rebuild, and its tags do not move when patches
# land: alpine:3.24 and alpine:3.24.4 share one digest, and both still ship
# busybox 1.37.0-r31 and openssl 3.5.9-r0 while the fixes for CVE-2026-140044,
# CVE-2026-107494 and CVE-2026-124709 have been in the 3.24 branch for days.
#
# Without this the image scan fails on whatever was published since the base
# was last rebuilt, which blocks every pull request until someone bumps a tag,
# and until then production runs on the unpatched packages. Upgrading here
# picks up these three and the ones published after them.
RUN apk --no-cache upgrade \
 && adduser -D -H -u 10001 appuser \
 && mkdir -p /app/data \
 && chown -R appuser:appuser /app/data
WORKDIR /app
COPY --from=builder /out/koom-server /app/koom-server
COPY --from=builder /out/koom-migrate /app/koom-migrate
COPY migrations /app/migrations
USER appuser

ENV PORT=8080
EXPOSE 8080

ENTRYPOINT ["/app/koom-server"]
