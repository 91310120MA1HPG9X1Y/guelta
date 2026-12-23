# Build from the repository root: docker build -f deploy/Dockerfile .
FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY cmd cmd
COPY internal internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /gueltad ./cmd/gueltad && mkdir /spool

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /gueltad /gueltad
# A new named volume copies this ownership, so the unprivileged user can write to it.
COPY --from=build --chown=65532:65532 /spool /spool
ENTRYPOINT ["/gueltad", "-config", "/etc/gueltad.json"]
