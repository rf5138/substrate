#!/usr/bin/env bash
# Switch the kind cluster's counter-microvm demo to the Firecracker worker:
# build the worker base image, point ko at it, redeploy the control plane (for the
# worker's SYS_CHROOT capability) and the demo (fresh golden snapshot on Firecracker).
set -euo pipefail
REPO=$(cd "$(dirname "$0")/../.." && pwd)
export PATH=/usr/local/go/bin:/root/go/bin:/usr/local/bin:$PATH
export ATE_INSTALL_KIND=true
BASE=localhost:5001/fc-worker-base:latest
cd "$REPO"
template_status() {
  echo "=== actor template and golden actor state" >&2
  kubectl ate get actor-template counter-microvm -a ate-demo-counter-microvm -o yaml >&2 || true
  kubectl ate get actors -a ate-demo-counter-microvm -o yaml 2>&1 | head -n 80 >&2 || true
}

ctx=$(mktemp -d)
cp hack/fc-poc/Dockerfile.worker-base "$ctx/Dockerfile"
# The 1.18 backport of snapshot overrides (hack/fc-poc/build-firecracker-main.sh).
cp "${FC_BIN:-/opt/fc-poc/firecracker-main}" "$ctx/firecracker"
# PREWARM=1: the worker reads each snapshot's memory file into the page cache before loading it.
if [ "${PREWARM:-0}" = 1 ]; then echo "ENV ATE_MICROVM_FC_PREWARM_MEM=1" >>"$ctx/Dockerfile"; fi
docker build -q -t "$BASE" "$ctx" && docker push -q "$BASE"
rm -rf "$ctx"

if ! grep -q 'cmd/ateworker-microvm: localhost:5001/fc-worker-base' .ko.yaml; then
  sed -i "/^baseImageOverrides:/a\\  go.ate.dev/substrate/cmd/ateworker-microvm: $BASE" .ko.yaml
fi

# The old golden snapshot is in Cloud Hypervisor's format.
# Delete the template while its atespace still exists, so the golden snapshot is
# rebuilt on this VMM. ate-setup delete demo leaves the template behind.
# Right after the host starts, the API server may not answer yet, and both deletes
# below would then skip silently. Wait until it does.
kubectl rollout status deployment/ate-api-server -n ate-system --timeout=300s
for i in $(seq 60); do
  kubectl ate get actor-templates -a ate-demo-counter-microvm >/dev/null 2>&1 && break
  [ "$i" = 60 ] && { echo "!!! the ate API is not answering" >&2; exit 1; }
  sleep 5
done
echo "=== before delete"; template_status
if kubectl ate get actor-template counter-microvm -a ate-demo-counter-microvm >/dev/null 2>&1; then
  kubectl ate delete actor-template counter-microvm -a ate-demo-counter-microvm
  for _ in $(seq 60); do kubectl ate get actor-template counter-microvm -a ate-demo-counter-microvm >/dev/null 2>&1 || break; sleep 2; done
  if kubectl ate get actor-template counter-microvm -a ate-demo-counter-microvm >/dev/null 2>&1; then
    echo "!!! actor template counter-microvm is still there after delete" >&2; template_status; exit 1
  fi
fi
go run ./cmd/ate-setup delete demo counter-microvm || true
go run ./cmd/ate-setup deploy ate-system --credential-provider='{"name":"k8s.io"}' \
  --ingress-allowed-spiffe-ids=spiffe://cluster.local/ns/ate-system/sa/atenet-client
deploylog=$(mktemp)
go run ./cmd/ate-setup deploy demo counter-microvm 2>&1 | tee "$deploylog"
if grep -q "already exists; keeping it" "$deploylog"; then
  echo "!!! the old actor template was kept, so its golden snapshot may be from the other VMM" >&2; template_status; exit 1
fi
echo "=== worker pools and templates"
kubectl get workerpools -A
kubectl ate get actor-templates -a ate-demo-counter-microvm
echo "=== Firecracker phases from the workers"
for pod in $(kubectl get pods -n ate-demo-counter-microvm -o name); do
  kubectl logs -n ate-demo-counter-microvm "$pod" --all-containers 2>/dev/null \
    | grep -E "Firecracker boot phases|Checkpoint timing breakdown|level\":\"ERROR" | tail -n 4 || true
done
