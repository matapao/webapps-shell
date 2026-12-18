#!/bin/sh
# Run from the WebApps root, passing any reviewed sw-*.js files to keep.
# Deploy only the printed directory. Its sibling sw-*.js is for the next build.
set -eu
umask 077
here=$(CDPATH="" cd "$(dirname "$0")" && pwd -P)
work=$(mktemp -d "${TMPDIR:-/tmp}/webapps-pages.XXXXXXXX")
context="$work/context"

# Use a locally installed Go toolchain, without workspace replacements,
# build flags, credentials, VCS metadata or access to module registries.
build_go() {
  env -i PATH="$PATH" HOME="$work" TMPDIR="$work" GOENV=off GOWORK=off \
    GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=0 GOOS="${GOOS:-}" GOARCH="${GOARCH:-}" go "$@"
}
inputs=$(build_go list -mod=readonly -buildvcs=false -deps \
  -f '{{if not .Standard}}{{.ImportPath}}:{{join .EmbedFiles " "}}{{end}}' ./cmd/pagehost)
if [ "$inputs" != 'github.com/matapao/webapps-shell/internal/channel:client.js
github.com/matapao/webapps-shell/internal/pagehost:index.html worker.js
github.com/matapao/webapps-shell/cmd/pagehost:' ]; then
  echo 'Review changed page host dependencies and embedded files.' >&2
  exit 1
fi

mkdir -p "$context/workers"
for worker in "$@"; do
  test -f "$worker" && test ! -L "$worker" || exit 1
  cp -- "$worker" "$context/workers/"
done
build_go build -mod=readonly -buildvcs=false -trimpath -o "$work/check" ./cmd/pagehost
(cd "$work" && ./check -export-worker -pages p.webapps.sh -gateway c.indre.io -archive context/workers)
chmod 0555 "$context/workers"
if [ "$#" -gt 0 ]; then chmod 0444 "$context/workers/"sw-*.js; fi
GOOS=linux GOARCH=amd64 build_go build -mod=readonly -buildvcs=false -trimpath -ldflags='-s -w -buildid=' \
  -o "$context/pagehost" ./cmd/pagehost
chmod 0555 "$context/pagehost"
cp "$here/Dockerfile" "$here/.dockerignore" "$here/fly.toml" "$context/"
printf '%s\n' "$context"
