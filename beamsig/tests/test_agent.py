import os
import socket
import stat
import sys
import types

import pytest


@pytest.fixture(autouse=True)
def no_grpc(monkeypatch):
    """The shim imports the hardware key agent client, which needs grpc."""
    fake = types.ModuleType("beamsig.hwagent")
    fake.HardwareKeyAgent = object
    fake.HASH_SHA256 = 1
    monkeypatch.setitem(sys.modules, "beamsig.hwagent", fake)
    monkeypatch.delitem(sys.modules, "beamsig.sshagentshim", raising=False)


def test_serve_refuses_to_replace_a_regular_file(tmp_path, monkeypatch):
    from beamsig import sshagentshim

    class Shim:
        def __init__(self, *a):
            pass
    monkeypatch.setattr(sshagentshim, "Shim", Shim)
    f = tmp_path / "agent.sock"
    f.write_text("important")
    with pytest.raises(SystemExit, match="not a socket"):
        sshagentshim.serve(str(f))
    assert f.read_text() == "important"


def test_serve_replaces_a_stale_socket(tmp_path, monkeypatch):
    from beamsig import sshagentshim

    class Shim:
        def __init__(self, *a):
            pass
    monkeypatch.setattr(sshagentshim, "Shim", Shim)
    import tempfile
    path = os.path.join(tempfile.mkdtemp(prefix="bs", dir="/tmp"), "a.sock")  # AF_UNIX paths are short
    s = socket.socket(socket.AF_UNIX)
    s.bind(path)
    s.close()
    srv = sshagentshim.serve(path)
    try:
        assert stat.S_ISSOCK(os.stat(path).st_mode)
    finally:
        srv.server_close()
