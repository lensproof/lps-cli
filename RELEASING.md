# Releasing lps

A release is not done until Homebrew users get it. Do all four steps in one go.

## Before anything is pushed

A push to this repository publishes it, history included, and a tag cannot be taken back from the
Go module proxy. Before the first push of a change, and again before the tag:

1. `scripts/check.sh` passes. Record its pass and skip counts.
2. `scripts/prepublish.sh` passes.
3. Someone who did not write the change reviews the whole diff for security, and every finding
   is fixed or answered in writing.
4. Read each new file and document as a stranger would. Plans and working notes stay out.

## The release

1. **Tag main.** On an up-to-date `main` with CI green:

   ```sh
   git tag -a v0.1.2 -m "lps v0.1.2" && git push origin v0.1.2
   ```

   `release.yml` runs the full check, builds the four archives, attests them, and publishes the
   release. To try the workflow without publishing, run it by hand (workflow_dispatch): it builds
   `v0.0.0` and uploads the archives as a workflow artifact only.

2. **Check the release.** From the repo root, on the tagged commit:

   ```sh
   dl="$(mktemp -d)" && gh release download v0.1.2 -R lensproof/lps-cli -D "$dl"
   (cd "$dl" && shasum -a 256 -c checksums.txt && gh attestation verify lps_*.tar.gz --repo lensproof/lps-cli)
   scripts/release-build.sh v0.1.2 && diff dist/binaries.sha256 "$dl/binaries.sha256" && rm -rf dist
   ```

3. **Bump the Homebrew tap.** In `lensproof/homebrew-tap`, run `scripts/bump.sh v0.1.2`, then
   `brew install`, `brew test` and commit, as its README says. Until then, `brew install` and
   `brew upgrade` keep installing the previous release, security fixes included.

4. **Bump the Sign docs test.** In the Sign web repo, `scripts/ci-script-tests.sh` pins one lps
   release for `tests/scripts/cli-snippet.test.mjs`: set `LPS_VERSION` and `LPS_SHA256` (the
   `linux_amd64` line of `checksums.txt`) together.

`go install …@latest` picks up the new tag by itself once the Go module proxy refreshes, which
can take a while after the tag.

Commit and merge with the GitHub noreply address, and merge locally rather than with
`gh pr merge` or the web button.
