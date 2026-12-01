#!/usr/bin/env bash
# Entry point for the native managed service. Record early startup failures too.
set -euo pipefail
umask 077
DIR="$(cd "$(dirname "$0")" && pwd)"
export PATH="/home/beams/bin:$PATH"
finish() {
  code=$?
  printf '%s\n' "$code" > "$DIR/exit-code.tmp"
  mv "$DIR/exit-code.tmp" "$DIR/exit-code"
}
trap finish EXIT
node "$DIR/investigate.mjs" --alert "$DIR/alert.json" --prompt "$DIR/prompt.md" \
  --runbooks "$DIR/runbooks" --self "$DIR/self.json" --out "$DIR/cr.yaml" \
  --kube-cluster "${1:?Kubernetes cluster}"
