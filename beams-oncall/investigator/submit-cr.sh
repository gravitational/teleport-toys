#!/usr/bin/env bash
# The native investigator delegates its standing roles to a new executor. The
# executor files and assumes its own write-access request; no enrollment secrets.
set -euo pipefail
export ONCALL_PACKAGED=1 ONCALL_PROJECT_DIR=/home/beams/investigate
exec node /home/beams/investigate/submit-beam.mjs "${1:?cr.yaml}" "${2:?parent beam}" "${3:?owner}" "${4:-}"
