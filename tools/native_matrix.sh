#!/usr/bin/env bash
# Prints the Ceph versions to test as a JSON array of release, version and
# image for the native workflow. Run from the repository root:
#
#	tools/native_matrix.sh all
#	tools/native_matrix.sh squid 20.2.6
#
# A release name selects its image in integration/releases.json. A version
# selects that tag of the official repository, for example to try a patch
# version before pinning it. Its digest is looked up, which needs docker buildx
# and network access, so that every job of one run tests the same image.
set -euo pipefail

releases=integration/releases.json
die() {
	echo "native_matrix: $*" >&2
	exit 1
}

(($#)) || die "name a release, a version or all"
if [[ "$*" == all ]]; then
	mapfile -t names < <(jq -r '.[].name' "$releases")
	set -- "${names[@]}"
fi

rows=()
for want; do
	if [[ "$want" =~ ^([0-9]+)\.[0-9]+\.[0-9]+$ ]]; then
		name=$(jq -r --argjson n "${BASH_REMATCH[1]}" '.[] | select(.number == $n) | .name' "$releases")
		[[ -n "$name" ]] || die "$want belongs to no release in $releases"
		image=quay.io/ceph/ceph:v$want
		pinned=$(jq -r --arg i "$image@" '.[] | select(.image | startswith($i)) | .image' "$releases")
		if [[ -n "$pinned" ]]; then
			image=$pinned
		else
			digest=$(docker buildx imagetools inspect "$image" --format '{{.Manifest.Digest}}') || die "no image $image"
			[[ "$digest" =~ ^sha256:[0-9a-f]{64}$ ]] || die "digest of $image: $digest"
			image+=@$digest
		fi
	else
		name=$want
		image=$(jq -r --arg n "$want" '.[] | select(.name == $n) | .image' "$releases")
		[[ -n "$image" ]] || die "unknown release $want"
	fi
	version=${image#*:v}
	rows+=("$(jq -nc --arg release "$name" --arg version "${version%%@*}" --arg image "$image" '$ARGS.named')")
done
printf '%s\n' "${rows[@]}" | jq -sc 'unique_by(.image)'
