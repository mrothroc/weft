# Publish a fresh-cut Go release

The root module and its two submodules share one Git repository. A fresh cut
starts with one parentless commit. The root requires the nested versions in
`go.mod`, and the nested Git tags use their respective subdirectory prefixes.

Before cutting, choose unused stable versions. A new Git repository does not
reset the public Go module proxies or checksum database. Freeze the two
submodule trees and the root `LICENSE` before generating their sums.
`internal/scripts/prepare-publication-modules --build-tool <output>` builds
the `module-proxy` tool. It creates prospective proxy files from a Git tree.
Use `GOWORK=off go mod download` against that file proxy to
generate the root module's checksums, and verify both sums against the actual
nested tags before publishing the root tag. Go computes module sums from the
archive entry names and contents, including any inherited license. This allows
preparing the root checksums before the release commit exists.

The version-specific replacements in `go.work` let checkout builds, tests,
and the runtime isolation probe resolve the nested modules locally. The
standalone guard disables the workspace and builds and vets the published
module graph in read-only mode. Until the tags are public, it checks the nested
trees against `go.sum` and serves the verified artifacts from a temporary Go
file proxy. Its cache is keyed by the prospective checksums. Hosted CI and
release builds use `WEFT_CHECK_PUBLISHED_MODULES=1` to resolve the real tags.
After the cut, use the same setting for local standalone checks and retire the
first-cut default.
For later releases, publish the required submodule tags before bumping the root
pins, their matching workspace replacement versions, and the sums. Complete
the standalone checks before tagging the root release.

If a nested tree changes before the cut, stage the desired inputs and run
`make refresh-publication-sums`, then stage `go.sum`. The new checksums select
a fresh prospective cache.

Each prospective digest keeps its own private module cache, and a version bump
selects a new one, so older caches accumulate. `make prune-publication-cache`
removes every cache directly under the publication root except this checkout's
current digest, keeping the one the checkout needs. It is an explicit command,
never part of `make refresh-publication-sums` or any gate: other checkouts on
the same host pin other digests, and pruning them automatically would force a
re-download every time the checkout switches. `PRUNE_DRY_RUN=1 make
prune-publication-cache` prints what it would remove without removing anything.

After publication the nested tags are immutable. If a changed nested tree
still requires an already-published version, `--refresh-sums` refuses (it
reads local tags plus `git ls-remote --tags origin`, and fails closed when the
remote is unreachable), and the pre-commit `--check-sums` refuses on local
tags even offline. Bump the nested module to the next unpublished patch
version, cut its tag, then update the root pin in `go.mod`, its matching
`go.work` replacement version and `go.sum` before tagging the root release.

## Create the cut and publish the nested tags

Start with a reviewed commit with prepared sums and a new empty destination.
Use the repository compiler on PATH and supply `SOURCE_REPO`,
`REVIEWED_COMMIT`, `CUT_REMOTE` (the push URL), and `ROOT_VERSION` (the
chosen root tag). Use a shell with Bash, Git, and jq available.

```bash
set -euo pipefail
export GOTOOLCHAIN=auto
unset GOWORK GOFLAGS WEFT_CHECK_PUBLISHED_MODULES
: "${SOURCE_REPO:?set the source checkout path}"
: "${REVIEWED_COMMIT:?set the reviewed source commit}"
: "${CUT_REMOTE:?set the push URL for the empty destination}"
: "${ROOT_VERSION:?set the root release tag}"

stable='^v(0|1)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'
[[ "$ROOT_VERSION" =~ $stable ]]
cut=$(mktemp -d /tmp/weft-cut.XXXXXX)
reviewed_tree=$(git -C "$SOURCE_REPO" rev-parse "$REVIEWED_COMMIT^{tree}")
git -C "$SOURCE_REPO" archive "$REVIEWED_COMMIT" | tar -x -C "$cut"
cd "$cut"
git init -b main
git -c core.autocrlf=false add --force --all
test "$(git write-tree)" = "$reviewed_tree"
git commit -m 'Initial public release'
r=$(git rev-parse HEAD)
test "$(git rev-list --parents -n 1 "$r")" = "$r"
test "$(git rev-parse "$r^{tree}")" = "$reviewed_tree"
git log -1 --format='%H %T %s'
test -z "$(git tag --list)"
make hooks
git remote add origin "$CUT_REMOTE"
remote_refs=$(git ls-remote --refs origin)
test -z "$remote_refs"

root_mod=$(GOENV=off GOWORK=off go mod edit -json)
printf '%s\n' "$root_mod" |
  jq -e '.Module.Path == "wefthq.dev/weft" and ((.Replace // []) | length == 0)'
pin() {
  printf '%s\n' "$root_mod" | jq -er --arg path "$1" \
    '[.Require[] | select(.Path == $path) | .Version] |
     if length == 1 then .[0] else error("missing or repeated pin for " + $path) end'
}
core=wefthq.dev/weft/core
contract=wefthq.dev/weft/sdlc-contract
core_ver=$(pin "$core")
contract_ver=$(pin "$contract")
[[ "$core_ver" =~ $stable && "$contract_ver" =~ $stable ]]
core_ref="refs/tags/core/$core_ver"
contract_ref="refs/tags/sdlc-contract/$contract_ver"
root_ref="refs/tags/$ROOT_VERSION"
read_ref() {
  local got
  got=$(git ls-remote --exit-code --refs "$1" "$2")
  printf '%s\n' "$got"
  [[ "$got" == "$r"$'\t'"$2" ]]
}
read_local_tag() {
  local got
  got=$(git rev-parse --verify "$1^{commit}")
  printf '%s %s\n' "$got" "$1"
  test "$got" = "$r"
}

# 1. Create the core tag. 2. Create the contract tag.
git -c tag.gpgSign=false tag "core/$core_ver" "$r"
read_local_tag "$core_ref"
git -c tag.gpgSign=false tag "sdlc-contract/$contract_ver" "$r"
read_local_tag "$contract_ref"
git push --atomic origin refs/heads/main "$core_ref" "$contract_ref"
read_ref origin refs/heads/main
read_ref origin "$core_ref"
read_ref origin "$contract_ref"
```

