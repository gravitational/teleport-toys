#!/usr/bin/env bash
# Create the virtualenv and generate the gRPC stubs.
# Everything beamsig needs to run from a fresh clone.
set -euo pipefail
LAB="${BEAMSIG_HOME:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}"
export BEAMSIG_HOME="$LAB"
cd "$LAB"

if ! python3 -c 'import ensurepip' 2>/dev/null; then
  echo "python3 venv module missing; install it first:"
  echo "  sudo apt-get install -y python3-venv"
  exit 1
fi

if [ ! -x venv/bin/python ]; then
  echo "== creating venv =="
  python3 -m venv venv
fi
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

echo
echo "Done. Next:"
echo "  ./bin/beamsig --help"
