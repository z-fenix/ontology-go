#!/usr/bin/env bash
# Follows docs/offline-installation.md with a package from build.sh, in a k3s cluster that cannot reach the internet:
#
#   deploy/offline/test.sh PACKAGE.tar
#
# The cluster is the container NAME (ontology-offline-test). KEEP=1 leaves it running for a look around.
set -euo pipefail

package=$(realpath "${1:?usage: test.sh PACKAGE.tar}")
guide=$(realpath "$(dirname "$0")/../../docs/offline-installation.md")
name=${NAME:-ontology-offline-test}
k3s=rancher/k3s:v1.37.4-k3s1
# The images that k3s itself runs, from the same release, and the checksum from its sha256sum-amd64.txt.
system=https://github.com/k3s-io/k3s/releases/download/v1.37.4%2Bk3s1/k3s-airgap-images-amd64.tar.zst
system_sum=9bd1081c012605c23abab108706f6b6e6a21901018c7525ae189893dbfe7dc08
tools=alpine/helm:4.3.3 # with bash and curl

# k3s makes the kernel load br_netfilter, and it stays loaded. From then on the firewall rules of this machine also apply
# inside every Docker network. With a transparent proxy on the machine that cuts off all other containers from each other.
# k3s also sets vm.overcommit_memory, kernel.panic and kernel.panic_on_oops, which are not confined to its container.
if [[ ! -e /sys/module/br_netfilter && -z ${CI:-} && -z ${LOAD_BR_NETFILTER:-} ]]; then
  echo "This test makes the kernel load br_netfilter and changes kernel settings. That can disturb the other containers of" >&2
  echo "this machine until it is restarted. Use a virtual machine, or set LOAD_BR_NETFILTER=1 if nothing else runs here." >&2
  exit 1
fi
if docker container inspect "$name" >/dev/null 2>&1; then
  echo "the container $name exists already: remove it, or set NAME" >&2
  exit 1
fi
work=$(mktemp -d)

finish() {
  status=$?
  if [[ $status -ne 0 ]]; then
    docker exec "$name" kubectl get pods -A -o wide || true
    docker exec "$name" kubectl get events -A --field-selector type=Warning --sort-by .lastTimestamp | tail -40 || true
    docker exec "$name" sh -c 'for pod in $(kubectl get pods -n ontology -o name); do echo "== $pod"; kubectl logs -n ontology "$pod" --all-containers --tail 8; done' || true
  fi
  if [[ -z ${KEEP:-} ]]; then
    docker rm -f -v "$name" >/dev/null 2>&1 || true
    rm -rf "${work:?}"
  fi
  exit "$status"
}
trap finish EXIT

curl -fsSL --retry 3 -o "$work/system.tar.zst" "$system"
sha256sum -c <<<"$system_sum  $work/system.tar.zst"
for image in "$k3s" "$tools"; do
  docker image inspect "$image" >/dev/null 2>&1 || docker pull -q --platform linux/amd64 "$image"
done

# Without a network of Docker there is no way out, not even through a proxy of this machine. k3s wants an interface with
# a default route all the same, see "Air-Gap Install" in its documentation.
docker run -d --name "$name" --network none --privileged --tmpfs /run --tmpfs /var/run \
  -v "$work/system.tar.zst:/var/lib/rancher/k3s/agent/images/system.tar.zst:ro" -v /run/k3s -v /etc/rancher/k3s --entrypoint sh "$k3s" -c '
    ip link add nowhere type dummy && ip link set nowhere up && ip addr add 203.0.113.254/31 dev nowhere &&
    ip route add default via 203.0.113.255 && exec k3s server --disable traefik,metrics-server,servicelb --disable-helm-controller' >/dev/null

# The machine on which the guide is followed: the node, with the tools that the guide asks for.
run() {
  docker run --rm -i --network "container:$name" --volumes-from "$name" -v "$package:/install/$(basename "$package"):ro" -w /install \
    -v "$work/k3s:/opt/k3s:ro" -v "$work/bin/k3s:/usr/local/bin/k3s:ro" -v "$work/bin/kubectl:/usr/local/bin/kubectl:ro" \
    -e KUBECONFIG=/install/kubeconfig --entrypoint bash "$tools" "$@"
}
mkdir "$work/bin"
docker cp -q "$name:/bin/k3s" "$work/k3s"
# The image has only the inner program of k3s, which looks at its name to know which tool it is.
printf '#!/bin/bash\ntool=$1\nshift\nexec -a "$tool" /opt/k3s "$@"\n' >"$work/bin/k3s"
printf '#!/bin/sh\nexec k3s kubectl "$@"\n' >"$work/bin/kubectl"
chmod +x "$work/bin/k3s" "$work/bin/kubectl"
timeout 180 docker exec "$name" sh -c 'until kubectl wait --for condition=Ready node --all --timeout 5s >/dev/null 2>&1; do sleep 1; done'

if run -c 'curl -s -m 5 -o /dev/null https://ghcr.io || curl -s -m 5 -o /dev/null http://1.1.1.1'; then
  echo "the cluster can reach the internet, so this proves nothing" >&2
  exit 1
fi

{
  echo 'set -euo pipefail; cp /etc/rancher/k3s/k3s.yaml kubeconfig; PS4="+ "; set -x'
  awk '/^```bash$/ {inside=1; next} /^```$/ {inside=0} inside' "$guide"
  cat <<'CHECK'
kill $(jobs -p)
# What the guide leaves to the browser: the console gets its addresses from the chart.
kubectl port-forward service/ontology-web-console 18090:80 >/dev/null &
until curl -sf http://127.0.0.1:18090/config.js >config.js; do sleep 1; done
grep https://iam.ontology.internal config.js
curl -sSf http://127.0.0.1:18090/ | grep -q '/config.js'
# Users can sign in from the address of the console: iam sends them on, instead of rejecting the address.
[[ $(curl -s -o /dev/null -w '%{http_code}' -G http://127.0.0.1:18090/iam/oauth/authorize -d response_type=code -d client_id=ontology-console \
  -d code_challenge=E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM -d code_challenge_method=S256 \
  --data-urlencode redirect_uri=https://console.ontology.internal/auth/callback) == 302 ]]
# Everything runs, and from the images of the package.
kubectl wait --for condition=Ready pod --all --field-selector status.phase!=Succeeded --timeout 5m
kubectl get pods -o jsonpath='{range .items[*]}{range .spec.containers[*]}{.image}{"\n"}{end}{end}' | sort -u >used.txt
[[ -s used.txt && -z $(grep -vxFf images.txt used.txt) ]]
echo "the guide works"
CHECK
} >"$work/guide.sh"
start=$SECONDS
run -s <"$work/guide.sh"
echo "installed without internet in $((SECONDS - start)) s"
