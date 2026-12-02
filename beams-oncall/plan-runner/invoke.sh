#!/usr/bin/env bash
# Native SSH authenticates the caller. Configuration is deployed once at submit.
set -euo pipefail
APP=/home/beams/plan-runner
# shellcheck source=/dev/null
source "$APP/config.sh"
exec node "$APP/plan-runner.mjs" "$@" \
  --cr "$(cat "$APP/request-id")" --cr-file "$APP/cr.yaml" --state-dir "$APP/state" \
  --native --proxy "$PROXY" --kube-cluster "$KUBE_CLUSTER" --approval-role "$ROLE" \
  --allow kubectl --path-prepend /home/beams/bin --audit-log /home/beams/logs/plan-runner.log
