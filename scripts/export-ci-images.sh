#!/usr/bin/env bash
# Use the checked-out Compose configuration for both full and reused builds.
# Never take image names, metadata or executable files from the PR artifact.
set -euo pipefail

build_revision=${1:?expected build commit}
[[ $build_revision =~ ^[0-9a-f]{40}$ ]]
test "$(git rev-parse HEAD)" = "$GITHUB_SHA"
bundle=$RUNNER_TEMP/ci-images
mkdir -p "$bundle"
./scripts/compose.sh config --format json |
    jq -e --arg build "$build_revision" --arg tree "$(git rev-parse 'HEAD^{tree}')" '{
      build_revision: $build,
      tree_sha: $tree,
      images: {
        gateway: .services.gateway.image,
        "codex-compat": .services["codex-compat"].image,
        "account-egress": .services["account-egress"].image
      }
    } | select(.images.gateway == ("codex-gateway-gateway:" + $build))' > "$bundle/bundle.json"

mapfile -t images < <(jq -er '.images[]' "$bundle/bundle.json")
test "${#images[@]}" -eq 3
for image in "${images[@]}"; do
    test "$(docker image inspect --format '{{.Os}}/{{.Architecture}}' "$image")" = linux/amd64
done
docker save "${images[@]}" | gzip -1 > "$bundle/images.tar.gz"
