#!/usr/bin/env bash
# Name the product's current and previous release tags for GoReleaser, as two lines:
#
#   current=vX.Y.Z
#   previous=vX.Y.Z
#
# release.yml hands them to the two steps that build with the full configuration, as
# GORELEASER_CURRENT_TAG and GORELEASER_PREVIOUS_TAG. Left to itself GoReleaser takes the
# nearest tag of any name. The WitSelf app's witself-ios-* tags live on the same commits:
# on a commit that carries one, GoReleaser takes it as the release's tag, and after one it
# takes it as the previous tag, so the release notes would begin at the last app beta.
#
# usage: goreleaser-product-tags.sh EVENT REF_TYPE REF_NAME
#   the workflow's github.event_name, github.ref_type and github.ref_name:
#   push tag vX.Y.Z      a release: the pushed tag is the current tag and must be on HEAD
#   workflow_dispatch    a manual snapshot: the nearest product tag at or before HEAD
#
# It reads the repository of the current directory, prints both lines or nothing, and
# fails rather than print an empty value.
set -euo pipefail

die() { printf 'goreleaser-product-tags: FAIL %s\n' "$1" >&2; exit 1; }

product_tag() { [[ "$1" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; }

# The nearest product tag at or before a commit. git is asked for the nearest tag that begins
# like one, which already passes over the app's tags; a name that is not exactly a product tag
# (a prerelease, say) is excluded by name and git is asked again. --tags, because most product
# tags are not annotated.
#
# git excludes a tag by the name of its ref but prints the name inside an annotated tag, and
# the two differ once a tag has been renamed (git tag NEW OLD; git tag -d OLD). Such a name
# cannot be excluded, so git would print it for ever: a name seen twice ends the search.
nearest_product_tag() {
  local tag seen=$'\n'
  local -a excluded=()
  while :; do
    tag=$(git describe --tags --abbrev=0 --match 'v[0-9]*' ${excluded[@]+"${excluded[@]}"} "$1" 2>/dev/null) || return 1
    if product_tag "$tag"; then printf '%s\n' "$tag"; return 0; fi
    case "$seen" in
      *$'\n'"$tag"$'\n'*)
        printf 'goreleaser-product-tags: git names a tag %s that no tag is called (a renamed tag)\n' "$tag" >&2
        return 1
        ;;
    esac
    seen+="$tag"$'\n'
    excluded+=(--exclude "$tag")
  done
}

[ "$#" -ge 1 ] || die 'usage: goreleaser-product-tags.sh EVENT REF_TYPE REF_NAME'
event=$1 ref_type=${2-} ref_name=${3-}

head=$(git rev-parse --verify --quiet 'HEAD^{commit}') || die 'cannot read HEAD'

case "$event" in
  push)
    [ "$ref_type" = tag ] || die 'a push run must be for a tag'
    product_tag "$ref_name" || die 'the pushed tag is not a product tag (vX.Y.Z)'
    current=$ref_name
    tagged=$(git rev-parse --verify --quiet "refs/tags/$current^{commit}") || die "tag $current is not in this checkout"
    [ "$tagged" = "$head" ] || die "tag $current is not on HEAD"
    ;;
  workflow_dispatch)
    current=$(nearest_product_tag "$head") || die 'no product tag at or before HEAD'
    ;;
  *) die 'EVENT must be push or workflow_dispatch' ;;
esac

parent=$(git rev-parse --verify --quiet "refs/tags/$current^{commit}^") || die "no commit before tag $current"
previous=$(nearest_product_tag "$parent") || die "no product tag before $current"

printf 'current=%s\nprevious=%s\n' "$current" "$previous"
