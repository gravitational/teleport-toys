"""Finding a Beam's credentials in either layout."""
import pytest

from beamsig import identity
from conftest import fixture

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


@pytest.fixture
def tsh_home(tmp_path, mint, monkeypatch):
    home = tmp_path / "tsh"
    user = "bot-beam-6f1c8a52-3d4e-4b7a-9c21-0e5d7b8a9f34"
    keys = home / "keys" / "example.beams.run"
    (keys / f"{user}-ssh").mkdir(parents=True)
    (home / "current-profile").write_text("example.beams.run")
    (home / "example.beams.run.yaml").write_text(
        f"web_proxy_addr: example.beams.run:443\nuser: {user}\n"
        "cluster: example.beams.run\n")
    (keys / f"{user}.key").write_text(PIV)
    (keys / f"{user}-ssh" / "example.beams.run-cert.pub").write_text(cert_line(mint) + "\n")
    monkeypatch.setenv("TELEPORT_HOME", str(home))
    monkeypatch.delenv("TELEPORT_IDENTITY_FILE", raising=False)
    monkeypatch.setattr(identity, "DEFAULT_IDENTITY", str(tmp_path / "no-such-identity"))
    return home


def test_tsh_profile(tsh_home, mint):
    ident = identity.load()
    assert ident.path == str(tsh_home)
    assert ident.ssh_cert_line.decode() == cert_line(mint)
    assert ident.hw_key.serial_number == 4294967295 and ident.hw_key.slot_key == 0x9A


def test_identity_file_wins_when_present(tsh_home, tmp_path, mint, monkeypatch):
    f = tmp_path / "identity"
    f.write_text(PIV + cert_line(mint) + "\n")
    monkeypatch.setenv("TELEPORT_IDENTITY_FILE", str(f))
    monkeypatch.setattr(identity, "DEFAULT_IDENTITY", str(f))
    assert identity.load().path == str(f)


def test_profile_without_a_certificate(tsh_home):
    for p in tsh_home.rglob("*-cert.pub"):
        p.unlink()
    with pytest.raises(ValueError, match="no SSH certificate"):
        identity.load()


def test_profile_user_must_be_a_plain_name(tsh_home):
    (tsh_home / "example.beams.run.yaml").write_text("user: ../../etc\n")
    with pytest.raises(ValueError, match="no usable user"):
        identity.load()


def test_sign_and_verify_round_trip(tsh_home, mint, monkeypatch, tmp_path):
    """cli._sign_blob end to end, with a stand-in for the hardware key agent."""
    import sys
    import types
    from cryptography.hazmat.primitives import hashes
    from cryptography.hazmat.primitives.asymmetric import ec, utils

    key = mint.seeded_key("delegated beam key")

    class Agent:
        def __init__(self, agent_dir=None):
            pass

        def sign(self, ref, digest, hash_alg, command=""):
            return key.sign(digest, ec.ECDSA(utils.Prehashed(hashes.SHA256())))

    fake = types.ModuleType("beamsig.hwagent")
    fake.HardwareKeyAgent = Agent
    fake.HASH_SHA256 = 1
    monkeypatch.setitem(sys.modules, "beamsig.hwagent", fake)
    monkeypatch.delitem(sys.modules, "beamsig.sshagentshim", raising=False)

    from beamsig import cli, verify
    from conftest import fixture_path
    sig = cli._sign_blob(b"hello", "beamsig.artifact.v1")
    att = verify.verify_sshsig(
        sig, b"hello", verify.load_trust_anchors([fixture_path("teleport-user-ca.txt")]),
        namespace="beamsig.artifact.v1", claimed_time=1796058000)
    assert att.beam_alias == "brisk-otter"
