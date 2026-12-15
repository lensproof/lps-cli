#!/usr/bin/env bash
# Builds the release archives for one tag into dist/. The release workflow runs this, and so
# can anyone: the same commit and Go version give byte-identical binaries, so a local run is a
# check on the published ones: compare dist/binaries.sha256 with the release's.
#
#   scripts/release-build.sh v0.1.0
set -euo pipefail
cd "$(dirname "$0")/.."

tag="${1:-}"
case "$tag" in
  v[0-9]*.[0-9]*.[0-9]*) ;;
  *) echo "usage: scripts/release-build.sh vMAJOR.MINOR.PATCH" >&2; exit 2 ;;
esac
# Only digits and dots after the v: the tag ends up in file names and in -ldflags.
if ! printf '%s' "${tag#v}" | grep -Eq '^[0-9]+\.[0-9]+\.[0-9]+$'; then
  echo "tag must be vMAJOR.MINOR.PATCH, got $tag" >&2; exit 2
fi
if [ -n "$(git status --porcelain)" ]; then
  echo "working tree is not clean; a release is built from a commit, not from edits" >&2; exit 1
fi

# Windows is left out on purpose: internal/keyring has no Windows backend.
targets="darwin/amd64 darwin/arm64 linux/amd64 linux/arm64"
ldflags="-s -w -X github.com/lensproof/lps-cli/internal/cli.Version=$tag"

rm -rf dist
mkdir -p dist/stage
: > dist/binaries.sha256
for target in $targets; do
  goos="${target%/*}"
  goarch="${target#*/}"
  name="lps_${tag#v}_${goos}_${goarch}"
  stage="dist/stage/$name"
  mkdir -p "$stage"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
    go build -trimpath -ldflags "$ldflags" -o "$stage/lps" ./cmd/lps
  cp LICENSE README.md "$stage/"
  (cd dist/stage && shasum -a 256 "$name/lps") >> dist/binaries.sha256
  # GNU tar (the release runner) gets a fixed owner, time and order, and gzip -n drops the
  # gzip timestamp, so the CI archive depends only on its files. bsdtar (macOS) has no --mtime,
  # so compare a local build by dist/binaries.sha256, not by the archives.
  if tar --version 2>/dev/null | grep -q 'GNU tar'; then
    tar_flags=(--format=ustar --owner=0 --group=0 --numeric-owner --mtime=@0)
  else
    tar_flags=(--format ustar --uid 0 --gid 0 --uname "" --gname "")
  fi
  (cd dist/stage && tar -cf - "${tar_flags[@]}" "$name/LICENSE" "$name/README.md" "$name/lps") \
    | gzip -n -9 > "dist/$name.tar.gz"
done
rm -rf dist/stage

(cd dist && shasum -a 256 ./*.tar.gz | sed 's# \./# #' > checksums.txt)

# The binary must report the tag, never "dev".
host_bin="$(mktemp -d)/lps"
CGO_ENABLED=0 go build -trimpath -ldflags "$ldflags" -o "$host_bin" ./cmd/lps
got="$("$host_bin" --version)"
if [ "$got" != "lps $tag" ]; then
  echo "lps --version printed '$got', want 'lps $tag'" >&2; exit 1
fi

echo "== dist/checksums.txt"
cat dist/checksums.txt
echo "== dist/binaries.sha256"
cat dist/binaries.sha256
