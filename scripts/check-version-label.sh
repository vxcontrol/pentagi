#!/bin/sh
# Fails unless every linux image of the index REF carries com.pentagi.version=LABEL. A pipeline
# runs it before it moves a tag: the update server refuses a build whose label disagrees with
# its tag, so a mismatch caught here is a release that would otherwise reach no client.
#
# Usage: scripts/check-version-label.sh REF LABEL     (REF: repository:tag or repository@digest)
set -eu

ref="$1"
want="$2"
case "$ref" in
    *@*) repo="${ref%@*}" ;;
    *) repo="${ref%:*}" ;;
esac

# Attestation manifests carry the platform unknown/unknown and are skipped. An index that
# cannot be read lists no digest, and the count below fails it.
count=0
for digest in $(docker buildx imagetools inspect --raw "$ref" |
    jq -r '.manifests[]? | select(.platform.os == "linux") | .digest'); do
    got="$(docker buildx imagetools inspect --format '{{json .Image}}' "$repo@$digest" |
        jq -r '.config.Labels["com.pentagi.version"] // ""')"
    if [ "$got" != "$want" ]; then
        echo "check-version-label: $repo@$digest is labelled '$got', expected '$want'" >&2
        exit 1
    fi
    count=$((count + 1))
done

if [ "$count" -eq 0 ]; then
    echo "check-version-label: $ref holds no linux image" >&2
    exit 1
fi
echo "check-version-label: the $count linux images of $ref are labelled $want"