## Verify the public dependencies, then publish the root tag

Make the fresh repository public and verify that the vanity service points at
its anonymously readable Git URL. Go requests metadata at the requested
module or package path, then verifies the advertised prefix. Serve the same
`go-import` tag with prefix `wefthq.dev/weft` and VCS `git` in the HTML head
at the root and below it. This single prefix covers both nested modules. Keep
the variables from the first block in the same shell and set
`PUBLIC_GIT_URL` to the exact HTTPS URL advertised in that metadata.

```bash
: "${PUBLIC_GIT_URL:?set the public Git URL from the vanity metadata}"
[[ "$PUBLIC_GIT_URL" == https://* ]]
public_check=$(mktemp -d /tmp/weft-public-check.XXXXXX)
mkdir "$public_check/outside"
public_env() (
  local area="$public_check/$1"
  shift
  mkdir -p "$area"/{home,gopath,mod,cache,tmp}
  cd "$public_check/outside"
  env -i PATH="$PATH" HOME="$area/home" GOPATH="$area/gopath" \
    GOMODCACHE="$area/mod" GOCACHE="$area/cache" TMPDIR="$area/tmp" \
    GOBIN="$area/gopath/bin" GOENV=off GOWORK=off GOTOOLCHAIN=auto \
    GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0 "$@"
)
for route in weft weft/core weft/sdlc-contract weft/cmd/weft \
    weft/core/timefmt weft/sdlc-contract/workflowstate; do
  printf 'Vanity route %s\n' "$route"
  public_env pre curl -fsSL "https://wefthq.dev/$route?go-get=1" |
    grep -F "content=\"wefthq.dev/weft git $PUBLIC_GIT_URL\""
done
for ref in refs/heads/main "$core_ref" "$contract_ref"; do
  got=$(public_env pre git ls-remote --exit-code --refs "$PUBLIC_GIT_URL" "$ref")
  printf '%s\n' "$got"
  [[ "$got" == "$r"$'\t'"$ref" ]]
done
for spec in "$core@$core_ver" "$contract@$contract_ver"; do
  module_path=${spec%@*}
  version=${spec##*@}
  json=$(public_env pre env GOPROXY=direct GONOSUMDB='wefthq.dev/*' \
    go mod download -json "$spec")
  zip_sum=$(jq -er '.Sum' <<<"$json")
  mod_sum=$(jq -er '.GoModSum' <<<"$json")
  grep -Fx "$module_path $version $zip_sum" "$cut/go.sum"
  grep -Fx "$module_path $version/go.mod $mod_sum" "$cut/go.sum"
done

# 3. Create the root tag only after both public dependencies verify.
git -c tag.gpgSign=false tag "$ROOT_VERSION" "$r"
read_local_tag "$root_ref"
git push origin "$root_ref"
read_ref origin "$root_ref"
got=$(public_env pre git ls-remote --exit-code --refs "$PUBLIC_GIT_URL" "$root_ref")
printf '%s\n' "$got"
[[ "$got" == "$r"$'\t'"$root_ref" ]]

public_env direct env GOFLAGS=-mod=mod GOPROXY=direct GONOSUMDB='wefthq.dev/*' \
  go install "wefthq.dev/weft/cmd/weft@$ROOT_VERSION"
public_env default go install "wefthq.dev/weft/cmd/weft@$ROOT_VERSION"
for mode in direct default; do
  bin="$public_check/$mode/gopath/bin/weft"
  public_env "$mode" "$bin" --version
  public_env "$mode" go version -m "$bin" |
    awk -v tag="$ROOT_VERSION" -v c="$core_ver" -v s="$contract_ver" '
      { print }
      $1=="mod" && $2=="wefthq.dev/weft" && $3==tag { root=1 }
      $1=="dep" && $2=="wefthq.dev/weft/core" && $3==c { core=1 }
      $1=="dep" && $2=="wefthq.dev/weft/sdlc-contract" && $3==s { contract=1 }
      END { exit !(root && core && contract) }
    '
done
```

Attach the ref and install transcript before announcing the release. A Go
install supplies the host only. The release workflow builds the bundled provider
and the host against the published requirements.

If a push is interrupted, read back each exact ref and continue from the first
missing step. Verify that any existing ref points at the expected commit.
Published versions are immutable.
