#!/usr/bin/env bash
# Turn on beam-attributable git signing for the whole beam, via ~/.gitconfig.
#
#   bin/install-global.sh              install
#   bin/install-global.sh --uninstall  put back what was there before
#   bin/install-global.sh --no-autosign    install, but don't sign by default
#   bin/install-global.sh --showsig        install, and show sigs in plain git log too
#
# After this, `git commit` in ANY repository in this beam is signed by the beam,
# and `git log --show-signature` shows who signed it. No ssh-agent and no
# SSH_AUTH_SOCK are needed: bin/git-beamsig-keygen talks to Teleport's hardware
# key agent directly and re-reads the certificate on every signature, so the
# ~20 minute certificate rotation is invisible.
set -euo pipefail
LAB="${BEAMSIG_HOME:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
CFG="${BEAMSIG_CONFIG_DIR:-$HOME/.config/beamsig}"

KEYS=(
  user.name user.email
  gpg.format gpg.ssh.program gpg.ssh.allowedSignersFile user.signingkey
  commit.gpgsign log.showSignature
  tag.gpgsign  # no longer set, but uninstall still clears it from older installs
)

# What install changed, and what each key held before (beamsig/gitconfig.py).
# Uninstall puts the old values back, for keys that still hold beamsig's.
RECORD="$CFG/gitconfig-installed"
# -P keeps the current folder off the import path (-I would also drop PYTHONPATH).
gitconfig() { PYTHONPATH="$LAB" python3 -P -m beamsig.gitconfig "$@"; }

if [ "${1:-}" = "--uninstall" ]; then
  removed=(); kept=()
  if [ -f "$RECORD" ]; then
    gitconfig restore "$RECORD"
  else
    echo "No record of what was installed ($RECORD); removing only keys that" \
      "point at beamsig."
    for k in "${KEYS[@]}"; do
      v="$(git config --global --get "$k" 2>/dev/null || true)"
      case "$k=$v" in
        gpg.ssh.program=*git-beamsig-keygen | \
        gpg.ssh.allowedSignersFile="$CFG/allowed_signers" | \
        user.signingkey="$CFG/beam-cert.pub" | \
        user.name=beam-[0-9a-f]*-*-*-*-*)
          git config --global --unset-all "$k" 2>/dev/null || true
          removed+=("$k") ;;
        *) [ -z "$v" ] || kept+=("$k") ;;
      esac
    done
  fi
  if [ ${#removed[@]} -gt 0 ]; then
    echo "Removed from ~/.gitconfig:"
    printf '  %s\n' "${removed[@]}"
  fi
  if [ ${#kept[@]} -gt 0 ]; then
    echo "Left alone (not set by beamsig, or changed since):"
    printf '  %s\n' "${kept[@]}"
  fi
  [ -n "${BEAMSIG_UNINSTALLING:-}" ] ||
    echo "Left $CFG in place; delete it by hand if you want it gone."
  exit 0
fi

AUTOSIGN=true; SHOWSIG=false; EXTRA_CLUSTERS=()
while [ $# -gt 0 ]; do
  case "$1" in
    --no-autosign) AUTOSIGN=false ;;
    --showsig)     SHOWSIG=true ;;
    --no-showsig)  SHOWSIG=false ;;
    --trust)       shift; EXTRA_CLUSTERS+=("${1:?--trust needs a cluster}") ;;
    --trust=*)     EXTRA_CLUSTERS+=("${1#--trust=}") ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
  shift
done

# A cluster name becomes a URL and a filename, so accept only a bare hostname.
HOST_RE='^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$'
for c in ${EXTRA_CLUSTERS[@]+"${EXTRA_CLUSTERS[@]}"}; do
  if [[ ! $c =~ $HOST_RE ]]; then
    echo "--trust: not a cluster hostname: $c" >&2
    exit 2
  fi
done

: "${BEAM_ID:?BEAM_ID is not set; are you inside a beam?}"
: "${TELEPORT_CLUSTER:?TELEPORT_CLUSTER is not set}"

if [ ! -x "$LAB/venv/bin/python" ]; then
  echo "run $LAB/bin/setup.sh first" >&2
  exit 1
fi

mkdir -p "$CFG"
chmod 700 "$CFG"
# Uninstall deletes $CFG only if it holds this marker, so never mark a folder
# that already held files: BEAMSIG_CONFIG_DIR could point at ~/.ssh.
[ -n "$(ls -A "$CFG")" ] || touch "$CFG/.beamsig-config"

echo "== pinning Teleport SSH user CAs =="
# Pin by value, not by URL: a verifier that re-fetches its own trust anchor is
# trusting the network, not the pin.
#
# The store is a directory of <cluster>.ca files. The filename is the cluster
# label, and verification takes the authoritative cluster from the pin rather
# than from the certificate -- which matters as soon as more than one tenant is
# trusted, because the certificate's cluster extension is only a claim made by
# whoever signed it. Nothing here is specific to this tenant: --trust <cluster>
# adds another, or drop a <cluster>.ca file in by hand.
STORE="$CFG/trusted"
mkdir -p "$STORE"
chmod 700 "$STORE"

