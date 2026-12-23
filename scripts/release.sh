#!/usr/bin/env bash
# Cuts a gpb release: checks, the version bump in every file that carries it, the Release
# commit, the tag, the GitHub Release with the Android app attached, and the amd64 image. Write
# the CHANGELOG.md section for the new version first; that is the one uncommitted change this
# expects to find.
#
# The app is signed with the key that gpbReleaseStoreFile in ~/.gradle/gradle.properties points
# at. Android installs an update only over a copy signed with the same key, so a new key would
# leave everybody who has the app unable to update it.
#
#   scripts/release.sh 0.3.4
set -euo pipefail

version="${1:?usage: scripts/release.sh X.Y.Z}"
image="sodre90/gpb"
version_files=(internal/version/version.go docker-compose.yml deploy/quadlet.md deploy/gpb.container
  android/app/build.gradle.kts)
apk="android/app/build/outputs/apk/release/app-release.apk"
android_sdk="${ANDROID_HOME:-$HOME/Library/Android/sdk}"
# The certificate every released app carries, which is public: it is in the app itself.
app_certificate="301e278aa07fa7a4f2b5c80b0a184ee7d2c086fca3fc11b646a52ebccb2b03de"

cd "$(git rev-parse --show-toplevel)"

fail() { echo "release: $*" >&2; exit 1; }
step() { echo; echo "== $*"; }

# Gradle reads standard input, and would take the answer meant for the question below.
in_android() { (cd android && ./gradlew --console=plain --quiet "$@" </dev/null); }
newest_build_tool() { ls "$android_sdk"/build-tools/*/"$1" 2>/dev/null | sort -V | tail -1; }

require_releasable_state() {
  [[ "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "$version is not X.Y.Z"
  [[ "$(git branch --show-current)" == main ]] || fail "not on main"
  git rev-parse -q --verify "refs/tags/v$version" >/dev/null && fail "v$version is already tagged"
  grep -q "^## $version — " CHANGELOG.md || fail "CHANGELOG.md has no '## $version — <date>' section"
  local dirty
  dirty="$(git status --porcelain | grep -v ' CHANGELOG.md$' || true)"
  [[ -z "$dirty" ]] || fail "uncommitted changes besides CHANGELOG.md:"$'\n'"$dirty"
  command -v govulncheck >/dev/null || fail "govulncheck is not installed"
  command -v gh >/dev/null || fail "gh is not installed"
  docker info >/dev/null 2>&1 || fail "docker is not running, and the image is the last thing pushed"
  grep -q '^gpbReleaseStoreFile=' "$HOME/.gradle/gradle.properties" ||
    fail "gpbReleaseStoreFile is not in ~/.gradle/gradle.properties, so the app would come out unsigned"
  [[ -n "$(newest_build_tool apksigner)" ]] || fail "no apksigner under $android_sdk/build-tools"
}

run_quality_gates() {
  go vet ./...
  go test ./...
  (cd spike && go test ./...)
  govulncheck ./...
  in_android testDebugUnitTest
}

bump_version_files() {
  local current
  current="$(sed -n 's/^const Current = "\(.*\)"$/\1/p' internal/version/version.go)"
  [[ -n "$current" ]] || fail "cannot read the current version from internal/version/version.go"
  local file
  for file in "${version_files[@]}"; do
    grep -q "$current" "$file" || fail "$file does not mention $current; the list of version files is out of date"
    perl -pi -e "s/\Q$current\E/$version/g" "$file"
  done
  echo "$current -> $version in ${version_files[*]}"
}

undo_bump() { git checkout -- "${version_files[@]}"; }

build_app() {
  rm -f "$apk"
  in_android assembleRelease || return 1
  local certificates package
  certificates="$("$(newest_build_tool apksigner)" verify --print-certs "$apk")" || return 1
  grep -q "SHA-256 digest: $app_certificate" <<<"$certificates" ||
    { echo "release: $apk is not signed with gpb's own key" >&2; return 1; }
  package="$("$(newest_build_tool aapt2)" dump badging "$apk")" || return 1
  grep "versionName='$version'" <<<"$package" ||
    { echo "release: $apk does not say it is $version" >&2; return 1; }
}

changelog_section() {
  awk -v heading="^## $version — " '$0 ~ heading {found=1; next} /^## / && found {exit} found' CHANGELOG.md
}

confirm_or_undo_bump() {
  read -r -p "Commit, tag, push main and v$version, publish the GitHub Release and push the image? [y/N] " answer
  if [[ "$answer" != y && "$answer" != Y ]]; then
    undo_bump
    fail "stopped; the version bump is undone and CHANGELOG.md is left as it was"
  fi
}

step "Checking the tree"
require_releasable_state

step "Quality gates"
run_quality_gates

step "Bumping the version"
bump_version_files
git --no-pager diff --stat

step "Android app"
build_app || { undo_bump; fail "the app did not build; the version bump is undone"; }

confirm_or_undo_bump

step "Release commit and tag"
git add CHANGELOG.md "${version_files[@]}"
git commit -m "Release $version"
git tag -a "v$version" -m "gpb $version"

step "Pushing by explicit refspec"
# Never --all, --mirror or --force: the public repo is one root commit on purpose.
git push origin main
git push origin "v$version"

step "GitHub Release"
# A pushed tag is not a Release; this is the step that used to be forgotten.
attachments="$(mktemp -d)"
trap 'rm -rf "$attachments"' EXIT
changelog_section >"$attachments/notes.md"
cp "$apk" "$attachments/gpb-$version.apk"
gh release create "v$version" --title "gpb $version" --notes-file "$attachments/notes.md" --verify-tag \
  "$attachments/gpb-$version.apk"
gh release list --limit 5

step "Image (linux/amd64: Google ships Chrome for Linux on that architecture only)"
docker buildx build --platform linux/amd64 -t "$image:$version" -t "$image:latest" --push .
# Read whole before grepping: grep -q exits at the first match, and under pipefail the SIGPIPE
# that leaves imagetools with fails a check that passed (0.4.0).
manifest=$(docker buildx imagetools inspect "$image:$version")
grep -q 'linux/amd64' <<<"$manifest" || fail "$image:$version was pushed without a linux/amd64 manifest"

echo
echo "Released gpb $version. The box still runs the previous image until its Image= line moves."
