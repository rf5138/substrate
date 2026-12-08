#!/usr/bin/env bash
# Switch the counter-microvm demo to the Firecracker worker with a containerd guest:
# the Kata guest image with kata-agent replaced by ate-guest-agent, plus stock
# containerd and runc. The worker and kernel are unchanged.
#
# Run as root from the repo on the PoC host, after hack/fc-poc/setup-*.sh.
# Switch back with hack/fc-poc/deploy-fc-worker.sh.
set -euo pipefail
REPO=$(cd "$(dirname "$0")/../.." && pwd)
export PATH=/usr/local/go/bin:/root/go/bin:/usr/local/bin:$PATH
export ATE_INSTALL_KIND=true
CONTAINERD_VERSION=${CONTAINERD_VERSION:-2.4.3}
RUNC_VERSION=${RUNC_VERSION:-1.6.0}
WORK=${WORK:-/opt/cg-poc}
SC_NAME=microvm-containerd
cd "$REPO"
mkdir -p "$WORK"

# The Firecracker worker image has to be in place first.
if ! grep -q 'cmd/ateworker-microvm: localhost:5001/fc-worker-base' .ko.yaml; then
  hack/fc-poc/deploy-fc-worker.sh
fi

echo "=== building ate-guest-agent"
(cd hack/cg-poc/guest-agent && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o "$WORK/ate-guest-agent" .)

echo "=== fetching containerd $CONTAINERD_VERSION and runc $RUNC_VERSION"
if [ ! -x "$WORK/bin/containerd" ]; then
  mkdir -p "$WORK/bin"
  curl -fsSL "https://github.com/containerd/containerd/releases/download/v$CONTAINERD_VERSION/containerd-static-$CONTAINERD_VERSION-linux-amd64.tar.gz" | tar -xz -C "$WORK"
fi
if [ ! -x "$WORK/bin/runc" ]; then
  curl -fsSL -o "$WORK/bin/runc" "https://github.com/opencontainers/runc/releases/download/v$RUNC_VERSION/runc.amd64"
  chmod +x "$WORK/bin/runc"
fi

echo "=== building the guest image"
KATA=bin/microvm-assets/amd64/rootfs.img
OUT=$WORK/rootfs-containerd.img
STAGE=$WORK/rootfs
MNT=$(mktemp -d)
rm -rf "$STAGE" && mkdir -p "$STAGE"
loop=$(losetup -fP --show -r "$KATA")
mount -o ro "${loop}p1" "$MNT"
cp -a "$MNT/." "$STAGE/"
umount "$MNT" && losetup -d "$loop" && rmdir "$MNT"
install -m 0755 "$WORK/ate-guest-agent" "$STAGE/usr/bin/kata-agent"
install -m 0755 "$WORK/bin/containerd" "$WORK/bin/containerd-shim-runc-v2" "$WORK/bin/runc" "$STAGE/usr/local/bin/"
install -D -m 0644 hack/cg-poc/containerd.toml "$STAGE/etc/ate-guest/containerd.toml"
mkdir -p "$STAGE/var/lib/containerd" "$STAGE/run" "$STAGE/tmp" "$STAGE/sys/fs/cgroup"

# Same partition start as the Kata image, sized to the new contents.
start=$(sfdisk -J "$KATA" | jq '.partitiontable.partitions[0].start')
content=$(du -sb "$STAGE" | cut -f1)
part=$(( (content * 13 / 10 + (64 << 20)) / 1048576 * 1048576 ))
rm -f "$OUT"
dd if="$KATA" of="$OUT" bs=512 count="$start" status=none
truncate -s $(( start * 512 + part )) "$OUT"
echo "start=$start, type=83" | sfdisk -q --wipe=never "$OUT"
loop=$(losetup -fP --show "$OUT")
mkfs.ext4 -q -F -d "$STAGE" "${loop}p1"
losetup -d "$loop"
SHA=$(sha256sum "$OUT" | cut -d' ' -f1)
echo "guest image $OUT: $(du -h --apparent-size "$OUT" | cut -f1), contents $((content >> 20)) MiB, sha256 $SHA"
echo "kata image   $KATA: $(du -h --apparent-size "$KATA" | cut -f1)"

echo "=== uploading the image to rustfs"
node=$(kubectl get pod -n ate-system -l app=rustfs -o jsonpath='{.items[0].spec.nodeName}')
ip=$(kubectl get svc -n ate-system rustfs -o jsonpath='{.spec.clusterIP}')
docker run --rm -i --network "container:$node" \
  -e AWS_ACCESS_KEY_ID=rustfsadmin -e AWS_SECRET_ACCESS_KEY=rustfsadmin -e AWS_REGION=us-east-1 \
  -e AWS_ENDPOINT_URL="http://$ip:9000" \
  amazon/aws-cli:2.38.5@sha256:c8156a0e74e13929a42d7e60f0d4e14e7d28d980cd21822505d4bff80e5460c1 s3 cp - "s3://ate-snapshots/microvm-assets/amd64/$SHA" <"$OUT"

echo "=== SandboxConfig $SC_NAME (microvm with the containerd guest image)"
kubectl get sandboxconfig microvm -o json | jq --arg sha "$SHA" --arg name "$SC_NAME" '
  {apiVersion, kind, metadata: {name: $name}, spec}
  | .spec.versions |= map(.assets.amd64["kata-image"] |= {url: (.url | sub("[0-9a-f]{64}$"; $sha)), sha256: $sha})' |
  kubectl apply -f -

echo "=== redeploying the demo on $SC_NAME"
TMPL=demos/counter/counter-microvm.yaml.tmpl
cp "$TMPL" "$WORK/counter-microvm.yaml.tmpl.orig"
trap 'cp "$WORK/counter-microvm.yaml.tmpl.orig" "$TMPL"' EXIT
sed -i "s/^\(\s*name: \)microvm$/\1$SC_NAME/" "$TMPL"
grep -q "name: $SC_NAME" "$TMPL" || { echo "could not point $TMPL at $SC_NAME" >&2; exit 1; }
go run ./cmd/ate-setup delete demo counter-microvm || true
go run ./cmd/ate-setup deploy demo counter-microvm
kubectl get workerpools -A
kubectl ate get actor-templates -a ate-demo-counter-microvm
for pod in $(kubectl get pods -n ate-demo-counter-microvm -o name); do
  kubectl logs -n ate-demo-counter-microvm "$pod" --all-containers 2>/dev/null \
    | grep -E "Firecracker boot phases|Firecracker snapshot sizes|level\":\"ERROR" | tail -n 4 || true
done
