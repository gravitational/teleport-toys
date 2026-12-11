#!/usr/bin/env bash
# Build and initialize a Swarms controller from the active Teleport session.
#
# Normal usage:
#   tsh login
#   deploy/swarm-up.sh
#
# Optional:
#   deploy/swarm-up.sh --proxy HOST[:PORT] --region REGION --grant-operator

set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

PROXY=""
REGION=""
PHASE=""
GRANT=0
BUILD=1
YES=0
OPERATOR_ROLE="swarm-operator"
RESEARCHER_ROLE="swarm-researcher"

usage() {
	cat <<'EOF'
Usage: deploy/swarm-up.sh [options]

Options:
  --proxy HOST[:PORT]  use a specific Teleport proxy instead of the active profile
  --region REGION      region for newly created Beams
  --phase NAME         Beam Phase image for the controller and new Beams
  --grant-operator     create swarm-operator and swarm-researcher and add them to the current local user
  --no-build           use the existing bin/swarm
  --yes                do not ask for confirmation
EOF
}

while [ $# -gt 0 ]; do
	case "$1" in
	--proxy) PROXY="${2:?--proxy needs a value}"; shift 2 ;;
	--proxy=*) PROXY="${1#*=}"; shift ;;
	--region) REGION="${2:?--region needs a value}"; shift 2 ;;
	--region=*) REGION="${1#*=}"; shift ;;
	--phase) PHASE="${2:?--phase needs a value}"; shift 2 ;;
	--phase=*) PHASE="${1#*=}"; shift ;;
	--grant-operator) GRANT=1; shift ;;
	--no-build) BUILD=0; shift ;;
	--yes | -y) YES=1; shift ;;
	-h | --help) usage; exit 0 ;;
	*) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
	esac
done

step() { printf '\n\033[1m==> %s\033[0m\n' "$*"; }
warn() { printf '\033[33mwarning:\033[0m %s\n' "$*" >&2; }
die() { printf '\033[31merror:\033[0m %s\n' "$*" >&2; exit 1; }

confirm() {
	[ "$YES" = 1 ] && return 0
	[ -t 0 ] || die "$1 Re-run with --yes to proceed without a terminal."
	local reply
	read -r -p "$1 [y/N] " reply
	case "$reply" in [yY]*) return 0 ;; *) return 1 ;; esac
}

step "Checking tools"
command -v go >/dev/null || die "Go is not installed. Install Go 1.24+."
command -v tsh >/dev/null || die "tsh is not installed. Install Teleport client tools."
GOVER="$(go env GOVERSION)"
GOMINOR="$(echo "$GOVER" | sed -n 's/^go1\.\([0-9]*\).*/\1/p')"
[ -n "$GOMINOR" ] && [ "$GOMINOR" -ge 24 ] || die "Go 1.24+ required, found $GOVER."

if [ "$BUILD" = 1 ]; then
	step "Building bin/swarm"
	go build -o bin/swarm ./cmd/swarm
fi
[ -x bin/swarm ] || die "bin/swarm is missing."

if [ -n "$PROXY" ]; then
	PROXY="${PROXY#https://}"
	PROXY="${PROXY%%/*}"
	case "$PROXY" in *:*) ;; *) PROXY="$PROXY:443" ;; esac
fi

step "Checking Teleport session"
STATUS_ARGS=(status --client)
[ -z "$PROXY" ] || STATUS_ARGS=(--proxy="$PROXY" status --client)
if ! STATUS="$(tsh "${STATUS_ARGS[@]}" 2>&1)"; then
	if [ -z "$PROXY" ]; then
		die "No active Teleport profile. Run 'tsh login' first."
	fi
	echo "Signing in to $PROXY"
	tsh login --proxy="$PROXY"
	STATUS="$(tsh --proxy="$PROXY" status --client)"
fi

TELEPORT_USER="$(echo "$STATUS" | sed -n 's/^[[:space:]]*Logged in as:[[:space:]]*\([^[:space:]]*\).*/\1/p' | head -n 1)"
ROLES="$(echo "$STATUS" | sed -n 's/^[[:space:]]*Roles:[[:space:]]*//p' | head -n 1 | tr -d ' ')"
CLUSTER="$(echo "$STATUS" | sed -n 's/^[[:space:]]*Cluster:[[:space:]]*//p' | head -n 1)"
[ -n "$TELEPORT_USER" ] || die "Could not read the active Teleport user from tsh status."
echo "Logged in as $TELEPORT_USER on ${CLUSTER:-the active Teleport cluster}."

has_role() { case ",$ROLES," in *",$1,"*) return 0 ;; *) return 1 ;; esac; }

step "Checking $OPERATOR_ROLE and $RESEARCHER_ROLE"
if has_role "$OPERATOR_ROLE" && has_role "$RESEARCHER_ROLE"; then
	echo "$TELEPORT_USER has $OPERATOR_ROLE and $RESEARCHER_ROLE."
elif [ "$GRANT" = 1 ]; then
	command -v tctl >/dev/null || die "--grant-operator needs tctl."
	# tctl has no --proxy flag; it acts on the active tsh profile.
	[ -z "$PROXY" ] || die "--grant-operator works on the active tsh profile. Run 'tsh login --proxy=$PROXY', then rerun without --proxy."
	if ! tctl get "role/$OPERATOR_ROLE" >/dev/null 2>&1; then
		tctl create -f deploy/teleport/swarm-operator.yaml
	fi
	if ! tctl get "role/$RESEARCHER_ROLE" >/dev/null 2>&1; then
		tctl create -f deploy/teleport/researcher.yaml
	fi
	# tsh status also lists roles from access requests; --set-roles must keep only the stored ones.
	STORED="$(tctl get "user/$TELEPORT_USER" | sed -n '/^  roles:/,/^  [^ -]/s/^ *- //p' | tr -d ' "' | tr '\n' ',')" ||
		die "Could not read the roles stored for $TELEPORT_USER."
	STORED="${STORED%,}"
	[ -n "$STORED" ] || die "Could not read the roles stored for $TELEPORT_USER."
	NEW_ROLES="$(echo "$STORED,$OPERATOR_ROLE,$RESEARCHER_ROLE" | tr ',' '\n' | sort -u | tr '\n' ',')"
	echo "Adding $OPERATOR_ROLE and $RESEARCHER_ROLE to $TELEPORT_USER (keeping: $STORED)"
	tctl users update "$TELEPORT_USER" --set-roles="${NEW_ROLES%,}" ||
		die "Could not update $TELEPORT_USER. For SSO users, grant the roles through the identity-provider mapping."
	warn "Sign in again so the new roles are present, then rerun this command."
	exit 0
else
	warn "$TELEPORT_USER does not currently have both $OPERATOR_ROLE and $RESEARCHER_ROLE."
	warn "The dashboard will be published, but operator routes need $OPERATOR_ROLE and researcher Beams need $RESEARCHER_ROLE."
	confirm "Initialize the swarm anyway?" || exit 1
fi

step "Initializing Swarm"
ARGS=(init)
[ -z "$PROXY" ] || ARGS+=(--proxy="$PROXY")
[ -z "$REGION" ] || ARGS+=(--region="$REGION")
[ -z "$PHASE" ] || ARGS+=(--phase="$PHASE")
./bin/swarm "${ARGS[@]}"
