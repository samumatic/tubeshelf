#!/usr/bin/env bash
# Deletes untagged versions of a ghcr.io container package that no tag needs.
# Usage: GH_TOKEN=... [DRY_RUN=1] scripts/cleanup-images.sh <owner> <package>
#
# Any failed request stops the script before the first deletion.
set -euo pipefail

owner=$1 package=$2
api="/users/$owner/packages/container/$package/versions"
repo="$(tr '[:upper:]' '[:lower:]' <<<"$owner/$package")"

# One line per version: id, digest, number of tags, older than an hour (true/false).
# The age limit spares an image that another workflow is still pushing.
versions=$(gh api --paginate "$api?per_page=100" --jq \
  '.[] | [.id, .name, (.metadata.container.tags | length), ((.created_at | fromdateiso8601) < (now - 3600))] | @tsv')

tagged=$(awk '$3 > 0 { print $2 }' <<<"$versions")
if [ -z "$tagged" ]; then
  echo "No tagged versions found, deleting nothing." >&2
  exit 1
fi

# The platform images behind every tagged index.
registry_token=$(curl -fsS --retry 3 "https://ghcr.io/token?scope=repository:$repo:pull" | jq -er .token)
keep=""
for digest in $tagged; do
  manifest=$(curl -fsS --retry 3 -H "Authorization: Bearer $registry_token" \
    -H "Accept: application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json" \
    "https://ghcr.io/v2/$repo/manifests/$digest")
  keep+=$(jq -r '.manifests[]?.digest' <<<"$manifest")$'\n'
done

while read -r id digest tags old; do
  if [ "$tags" -gt 0 ] || [ "$old" != true ] || grep -qxF -- "$digest" <<<"$keep"; then
    continue
  fi
  echo "Deleting $digest ($id)"
  [ -n "${DRY_RUN:-}" ] || gh api --method DELETE "$api/$id"
done <<<"$versions"
