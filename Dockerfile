# syntax=docker/dockerfile:1.7
# Multi-stage, CGO-free build. The runtime stage is a static distroless image
# with the single golab binary (MCP is `golab mcp`) and the two Agent Skills;
# no shell and no package manager.
#
# Smoke test (also wired into .github/workflows/docker.yml):
#   docker build --target verify -t golab-verify .
#   docker build -t golab .
#   docker run --rm golab --help
#   docker run --rm golab mcp --help
# Version-tagged bases are digest-pinned (tag@sha256, F-09): refresh by
# fetching the manifest digest for the tag from its registry and
# re-verifying with the Docker build (CI docker job runs the verify
# stage). The distroless runtime base is instead pinned by commit tag
# (`nonroot-<commit>`: content is immutable per tag). A digest suffix is
# omitted because buildx index-digest resolution failed in CI
# (2026-12-09, "not found" despite the registry serving it), and the
# floating `:nonroot` index digests rotate and get garbage-collected
# upstream, so a pinned index digest does not survive (verified
# 2026-12-09: the previously fetched digest no longer resolves; the tag
# below carries that day's current `nonroot` index digest). Refresh:
# re-fetch https://gcr.io/v2/distroless/static-debian12/tags/list, take
# the `nonroot-<commit>` alias for the then-current `nonroot` digest (if
# several aliases share a digest they carry identical content; the
# longest-lived alias observed across listings is pinned here), bump
# the tag below, then verify with `docker build` (CI docker job).
FROM --platform=$BUILDPLATFORM golang:1.27.4-alpine@sha256:70bd7ddea8b6cbe5d6943cde279d6b67feb10cc924fb9100d1d8757c1575b280 AS builder
ARG TARGETOS=linux
ARG TARGETARCH=amd64
WORKDIR /src
# Module cache first so source edits do not invalidate go mod download.
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN set -eu; \
    export CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH"; \
    go build -trimpath -ldflags='-s -w' -o /out/golab ./cmd/golab

# Verification stage: runs the binary (CLI and MCP help) and checks the skill
# payload without needing a shell in the final image. Used by CI with
# --target verify.
FROM alpine:3.22@sha256:49340b346798875b5592e5d420241f2f9cfba5f47e62ebb1446a1b34734e898f AS verify
COPY --from=builder /out/golab /usr/local/bin/
COPY .agents/skills /usr/share/golab/skills
RUN /usr/local/bin/golab --help >/dev/null \
 && /usr/local/bin/golab mcp --help >/dev/null 2>&1 \
 && test -f /usr/share/golab/skills/golab-operations/SKILL.md \
 && test -f /usr/share/golab/skills/colab-mcp/SKILL.md

FROM gcr.io/distroless/static-debian12:nonroot-4112abb8336a8ce64fc6fb4719232ff45e4028c7 AS runtime
COPY --from=builder /out/golab /golab
COPY .agents/skills /usr/share/golab/skills
ENV GOLAB_SKILLS_DIR=/usr/share/golab/skills
USER nonroot:nonroot
ENTRYPOINT ["/golab"]
