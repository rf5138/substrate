#!/usr/bin/env bash
# Run the suspend/resume benchmark on the PoC host over SSM, from your own terminal.
# Starts the instance, checks out BRANCH, runs ROUNDS rounds on each runtime in
# RUNTIMES, copies the CSVs back, plots them, and stops the instance.
# Uses your AWS CLI setup (AWS_PROFILE, AWS_REGION) and needs jq.
#   INSTANCE=i-0123456789abcdef0 hack/fc-poc/run-bench-over-ssm.sh
set -euo pipefail
INSTANCE=${INSTANCE:?set INSTANCE to the PoC host instance id}
ROUNDS=${ROUNDS:-50}
HERE=$(cd "$(dirname "$0")" && pwd)
OUT=${OUT:-$HERE/../bench-results/$(date +%Y%m%d-%H%M%S)}
mkdir -p "$OUT"

aws ec2 start-instances --instance-ids "$INSTANCE" >/dev/null
aws ec2 wait instance-running --instance-ids "$INSTANCE"
echo "waiting for SSM on $INSTANCE"
until [ "$(aws ssm describe-instance-information --filters Key=InstanceIds,Values="$INSTANCE" \
  --query 'InstanceInformationList[0].PingStatus' --output text 2>/dev/null)" = Online ]; do sleep 10; done

# Runs a shell snippet on the host as root and prints its stdout. Fails if the command fails.
remote() {
  local id status
  id=$(aws ssm send-command --instance-ids "$INSTANCE" --document-name AWS-RunShellScript \
    --timeout-seconds 3600 --parameters "$(jq -n --arg c "$1" '{commands:[$c],executionTimeout:["3600"]}')" \
    --query Command.CommandId --output text)
  while :; do
    status=$(aws ssm get-command-invocation --command-id "$id" --instance-id "$INSTANCE" --query Status --output text 2>/dev/null || echo Pending)
    case $status in Pending|InProgress|Delayed) sleep 5 ;; *) break ;; esac
  done
  aws ssm get-command-invocation --command-id "$id" --instance-id "$INSTANCE" --query StandardOutputContent --output text
  if [ "$status" != Success ]; then
    aws ssm get-command-invocation --command-id "$id" --instance-id "$INSTANCE" --query StandardErrorContent --output text >&2
    echo "remote command $status" >&2; return 1
  fi
}

BRANCH=${BRANCH:-containerd-guest-poc}
FORK=${FORK:-https://github.com/rf5138/substrate.git}
# SSM runs as root without HOME set, so kubectl can't find /root/.kube/config on its own.
REPO_CMD='export HOME=/root KUBECONFIG=/root/.kube/config; cd $(dirname $(dirname $(dirname $(find / -xdev -maxdepth 5 -path "*/hack/fc-poc/ch-baseline.sh" -print -quit))))'

trap 'echo "stopping $INSTANCE"; aws ec2 stop-instances --instance-ids "$INSTANCE" >/dev/null' EXIT

# Bring the kind node containers back after the start, then wait for the API server.
remote "$REPO_CMD; export PATH=/usr/local/go/bin:/root/go/bin:/usr/local/bin:\$PATH; docker ps -aq --filter label=io.x-k8s.kind.cluster | xargs -r docker start >/dev/null; for i in \$(seq 60); do kubectl get nodes >/dev/null 2>&1 && break; sleep 5; done; kubectl get nodes"

# Check out the benchmark branch. Files copied in by hand by earlier runs are on it now.
remote "$REPO_CMD; rm -f hack/fc-poc/bench-suspend-resume.sh hack/fc-poc/deploy-ch-worker.sh; git fetch -q $FORK $BRANCH && git checkout -q -B $BRANCH FETCH_HEAD && git log -1 --format='%h %s'"

for rt in ${RUNTIMES:-firecracker firecracker-containerd cloud-hypervisor}; do
  case $rt in
    firecracker) deploy=hack/fc-poc/deploy-fc-worker.sh ;;
    firecracker-containerd) deploy=hack/cg-poc/deploy-cg-worker.sh ;;
    cloud-hypervisor) deploy=hack/fc-poc/deploy-ch-worker.sh ;;
    *) echo "unknown runtime $rt" >&2; exit 1 ;;
  esac
  echo "=== $rt: deploying worker"
  remote "$REPO_CMD; $deploy 2>&1 | tail -n 40" | tee "$OUT/deploy-$rt.log"
  echo "=== $rt: $ROUNDS rounds"
  remote "$REPO_CMD; RUNTIME=$rt ROUNDS=$ROUNDS OUT=/tmp/bench-$rt.csv hack/fc-poc/bench-suspend-resume.sh 2>&1 | tail -n 4 >&2; cat /tmp/bench-$rt.csv" \
    > "$OUT/bench-$rt.csv"
  echo "wrote $OUT/bench-$rt.csv ($(($(wc -l <"$OUT/bench-$rt.csv") - 1)) rounds)"
done

"${PYTHON:-python3}" "$HERE/plot-suspend-resume.py" "$OUT/bench" "$OUT"/bench-*.csv || echo "plotting failed (needs matplotlib and numpy); the CSVs are in $OUT"
echo "results in $OUT"
