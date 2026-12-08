#!/usr/bin/env bash
# Suspend/resume benchmark for the counter-microvm actor. One CSV row per round.
# Run once per runtime (deploy that runtime's worker first), as root on the PoC host:
#   RUNTIME=firecracker ROUNDS=50 ./bench-suspend-resume.sh
#   RUNTIME=cloud-hypervisor ROUNDS=50 ./bench-suspend-resume.sh
set -euo pipefail
export PATH=/usr/local/go/bin:/root/go/bin:/usr/local/bin:$PATH
RUNTIME=${RUNTIME:?set RUNTIME to firecracker or cloud-hypervisor}
ROUNDS=${ROUNDS:-50}
AS=ate-demo-counter-microvm
ACTOR=${ACTOR:-bench-$(date +%H%M%S)}
PORT=${PORT:-8000}
HOST_TYPE=$(curl -s -m 2 -H "X-aws-ec2-metadata-token: $(curl -s -m 2 -X PUT -H 'X-aws-ec2-metadata-token-ttl-seconds: 60' http://169.254.169.254/latest/api/token)" http://169.254.169.254/latest/meta-data/instance-type || echo unknown)
OUT=${OUT:-bench-${RUNTIME}-${HOST_TYPE}-$(date +%Y%m%d-%H%M%S).csv}
BODY=$(mktemp)
ms() { date +%s%3N; }
req_ms() { curl -s -o "$BODY" -w '%{time_total}' -X POST "http://127.0.0.1:$PORT/" | awk '{printf "%d", $1*1000}'; }

kubectl ate create actor "$ACTOR" -a "$AS" --template counter-microvm >/dev/null
kubectl ate proxy actor "$ACTOR" -a "$AS" >"$BODY.proxy.log" 2>&1 &
PROXY=$!
trap 'kill $PROXY 2>/dev/null || true; rm -f "$BODY" "$BODY.proxy.log"' EXIT
until curl -s -o /dev/null "http://127.0.0.1:$PORT/" 2>/dev/null; do sleep 0.2; done
req_ms >/dev/null
first=$(cat "$BODY")

echo "runtime,host_type,round,suspend_ms,resume_ms,request_after_resume_ms,counter" >"$OUT"
for i in $(seq 1 "$ROUNDS"); do
  t=$(ms); kubectl ate suspend actor "$ACTOR" -a "$AS" >/dev/null; s=$(( $(ms) - t ))
  t=$(ms); kubectl ate resume actor "$ACTOR" -a "$AS" >/dev/null; r=$(( $(ms) - t ))
  q=$(req_ms)
  echo "$RUNTIME,$HOST_TYPE,$i,$s,$r,$q,$(tr -d '\n,' <"$BODY")" >>"$OUT"
  echo "round $i/$ROUNDS: suspend ${s} ms, resume ${r} ms, request ${q} ms"
done

echo "first answer before round 1: $first"
echo "last answer: $(cat "$BODY") (should be $ROUNDS higher than the first)"
echo "wrote $OUT"
