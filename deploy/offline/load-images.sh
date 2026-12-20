#!/usr/bin/env bash
# Makes the images of the package available to a cluster without internet:
#
#   load-images.sh                        into containerd of this machine; run it on every node
#   load-images.sh --registry HOST[/PATH] into your own registry, with Docker; run it once, and install the charts with
#                                         --set imageRegistry=HOST[/PATH]
set -euo pipefail

cd "$(dirname "$0")"
mapfile -t images <images.txt

case "${1:-}" in
"")
  if command -v k3s >/dev/null; then
    ctr=(k3s ctr)
  else
    ctr=(ctr --namespace k8s.io)
  fi
  "${ctr[@]}" images import images.tar.zst
  present=$("${ctr[@]}" images ls -q)
  for image in "${images[@]}"; do
    # containerd writes out the registry of images from Docker Hub.
    [[ ${image%%/*} == *.* ]] || image=docker.io/$image
    grep -qxF "$image" <<<"$present" || { echo "missing after the import: $image" >&2; exit 1; }
  done
  ;;
--registry)
  registry=${2:?usage: load-images.sh --registry HOST[/PATH]}
  docker load -q -i images.tar.zst
  for image in "${images[@]}"; do
    path=$image
    [[ ${image%%/*} == *.* ]] && path=${image#*/}
    docker tag "$image" "${registry%/}/$path"
    docker push -q "${registry%/}/$path"
  done
  ;;
*)
  sed -n '2,6s/^# \{0,1\}//p' "$0" >&2
  exit 2
  ;;
esac
echo "${#images[@]} images are available."
