#!/usr/bin/env bash
# Switch the kind cluster's counter-microvm demo back to the stock Cloud Hypervisor worker
# (the inverse of deploy-fc-worker.sh): drop the Firecracker base image override, redeploy.
set -euo pipefail
REPO=$(cd "$(dirname "$0")/../.." && pwd)
export PATH=/usr/local/go/bin:/root/go/bin:/usr/local/bin:$PATH
export ATE_INSTALL_KIND=true
cd "$REPO"

sed -i '/cmd\/ateworker-microvm: localhost:5001\/fc-worker-base/d' .ko.yaml

# The old golden snapshot is in Firecracker's format.
go run ./cmd/ate-setup delete demo counter-microvm || true
go run ./cmd/ate-setup deploy ate-system --credential-provider='{"name":"k8s.io"}' \
  --ingress-allowed-spiffe-ids=spiffe://cluster.local/ns/ate-system/sa/atenet-client
go run ./cmd/ate-setup deploy demo counter-microvm
kubectl get workerpools -A
