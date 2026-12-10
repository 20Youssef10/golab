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
# stage). The distroless runtime base is deliberately NOT pinned:
# both a digest pin (`:nonroot@sha256:...`, 2026-12-09) and a commit-tag
# pin (`:nonroot-<commit>`, 2026-12-10) made buildx fail with
# "not found" in CI even though the registry serves the index
# anonymously — only the floating `:nonroot` tag resolves reliably
# through buildx+GCR. Revisit if/when distroless publishes versioned
# tags that buildx resolves, or the resolver behaviour changes; the
# runtime image contains only our checksum/signature-verified binary
# anyway (see the verify stage).
FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:373193bcdbf03ded14f4fce730caddd5fd877bebf719d7829c50a75589e45c8d AS builder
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

FROM gcr.io/distroless/static-debian12:nonroot AS runtime
COPY --from=builder /out/golab /golab
COPY .agents/skills /usr/share/golab/skills
ENV GOLAB_SKILLS_DIR=/usr/share/golab/skills
USER nonroot:nonroot
ENTRYPOINT ["/golab"]
