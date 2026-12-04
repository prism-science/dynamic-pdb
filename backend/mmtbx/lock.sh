#!/usr/bin/env bash
# Regenerates conda-linux-64.lock and conda-linux-aarch64.lock from environment.yml.
# Run from anywhere; needs Docker. The lockfiles list every package by URL and md5, in the
# solver's link order, so the image installs exactly them and nothing is solved at build time.
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
micromamba_image="${MICROMAMBA_IMAGE:-mambaorg/micromamba:2.10.0-debian13-slim}"

specs=()
while IFS= read -r spec; do
  specs+=("$spec")
done < <(sed -n 's/^  - \(.*\)$/\1/p' "$here/environment.yml" | grep -v '^conda-forge$')

for platform in linux-64 linux-aarch64; do
  solved="$(docker run --rm "$micromamba_image" micromamba create --name lock \
    --platform "$platform" --channel conda-forge --override-channels \
    --dry-run --json "${specs[@]}")"
  {
    echo "# Generated from backend/mmtbx/environment.yml for $platform with micromamba 2.10.0 (conda-forge only)."
    echo "# Regenerate with backend/mmtbx/lock.sh; do not edit by hand."
    echo "@EXPLICIT"
    jq -r '.actions.LINK[] | "\(.url)#\(.md5)"' <<<"$solved"
  } >"$here/conda-$platform.lock"
  echo "wrote $here/conda-$platform.lock"
done
