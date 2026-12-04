#!/usr/bin/env bash
# Run on your machine after logging in to your Beams cluster with tsh.
set -euo pipefail

usage() {
    cat <<'EOF'
Usage: ./main.sh <beam-name-or-uuid> [options]

Setup makes every git repository on the Beam sign its commits with the Beam's
own Teleport identity, and makes `git log` report which Beam signed. A
signature embeds the whole Teleport certificate, so it can be verified later
against the cluster's SSH user CA alone, after the Beam is gone.

The Beam is not assumed to have git credentials and clones nothing: this packs
the checkout, copies it across with `tsh beams scp`, and runs the setup over
`tsh beams exec`.

Options:
  --no-autosign   Install, but do not sign commits by default.
  --uninstall     Remove beamsig from the Beam.
  -h, --help      Show this help and exit.

Examples:
  ./main.sh my-beam            # set up beamsig on an existing Beam
  ./main.sh my-beam --uninstall
EOF
}

beam=''
setup_args=()
uninstall=false
commit='git commit'

while [[ $# -gt 0 ]]; do
    case "$1" in
        -h | --help)
            usage
            exit 0
            ;;
        --no-autosign) setup_args+=("$1"); commit='git commit -S' ;;
        --uninstall) uninstall=true ;;
        -*)
            printf 'Unknown option: %s\n' "$1" >&2
            usage >&2
            exit 2
            ;;
        *)
            if [[ -n $beam ]]; then
                echo 'Expected at most one Beam name or UUID.' >&2
                usage >&2
                exit 2
            fi
            beam=$1
            ;;
    esac
    shift
done
[[ -n $beam ]] || { usage >&2; exit 2; }

command -v tsh >/dev/null || { echo 'Install tsh and log in to your Beams cluster first.' >&2; exit 1; }
# Logged out or expired, tsh beams exec fails every try below, and the Beam looks unreachable.
tsh status >/dev/null 2>&1 || { echo 'Log in to your Beams cluster first: tsh login --proxy=<cluster>' >&2; exit 1; }
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
remote_home=/home/beams

if [[ $uninstall == false ]] && ! git -C "$script_dir" rev-parse --git-dir >/dev/null 2>&1; then
    echo 'This is not a git clone; clone the repository with git and run main.sh from the clone.' >&2
    exit 1
fi

if [[ ! $beam =~ ^[a-zA-Z0-9][a-zA-Z0-9_-]*$ ]]; then
    echo 'Expected a Beam name or UUID.' >&2
    exit 2
fi

[[ $uninstall == true ]] || printf 'Setting up Beam: %s\n' "$beam"
echo 'Waiting for SSH to become ready...'
# New Beams can be listed before their SSH node has registered.
for attempt in {1..15}; do
    if ssh_error=$(tsh beams exec "$beam" -- true 2>&1); then
        break
    fi
    if [[ $attempt -eq 15 ]]; then
        printf '%s\n' "$ssh_error" >&2
        echo "Beam $beam is not reachable; retry with: $0 $beam" >&2
        exit 1
    fi
    printf 'Still waiting for SSH (%s/15)...\n' "$attempt"
    sleep 2
done
echo 'SSH is ready.'

if [[ $uninstall == true ]]; then
    echo 'Removing beamsig from the Beam...'
    # A setup that stopped before unpacking left no ~/.beamsig/setup-beamsig.sh, so bring ours.
    tsh beams scp "$script_dir/setup-beamsig.sh" "$beam:$remote_home/setup-beamsig.sh"
    # tsh beams exec re-splits its arguments, so only ever invoke a script by path.
    tsh beams exec "$beam" -- bash "$remote_home/setup-beamsig.sh" --uninstall
    tsh beams exec "$beam" -- rm -f "$remote_home/setup-beamsig.sh" "$remote_home/beamsig.tar.gz"
    printf '\nbeamsig is removed from %s.\n' "$beam"
    exit 0
fi

stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
tarball=$stage/beamsig.tar.gz

echo 'Packing the checkout...'
# Pack what git tracks plus untracked files .gitignore does not cover, so local edits
# come along and the virtualenv stays behind. bsdtar flags keep macOS metadata out.
tar_flags=()
if tar --version 2>/dev/null | grep -q bsdtar; then
    export COPYFILE_DISABLE=1
    tar_flags=(--no-xattrs --no-mac-metadata)
fi
# Skip tracked files deleted in the working tree, which tar would abort on.
git -C "$script_dir" ls-files --cached --others --exclude-standard -z |
    while IFS= read -r -d '' f; do
        if [[ -e $script_dir/$f || -L $script_dir/$f ]]; then printf '%s\0' "$f"; fi
    done |
    tar ${tar_flags[@]+"${tar_flags[@]}"} -C "$script_dir" --null -T - -czf "$tarball"
printf 'Packed %s bytes.\n' "$(wc -c <"$tarball" | tr -d ' ')"

echo 'Copying the installer and the beamsig tree...'
tsh beams scp "$script_dir/setup-beamsig.sh" "$beam:$remote_home/setup-beamsig.sh"
tsh beams scp "$tarball" "$beam:$remote_home/beamsig.tar.gz"

echo 'Running beamsig setup on the Beam...'
tsh beams exec "$beam" -- bash "$remote_home/setup-beamsig.sh" ${setup_args[@]+"${setup_args[@]}"} || {
    # 3: setup refused to replace a pinned CA, which uninstalling would delete.
    [[ $? == 3 ]] || printf 'Setup failed. Undo with: %s %s --uninstall\n' "$0" "$beam" >&2
    exit 1
}
tsh beams exec "$beam" -- rm -f "$remote_home/setup-beamsig.sh" "$remote_home/beamsig.tar.gz" || true  # setup already succeeded

printf '\nbeamsig is ready. Connect with: tsh beams ssh %s\n' "$beam"
printf 'Then: %s, and git log will show the Beam that signed.\n' "$commit"
printf 'Remove it with: %s %s --uninstall\n' "$0" "$beam"
