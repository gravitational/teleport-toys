"""The committed fixtures are exactly what fixtures/make-fixtures.py produces."""
import os
import shutil
import subprocess

import pytest

from conftest import FIXTURES, fixture_path

GENERATED = [
    "teleport-user-ca.txt", "allowed_signers", "msg.txt",
    "sig-from-cert.sig", "sig-from-key.sig", "sig-delegated.sig", "sig-forged.sig",
    "sig-forged-upper.sig", "sig-forged-dot.sig", "sig-user-cert.sig", "sig-other-bot.sig",
    "backdated.txt", "backdated.sig",
    "out1.bin", "out2.bin", "attestation-bundle.json",
]


def test_fixtures_are_reproducible(mint, tmp_path, monkeypatch, capsys):
    monkeypatch.setattr(mint, "HERE", str(tmp_path))
    mint.main()
    assert sorted(os.listdir(tmp_path)) == sorted(GENERATED)
    for name in GENERATED:
        with open(tmp_path / name, "rb") as got, open(fixture_path(name), "rb") as want:
            assert got.read() == want.read(), f"fixtures/{name} is stale; rerun make-fixtures.py"


@pytest.mark.skipif(not shutil.which("ssh-keygen"), reason="needs ssh-keygen")
def test_stock_ssh_keygen_accepts_the_fixture():
    """Not just our parser: OpenSSH agrees the certificate chains to the CA."""
    with open(fixture_path("msg.txt"), "rb") as msg:
        p = subprocess.run(
            ["ssh-keygen", "-Y", "verify", "-n", "git", "-I", "root",
             "-f", fixture_path("allowed_signers"),
             "-s", fixture_path("sig-from-cert.sig"),
             "-Overify-time=20261005145320Z"],
            stdin=msg, capture_output=True, cwd=FIXTURES)
    assert p.returncode == 0, p.stdout + p.stderr
