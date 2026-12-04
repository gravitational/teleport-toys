"""Finding a Beam's credentials in its tsh profile."""
import pytest

from beamsig import identity
from conftest import cert_line


def test_tsh_profile(tsh_home, mint):
    ident = identity.load()
    assert ident.path == str(tsh_home)
    assert ident.ssh_cert_line.decode() == cert_line(mint)
    assert ident.hw_key.serial_number == 4294967295 and ident.hw_key.slot_key == 0x9A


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
        def sign(self, ref, digest, hash_alg, command=""):
            return key.sign(digest, ec.ECDSA(utils.Prehashed(hashes.SHA256())))

    fake = types.ModuleType("beamsig.hwagent")
    fake.HardwareKeyAgent = Agent
    fake.HASH_SHA256 = 1
    monkeypatch.setitem(sys.modules, "beamsig.hwagent", fake)

    from beamsig import cli, verify
    from conftest import fixture_path
    sig = cli._sign_blob(b"hello", "beamsig.artifact.v1")
    att = verify.verify_sshsig(
        sig, b"hello", verify.load_trust_anchors([fixture_path("teleport-user-ca.txt")]),
        namespace="beamsig.artifact.v1", claimed_time=1796058000)
    assert att.beam_alias == "brisk-otter"
