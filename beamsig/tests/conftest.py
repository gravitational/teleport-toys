import importlib.util
import os
import sys

import pytest

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
FIXTURES = os.path.join(ROOT, "fixtures")
sys.path.insert(0, ROOT)

# A time inside the fixture certificate's window.
INSIDE = 1791212000
BEAM_ID = "3c9e1f7a-5b2d-4e8c-a61f-9d04b7e2c58a"
CLUSTER = "example.beams.run"
CA_FP = "SHA256:7xwAmo1r0BBrYM0GODSDUt0vkTjJU+ksYagni1tC5qk"


# A tbot hardware key reference: names a PIV slot, holds no key.
PIV = """-----BEGIN PIV YUBIKEY PRIVATE KEY-----
eyJzZXJpYWxfbnVtYmVyIjo0Mjk0OTY3Mjk1LCJzbG90X2tleSI6MTU0LCJwb2xpY3kiOnsiVG91
Y2hSZXF1aXJlZCI6ZmFsc2UsIlBJTlJlcXVpcmVkIjpmYWxzZX0sInB1YmxpY19rZXkiOiJBQUFB
In0=
-----END PIV YUBIKEY PRIVATE KEY-----
"""


def cert_line(mint):
    import base64
    blob = mint.delegated_certificate(mint.seeded_key("user CA"),
                                      mint.seeded_key("delegated beam key"))
    return f"{mint.CERT_TYPE} {base64.b64encode(blob).decode()}"


def fixture_path(name):
    return os.path.join(FIXTURES, name)


def fixture(name):
    with open(fixture_path(name), "rb") as f:
        return f.read()


@pytest.fixture(scope="session")
def mint():
    """The fixture generator, importable despite the hyphen in its name."""
    spec = importlib.util.spec_from_file_location(
        "make_fixtures", fixture_path("make-fixtures.py"))
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


@pytest.fixture
def anchors():
    from beamsig import verify
    return verify.load_trust_anchors([fixture_path("teleport-user-ca.txt")])


@pytest.fixture(autouse=True)
def isolated_config(tmp_path, monkeypatch):
    """Never read or write the real ~/.config/beamsig, and never fetch."""
    monkeypatch.setenv("BEAMSIG_CONFIG_DIR", str(tmp_path / "config"))
    monkeypatch.setenv("BEAMSIG_OFFLINE", "1")
    monkeypatch.delenv("BEAMSIG_DISCOVER_ALLOW", raising=False)
