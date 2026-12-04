#!/usr/bin/env bash
# Create the virtualenv and generate the gRPC stubs.
# Everything beamsig needs to run from a fresh clone.
set -euo pipefail
LAB="${BEAMSIG_HOME:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
cd "$LAB"

# The pinned packages need 3.10 or later, and macOS ships 3.9.
if ! v="$(python3 -I -c 'import sys; print("%d.%d.%d" % sys.version_info[:3]); sys.exit(sys.version_info < (3, 10))')"; then
  echo "beamsig needs Python 3.10 or later, but python3 is ${v:-missing}." >&2
  echo "On macOS, install a newer one with: brew install python" >&2
  exit 1
fi

if ! python3 -c 'import ensurepip' 2>/dev/null; then
  echo "python3 venv module missing; install it first:"
  echo "  sudo apt-get install -y python3-venv"
  exit 1
fi

# The venv counts only once this script has finished, so rebuild one a failed run left.
if [ ! -f venv/.beamsig-ready ]; then
  echo "== creating venv =="
  python3 -m venv --clear venv
fi
rm -f venv/.beamsig-ready
echo "== installing requirements =="
./venv/bin/pip install -q --upgrade pip
./venv/bin/pip install -q -r requirements.txt

echo "== generating hardware key agent gRPC stubs =="
mkdir -p gen
./venv/bin/python -m grpc_tools.protoc -Iproto \
  --python_out=gen --grpc_python_out=gen --pyi_out=gen \
  proto/teleport/hardwarekeyagent/v1/hardwarekeyagent_service.proto
touch gen/teleport/__init__.py \
      gen/teleport/hardwarekeyagent/__init__.py \
      gen/teleport/hardwarekeyagent/v1/__init__.py
touch venv/.beamsig-ready
