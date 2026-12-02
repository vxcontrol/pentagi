#!/bin/sh
# What one pipeline run publishes to vxcontrol/pentagi, for both editions: the version the
# image is stamped with and the Docker tags it may move. GitHub Actions asks for the Community
# Edition, GitLab CI for the Enterprise Edition; each evals the answer before the build, for
# the stamp, and again just before it pushes tags, after fetching the main branch and the
# tags, so that a tag or a commit that arrived during the build decides who moves latest.
#
# Usage: scripts/docker-tags.sh EDITION REF_TYPE REF_NAME
#   EDITION   ce or ee
#   REF_TYPE  tag or branch
#   REF_NAME  the release tag (vX.Y.Z) or the branch the run builds; only the main branch of
#             the edition publishes, and nightly is pushed by hand
#
# Prints shell assignments: kind (release, latest or none), version, revision, label
# (the com.pentagi.version the image must carry), release_tags and moving_tags. A tag a guard
# holds back is named on stderr with the reason. Capture the answer before eval
# (plan="$(scripts/docker-tags.sh ...)"; eval "$plan"): eval "$(...)" would lose the exit
# status of a refusal.
set -eu

edition="$1"
ref_type="$2"
ref_name="$3"

tag_re='^v[0-9]+\.[0-9]+\.[0-9]+$'
case "$edition" in
    ce) branch=main latest='latest latest-ce' ;;
    ee) branch=master latest='latest-ee' ;;
    *)
        echo "docker-tags: unknown edition '$edition'" >&2
        exit 2
        ;;
esac

# The highest release tag among those GLOB lists.
highest() {
    git tag --list --sort=-v:refname "$1" | grep -E "$tag_re" | head -n 1
}

tip="$(git rev-parse --verify --quiet "refs/remotes/origin/$branch^{commit}" || true)"
head="$(git rev-parse HEAD)"

if [ "$ref_type" = tag ]; then
    if ! printf '%s\n' "$ref_name" | grep -Eq "$tag_re"; then
        echo "docker-tags: '$ref_name' is not a release tag" >&2
        exit 1
    fi
    kind=release
    PENTAGI_RELEASE_TAG="$ref_name"
elif [ "$ref_name" = "$branch" ]; then
    kind=latest
    PENTAGI_RELEASE_TAG=""
else
    kind=none
    PENTAGI_RELEASE_TAG=""
fi

PENTAGI_EDITION="$edition"
. "$(dirname "$0")/version.sh" > /dev/null

release_tags=""
moving_tags=""
case "$kind" in
    release)
        major="${PACKAGE_VER%%.*}"
        minor="${PACKAGE_VER#*.}"
        minor="${minor%%.*}"
        release_tags="$PACKAGE_VER-$edition"
        if [ "$(highest "v$major.$minor.*")" = "$ref_name" ]; then
            release_tags="$release_tags $major.$minor-$edition"
        fi
        if [ "$(highest "v$major.*")" = "$ref_name" ]; then
            release_tags="$release_tags $major-$edition"
        fi
        if [ "$(highest 'v*')" != "$ref_name" ]; then
            echo "docker-tags: $ref_name is not the highest release; $latest stay" >&2
        elif [ "$(git rev-parse "refs/tags/$ref_name^{commit}")" != "$tip" ]; then
            echo "docker-tags: $ref_name is not the tip of $branch; $latest stay" >&2
        else
            moving_tags="$latest"
        fi
        ;;
    latest)
        # Only the highest release moves latest from its own run; a lower one marking this
        # commit leaves it to this run.
        top="$(highest 'v*')"
        if [ "$head" != "$tip" ]; then
            echo "docker-tags: $head is not the tip of $branch; $latest stay" >&2
        elif [ -n "$top" ] && git tag --points-at HEAD | grep -Fqx "$top"; then
            echo "docker-tags: $top marks this commit, and its own run moves $latest" >&2
        else
            moving_tags="$latest"
        fi
        ;;
esac

printf "kind=%s\nversion=%s\nrevision=%s\nlabel=%s\nrelease_tags='%s'\nmoving_tags='%s'\n" \
    "$kind" "$PACKAGE_VER" "$PACKAGE_REV" "$PACKAGE_VERSION_FULL" "$release_tags" "$moving_tags"
