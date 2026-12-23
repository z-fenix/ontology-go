#!/usr/bin/env bash
# Builds the package that installs a release without internet, see docs/offline-installation.md:
#
#   ARCH=amd64 deploy/offline/build.sh [OUTPUT_DIRECTORY]
#   ARCH=arm64 deploy/offline/build.sh [OUTPUT_DIRECTORY]
#
# The images come from the local Docker, or from their registries when they are not there. HELM is the command to run
# Helm with.
set -euo pipefail

cd "$(dirname "$0")/../.."
read -ra helm <<<"${HELM:-helm}"
arch="${ARCH:-amd64}"
case "$arch" in
  amd64|arm64) ;;
  *) echo "unsupported ARCH=$arch (expected amd64 or arm64)" >&2; exit 1 ;;
esac
platform="linux/$arch"
charts=deploy/helm
version=$(sed -n 's/^version: //p' "$charts/ontology/Chart.yaml")
name=ontology-offline-$version-$arch
output=$(mkdir -p "${1:-dist}" && cd "${1:-dist}" && pwd)
work=$output/$name
rm -rf "$work"
mkdir -p "$work/bin" "$work/charts"

# Every image that the charts can name, whatever is turned on.
"${helm[@]}" show values "$charts/ontology" | sed 's/enabled: false/enabled: true/' >"$work/values.yaml"
{
  "${helm[@]}" template ontology "$charts/ontology" -f - --set secrets.existingSecret=any --set storage.s3.endpoint=http://any \
    --set backup.attachments.destination.endpoint=http://any --set backup.attachments.destination.bucket=any <"$work/values.yaml"
  "${helm[@]}" template dependencies "$charts/dependencies" --set existingSecret=any
} | sed -n 's/^[ -]*image: "\{0,1\}\([^" ]*\)"\{0,1\}$/\1/p' | sort -u >"$work/images.txt"
rm "$work/values.yaml"
mapfile -t images <"$work/images.txt"
for image in "${images[@]}"; do
  have="$(docker image inspect --platform "$platform" --format '{{.Architecture}}' "$image" 2>/dev/null || docker image inspect --format '{{.Architecture}}' "$image" 2>/dev/null || true)"
  if [[ "$have" != "$arch" ]]; then
    docker pull --platform "$platform" "$image"
  fi
done
docker save --platform "$platform" "${images[@]}" | zstd -q -T0 -o "$work/images.tar.zst"

for chart in ontology dependencies; do
  "${helm[@]}" package "$charts/$chart" --destination "$work/charts"
done
container=$(docker create --platform "$platform" "$(grep '/ontology:' "$work/images.txt")")
docker cp -q "$container:/usr/local/bin/ontoctl" "$work/bin/ontoctl"
docker rm "$container" >/dev/null
cp -R examples "$work/examples"
cp deploy/offline/load-images.sh "$work/"
cp docs/offline-installation.md "$work/README.md"
(cd "$work" && find . -type f ! -name SHA256SUMS | sort | xargs -d '\n' sha256sum >SHA256SUMS)

tar -C "$output" --owner=0 --group=0 -cf "$output/$name.tar" "$name"
rm -rf "$work"
(cd "$output" && sha256sum "$name.tar" >"$name.tar.sha256")
echo "$output/$name.tar"