fingerprints() { ssh-keygen -lf "$1" 2>/dev/null | awk '{print $2}' | sort -u | paste -sd ' ' - || true; }
pin_cluster() { # pin_cluster <cluster>
  local c="$1" pin="$STORE/$1.ca" old new
  curl -fsS "https://${c}/webapi/auth/export?type=user" -o "$pin.new" || {
    echo "   warning: could not fetch the user CA for $c" >&2
    rm -f "$pin.new"
    return 1
  }
  # Like `beamsig trust`, never replace a pin that holds other keys.
  old="$(fingerprints "$pin")" new="$(fingerprints "$pin.new")"
  if [ -n "$old" ] && [ "$old" != "$new" ]; then
    echo "   error: $pin already pins other keys for $c; refusing to replace them" >&2
    echo "     pinned : $old" >&2
    echo "     served : ${new:-(no keys)}" >&2
    echo "   If the cluster rotated its CA, confirm the new fingerprint out of" \
      "band, then remove $pin and run this again." >&2
    rm -f "$pin.new"
    return 1
  fi
  mv -f "$pin.new" "$pin"
  printf '   %s\n' "$pin"
}

pin_cluster "$TELEPORT_CLUSTER"
cp "$STORE/${TELEPORT_CLUSTER}.ca" "$CFG/pinned-user-ca.txt"
CLUSTERS=("$TELEPORT_CLUSTER")
for c in ${EXTRA_CLUSTERS[@]+"${EXTRA_CLUSTERS[@]}"}; do
  if [ "$c" != "$TELEPORT_CLUSTER" ] && pin_cluster "$c"; then
    CLUSTERS+=("$c")
  fi
done

# allowed_signers is what stock ssh-keygen consults, and it has no notion of
# which cluster a CA belongs to; list every trusted cluster's CA.
#
# Build it from the store rather than from the clusters we just pinned, so that
# anything already discovered survives. Writing only the pinned set clobbered
# previously discovered CAs, which left cross-tenant commits stuck at %G?=U.
BEAMSIG_HOME="$LAB" "$LAB/venv/bin/python" -I -c '
import sys, os
sys.path.insert(0, os.environ["BEAMSIG_HOME"])
from beamsig import allowedsigners
n = allowedsigners.sync()
print(f"   {allowedsigners.default_path()}  ({n} CAs, pins + discovered)")
' || "$LAB/bin/make-allowed-signers.sh" 'beams' "${CLUSTERS[@]}" > "$CFG/allowed_signers"
CA_FP=$("$LAB/venv/bin/python" -I - "$CFG/pinned-user-ca.txt" <<'PY'
import sys, base64, hashlib
for tok in open(sys.argv[1]).read().split():
    if tok.startswith("AAAA"):
        print("SHA256:" + base64.b64encode(
            hashlib.sha256(base64.b64decode(tok)).digest()).decode().rstrip("="))
        break
PY
)
echo "   $CFG/pinned-user-ca.txt  ($CA_FP)"

# A current copy of the certificate. The shim ignores user.signingkey and
# refreshes this file itself on every signature, so it never goes stale; it is
# here so that manual `ssh-keygen -Y sign` and other tools have something real.
# Works with either credential layout (tbot identity file or tsh profile).
OWNER_EMAIL="$(BEAMSIG_HOME="$LAB" "$LAB/venv/bin/python" -I - "$CFG/beam-cert.pub" <<'PY'
import os, sys
sys.path.insert(0, os.environ["BEAMSIG_HOME"])
from beamsig import identity, sshcert, verify
line = identity.load().ssh_cert_line
with open(sys.argv[1], "wb") as f:
    f.write(line + b"\n")
print(verify.cert_owner(sshcert.parse_line(line)))
PY
)"
echo "   $CFG/beam-cert.pub"

# Earlier Beams put the alias in no credential, so keep a uuid -> alias map.
# (Current Beams carry it in the certificate's delegation chain.)
printf '%s %s\n' "$BEAM_ID" "${BEAM_ALIAS:-unknown}" > "$CFG/alias-map"
echo "   $CFG/alias-map  (self-reported)"

echo "== writing ~/.gitconfig =="
# Always set the signing keys, so --no-autosign on a re-install turns signing
# off; uninstall still puts back whatever the user had before. No tag.gpgsign:
# it makes every `git tag` annotated, which needs an editor. log.showSignature
# is off unless --showsig, because it puts the signature report into the
# output of `git log --format=%H` that scripts read.
SETTINGS=(
  "user.name=beam-$BEAM_ID"
  "user.email=$OWNER_EMAIL"
  "gpg.format=ssh"
  "gpg.ssh.program=$LAB/bin/git-beamsig-keygen"
  "gpg.ssh.allowedSignersFile=$CFG/allowed_signers"
  "user.signingkey=$CFG/beam-cert.pub"
  "commit.gpgsign=$AUTOSIGN"
  "log.showSignature=$SHOWSIG"
)
gitconfig apply "$RECORD" "${SETTINGS[@]}"

for k in "${KEYS[@]}"; do
  printf '  %-28s %s\n' "$k" "$(git config --global --get "$k" || echo '(unset)')"
done

cat <<EOF

Done. Every repository in this beam now signs as beam-$BEAM_ID.

  git commit -m msg          signed automatically ($AUTOSIGN; otherwise git commit -S)
  git log --show-signature   shows the beam signer (plain git log too: $SHOWSIG)
  git log --format='%G?|%GS' G|beam-$BEAM_ID@$TELEPORT_CLUSTER

Caveats worth knowing:
  * --showsig sets log.showSignature=true: plain git log then verifies every
    commit it shows, a python process each, slow on a long history, and puts
    the report into output scripts read, such as git log -1 --format=%H.
  * This signs in EVERY repo, including ones you push to GitHub, which cannot
    verify Teleport certificates and will label the commits "Unverified".
  * The signer shown is the beam. The owner ($OWNER_EMAIL) is the person
    it acts for, not the signer.
  * Trust is per tenant: ${CLUSTERS[*]}.
    Add another with: $0 --trust <cluster>
    or: $LAB/bin/beamsig trust <cluster>
  * Undo with: $0 --uninstall
EOF
