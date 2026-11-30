# Task runner for toaster

default:
    @just --list

# Format all Go files
fmt:
    gofmt -w .

# Check Go formatting
fmt-check:
    @test -z "$(gofmt -l .)" || (gofmt -l . && exit 1)

# Run go vet
vet:
    go vet ./...

# Run unit and integration tests with the race detector
test:
    go test -v -race ./...

# Run all local checks (format, vet, test)
check: fmt-check vet test

# Build static production binary
build:
    CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o toaster .

# Run local daemon in -dry-run mode (no Telegram token needed)
dry-run:
    go run . serve -socket /tmp/notify.sock -http 127.0.0.1:9911 -dry-run

# Send a test event to the local -dry-run daemon
emit-test:
    go run . emit -socket /tmp/notify.sock -source just -severity info -title "Test event" -summary "Smoke test from justfile"

# Build release tarballs and SHA-256 checksums for linux/amd64 and linux/arm64
package:
    #!/usr/bin/env bash
    set -euo pipefail
    rm -rf dist
    mkdir -p dist
    for arch in amd64 arm64; do
        stage="$(mktemp -d)"
        CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -trimpath -ldflags="-s -w" -o "${stage}/toaster" .
        mkdir -p "${stage}/deploy"
        cp deploy/toaster.service "${stage}/deploy/toaster.service"
        cp deploy/install.sh "${stage}/deploy/install.sh"
        cp deploy/uninstall.sh "${stage}/deploy/uninstall.sh"
        chmod 0755 "${stage}/toaster" "${stage}/deploy/install.sh" "${stage}/deploy/uninstall.sh"
        tar -C "$stage" -czf "dist/toaster-linux-${arch}.tar.gz" toaster deploy/toaster.service deploy/install.sh deploy/uninstall.sh
        rm -rf "$stage"
    done
    (cd dist && sha256sum toaster-linux-*.tar.gz > checksums.txt)
    ls -lh dist

# Prepare a release commit and tag from a clean tree (e.g. just release 0.1.0)
release ver:
    #!/usr/bin/env bash
    set -euo pipefail
    ver="{{ver}}"
    ver="${ver#v}"
    if [[ -n "$(git status --porcelain)" ]]; then
        echo "error: working tree is not clean; commit or stash changes first" >&2
        exit 1
    fi
    if ! grep -qE "^## \[${ver}\]" CHANGELOG.md; then
        echo "error: CHANGELOG.md is missing section ## [${ver}]" >&2
        exit 1
    fi
    just check
    printf '%s\n' "$ver" > VERSION
    git add VERSION CHANGELOG.md
    if git diff --cached --quiet; then
        echo "Note: VERSION already at ${ver}, tagging current HEAD"
    else
        git commit -m "chore(release): prepare v${ver}"
    fi
    git tag -a "v${ver}" -m "Release v${ver}"
    echo "Tagged v${ver}. Push with: git push -u origin main --tags"

# Remove local build artifacts and test socket
clean:
    rm -rf toaster dist /tmp/notify.sock
