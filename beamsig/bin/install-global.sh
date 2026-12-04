#!/usr/bin/env bash
# Make every git repository on this Beam sign as the Beam, via ~/.gitconfig.
# Usage: bin/install-global.sh [--no-autosign]
set -euo pipefail
LAB="${BEAMSIG_HOME:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
CFG="${BEAMSIG_CONFIG_DIR:-$HOME/.config/beamsig}"

# What install changed, and what each key held before (beamsig/gitconfig.py).
# Uninstall puts the old values back, for keys that still hold beamsig's.
RECORD="$CFG/gitconfig-installed"
# Run by path with -I, so no module from the current folder is imported. -P needs Python 3.11.
gitconfig() { python3 -I "$LAB/beamsig/gitconfig.py" "$@"; }

AUTOSIGN=true
while [ $# -gt 0 ]; do
  case "$1" in
    --no-autosign) AUTOSIGN=false ;;
    *) echo "unknown option: $1" >&2; exit 2 ;;
  esac
  shift
done

mkdir -p "$CFG"
chmod 700 "$CFG"
# Uninstall deletes $CFG only if it holds this marker, so never mark a folder
# that already held files: BEAMSIG_CONFIG_DIR could point at ~/.ssh.
[ -n "$(ls -A "$CFG")" ] || touch "$CFG/.beamsig-config"

echo "== pinning Teleport SSH user CAs =="
# Pin by value in trusted/<cluster>.ca: verification trusts the pin, not the
# network, and takes the cluster name from the file name, not the certificate.
STORE="$CFG/trusted"
mkdir -p "$STORE"
chmod 700 "$STORE"

# Read a pin with beamsig's parser, as `beamsig trust` does: it also reads allowed_signers lines.
fingerprints() {
  BEAMSIG_HOME="$LAB" "$LAB/venv/bin/python" -I -c '
import os, sys
sys.path.insert(0, os.environ["BEAMSIG_HOME"])
from beamsig import verify
if os.path.exists(sys.argv[1]):
    with open(sys.argv[1], errors="replace") as f:
        for a in verify.parse_anchors(f.read(), sys.argv[1]):
            print(a.fingerprint)
' "$1" | sort -u | paste -sd ' ' - || true
}
pin_cluster() { # pin_cluster <cluster>
  local c="$1" pin="$STORE/$1.ca" old new q why
  curl -fsS "https://${c}/webapi/auth/export?type=user" -o "$pin.new" || {
    echo "   warning: could not fetch the user CA for $c" >&2
    rm -f "$pin.new"
    return 1
  }
  # Like `beamsig trust`, never replace a pin, and accept it only if it holds
  # every key the cluster serves. Older keys stay: they verify older signatures.
  old="$(fingerprints "$pin")" new="$(fingerprints "$pin.new")"
  # A non-empty pin is the user's, even when it holds no keys.
  if [ -s "$pin" ]; then
    rm -f "$pin.new"
    if [ -n "$(comm -13 <(tr ' ' '\n' <<<"$old") <(tr ' ' '\n' <<<"$new"))" ]; then
      if [ -n "$old" ]; then why="already pins other keys for $c; refusing to replace them"
      else why="holds no keys beamsig can read; refusing to replace it"; fi
      echo "   error: $pin $why" >&2
      echo "     pinned : ${old:-(no keys)}" >&2
      echo "     served : $new" >&2
      echo "   If the cluster rotated its CA, confirm the new fingerprint with the cluster's operator," \
        "then add it next to the pinned one, which still verifies older signatures." \
        "In the beam (tsh beams ssh $BEAM_ALIAS), run:" >&2
      q="$(printf %q "$pin")"
      echo "     echo >> $q; curl -fsS 'https://$c/webapi/auth/export?type=user' >> $q" >&2
      echo "   Then run setup again. Do not uninstall: that deletes the old pin." >&2
      return 3  # main.sh then leaves out its advice to uninstall
    fi
    return 0
  fi
  [ -n "$new" ] || {
    echo "   error: no SSH CA public keys in $c's export" >&2
    rm -f "$pin.new"
    return 1
  }
  mv -f "$pin.new" "$pin"
}

pin_cluster "$TELEPORT_CLUSTER"

# allowed_signers, which stock ssh-keygen reads, lists every CA in the store.
BEAMSIG_HOME="$LAB" "$LAB/venv/bin/python" -I -c '
import sys, os
sys.path.insert(0, os.environ["BEAMSIG_HOME"])
from beamsig import allowedsigners
allowedsigners.sync()
' || { echo "   error: could not write $CFG/allowed_signers" >&2; exit 1; }
echo "   CA fingerprint: $(fingerprints "$STORE/$TELEPORT_CLUSTER.ca")"

# user.signingkey points at this copy of the certificate. git-beamsig-keygen
# takes it as the Beam's key and signs with the current certificate.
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

echo "== writing ~/.gitconfig =="
# Always set the signing keys, so --no-autosign on a re-install turns signing
# off; uninstall still puts back whatever the user had before. No tag.gpgsign:
# it makes every `git tag` annotated, which needs an editor.
SETTINGS=(
  "user.name=beam-$BEAM_ID"
  "user.email=$OWNER_EMAIL"
  "gpg.format=ssh"
  "gpg.ssh.program=$LAB/bin/git-beamsig-keygen"
  "gpg.ssh.allowedSignersFile=$CFG/allowed_signers"
  "user.signingkey=$CFG/beam-cert.pub"
  "commit.gpgsign=$AUTOSIGN"
)
gitconfig apply "$RECORD" "${SETTINGS[@]}"
