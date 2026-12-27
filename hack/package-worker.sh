#!/usr/bin/env bash
# Packages the worker chart of a release tag, such as v1.2.3, into the current directory.
# Charts in Git don't carry the release's version. Each chart, including the
# bundled ones, picks its images by its own version, so all of them are stamped.
set -euo pipefail

tag=${1:?usage: hack/package-worker.sh TAG}
if [[ ! $tag =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  echo "$tag is not a release tag like v1.2.3" >&2
  exit 1
fi

root=$(CDPATH= cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
dir=$(mktemp -d "${TMPDIR:-/tmp}/agentz-worker.XXXXXX")
trap 'rm -rf "$dir"' EXIT

charts=(deploy/worker deploy/helm/charts/manager deploy/helm/charts/gateway)
git -C "$root" archive "refs/tags/$tag" "${charts[@]}" | tar -x -C "$dir"
for chart in "${charts[@]}"; do
  sed -i.bak -E "s/^( *)(version|appVersion): .*/\1\2: ${tag#v}/" "$dir/$chart/Chart.yaml"
  rm "$dir/$chart/Chart.yaml.bak"
done

helm dependency build --skip-refresh "$dir/deploy/worker" >/dev/null
helm package "$dir/deploy/worker"
