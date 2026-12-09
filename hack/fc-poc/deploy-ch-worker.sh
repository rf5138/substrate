#!/usr/bin/env bash
# Switch the kind cluster's counter-microvm demo back to the stock Cloud Hypervisor worker
# (the inverse of deploy-fc-worker.sh): drop the Firecracker base image override, redeploy.
set -euo pipefail
REPO=$(cd "$(dirname "$0")/../.." && pwd)
export PATH=/usr/local/go/bin:/root/go/bin:/usr/local/bin:$PATH
export ATE_INSTALL_KIND=true
cd "$REPO"
template_status() {
  echo "=== actor template and golden actor state" >&2
  kubectl ate get actor-template counter-microvm -a ate-demo-counter-microvm -o yaml >&2 || true
  kubectl ate get actors -a ate-demo-counter-microvm -o yaml 2>&1 | head -n 80 >&2 || true
}

sed -i '/cmd\/ateworker-microvm: localhost:5001\/fc-worker-base/d' .ko.yaml

# The old golden snapshot is in Firecracker's format.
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
kubectl get workerpools -A
