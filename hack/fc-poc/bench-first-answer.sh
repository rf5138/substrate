#!/usr/bin/env bash
# First-answer benchmark: how long a new actor takes to answer its first request.
# Each round creates a fresh counter-microvm actor, times create until the first
# HTTP answer through the proxy, pulls the worker's restore phases for that actor,
# and deletes it. The proxy starts before the actor exists, so its own startup is
# not in the time. Run as root on the PoC host with the worker already deployed:
#   RUNTIME=firecracker ROUNDS=30 hack/fc-poc/bench-first-answer.sh
set -euo pipefail
export PATH=/usr/local/go/bin:/root/go/bin:/usr/local/bin:$PATH
RUNTIME=${RUNTIME:?set RUNTIME to firecracker or cloud-hypervisor}
ROUNDS=${ROUNDS:-30}
AS=ate-demo-counter-microvm
PORT=${PORT:-8000}
OUT=${OUT:-first-answer-$RUNTIME.csv}
PHASES_OUT=${PHASES_OUT:-${OUT%.csv}-phases.csv}
WORK=$(mktemp -d)
trap 'kill $(jobs -p) 2>/dev/null || true; rm -rf "$WORK"' EXIT
HOST_TYPE=$(curl -s -m 2 -H "X-aws-ec2-metadata-token: $(curl -s -m 2 -X PUT -H 'X-aws-ec2-metadata-token-ttl-seconds: 60' http://169.254.169.254/latest/api/token)" http://169.254.169.254/latest/meta-data/instance-type || echo unknown)
ms() { date +%s%3N; }

echo "runtime,host_type,round,create_ms,first_answer_ms" >"$OUT"
echo "runtime,round,phase,ms" >"$PHASES_OUT"
for i in $(seq 1 "$ROUNDS"); do
  actor=fa-$(date +%H%M%S)-$i
  kubectl ate proxy actor "$actor" -a "$AS" "$PORT:80" 2>"$WORK/proxy.log" &
  proxy=$!
  until grep -q Proxying "$WORK/proxy.log"; do
    kill -0 $proxy 2>/dev/null || { cat "$WORK/proxy.log" >&2; exit 1; }
    sleep 0.05
  done

  t0=$(ms)
  kubectl ate create actor "$actor" -a "$AS" --template counter-microvm >/dev/null
  t1=$(ms)
  # The proxy resumes the actor on the first connection; retry until it answers.
  until [ "$(curl -s -o /dev/null -w '%{http_code}' -m 30 -X POST "http://127.0.0.1:$PORT/")" = 200 ]; do
    if [ $(( $(ms) - t0 )) -ge 120000 ]; then
      echo "round $i: no answer after 120 s; proxy log and worker errors:" >&2
      tail -n 20 "$WORK/proxy.log" >&2
      for pod in $(kubectl get pods -n "$AS" -o name); do
        kubectl logs -n "$AS" "$pod" --all-containers 2>/dev/null | grep -E '"level":"(ERROR|WARN)"' | tail -n 5 >&2 || true
      done
      exit 1
    fi
    sleep 0.01
  done
  t2=$(ms)
  echo "$RUNTIME,$HOST_TYPE,$i,$((t1 - t0)),$((t2 - t0))" >>"$OUT"

  # The worker's restore phases for this actor, in ms.
  for pod in $(kubectl get pods -n "$AS" -o name); do
    kubectl logs -n "$AS" "$pod" --all-containers 2>/dev/null | grep '"Restore timing breakdown"' || true
  done | jq -r --arg a "$actor" --arg rt "$RUNTIME" --arg i "$i" '
      select(."ate.actor.name" == $a) | to_entries[]
      | select(.key | startswith("ateworker.actor.restore.duration."))
      | [$rt, $i, (.key | ltrimstr("ateworker.actor.restore.duration.")), ((.value * 1000) | round)] | @csv' \
    | tr -d '"' >>"$PHASES_OUT" || true

  kill $proxy 2>/dev/null || true
  wait $proxy 2>/dev/null || true
  kubectl ate delete actor "$actor" -a "$AS" >/dev/null
  # Wait for the worker to be free again before the next round.
  for _ in $(seq 300); do kubectl ate get actor "$actor" -a "$AS" >/dev/null 2>&1 || break; sleep 0.2; done
  echo "round $i/$ROUNDS: create $((t1 - t0)) ms, first answer $((t2 - t0)) ms"
done
echo "wrote $OUT and $PHASES_OUT"
