"""The CLI's exit codes are its contract: 0 verified, 2 invalid, 3 untrusted
tenant. These run offline against the fixtures."""
import json
import shutil
import subprocess

import pytest

from beamsig import cli
from conftest import BEAM_ID, CA_FP, CLUSTER, INSIDE, fixture, fixture_path

CA = fixture_path("teleport-user-ca.txt")


def run(capsys, *argv):
    rc = cli.main(list(argv))
    out, err = capsys.readouterr()
    return rc, out, err


def verify_args(*extra, sig="sig-from-cert.sig", ca=CA):
    args = ["verify", fixture_path("msg.txt"), "-s", fixture_path(sig), "-n", "git",
            "--claimed-time", str(INSIDE), "--json"]
    if ca:
        args += ["--ca", ca]
    return args + list(extra)


def test_verify_ok(capsys):
    rc, out, _ = run(capsys, *verify_args())
    assert rc == 0
    att = json.loads(out)
    assert att["ok"] and att["beam_id"] == BEAM_ID and att["cluster"] == CLUSTER


def test_verify_invalid(capsys):
    rc, _, err = run(capsys, *verify_args(sig="sig-from-key.sig"))
    assert rc == 2
    assert "BEAMSIG VERIFY FAILED" in err


def test_verify_untrusted_tenant(capsys, tmp_path):
    # No pins at all, and offline (conftest): discovery cannot run.
    rc, _, err = run(capsys, *verify_args("--trust-store", str(tmp_path), ca=None))
    assert rc == 3
    assert "UNTRUSTED TENANT" in err and "offline" in err


def test_verify_uses_the_trust_store(capsys, tmp_path):
    shutil.copy(CA, tmp_path / f"{CLUSTER}.ca")
    rc, out, _ = run(capsys, *verify_args("--trust-store", str(tmp_path), ca=None))
    assert rc == 0
    assert json.loads(out)["cluster_trust"] == "pinned"


def test_default_trust_store_is_inside_the_config_dir(capsys, tmp_path):
    """Read at run time, so BEAMSIG_CONFIG_DIR (set by conftest) is honoured."""
    store = tmp_path / "config" / "trusted"
    store.mkdir(parents=True)
    shutil.copy(CA, store / f"{CLUSTER}.ca")
    rc, out, _ = run(capsys, *verify_args(ca=None))
    assert rc == 0
    assert json.loads(out)["cluster_trust"] == "pinned"


def test_verify_cluster_policy(capsys):
    rc, _, err = run(capsys, *verify_args("--cluster", "other.beams.run"))
    assert rc == 2
    assert "cluster mismatch" in err


def test_verify_attestation(capsys):
    rc, out, _ = run(capsys, "verify-attestation", fixture_path("attestation-bundle.json"),
                     "--subject-dir", fixture_path(""), "--ca", CA,
                     "--claimed-time", str(INSIDE))
    assert rc == 0
    assert "digests verified against disk: yes" in out


def test_verify_attestation_digest_mismatch(capsys, tmp_path):
    (tmp_path / "out1.bin").write_bytes(b"something else\n")
    shutil.copy(fixture_path("out2.bin"), tmp_path)
    rc, _, err = run(capsys, "verify-attestation", fixture_path("attestation-bundle.json"),
                     "--subject-dir", str(tmp_path), "--ca", CA,
                     "--claimed-time", str(INSIDE))
    assert rc == 2
    assert "out1.bin digest mismatch" in err


@pytest.mark.parametrize("text", ["{not json", "[" * 200000 + "]" * 200000])
def test_verify_attestation_malformed(capsys, tmp_path, text):
    bad = tmp_path / "bad.json"
    bad.write_text(text)
    rc, _, err = run(capsys, "verify-attestation", str(bad), "--ca", CA)
    assert rc == 2
    assert "BEAMSIG VERIFY FAILED" in err


@pytest.mark.parametrize("field, value", [
    ("signatures", {"a": 1}), ("signatures", 5),
    ("payload", {"subject": [{"name": "a", "digest": ["x"]}]}),
])
def test_verify_attestation_wrong_types_exit_2(capsys, tmp_path, field, value):
    import base64
    from beamsig import attest
    env = json.loads(fixture("attestation-bundle.json"))
    env[field] = (base64.b64encode(attest.canonical(value)).decode()
                  if field == "payload" else value)
    bad = tmp_path / "bad.json"
    bad.write_text(json.dumps(env))
    rc, _, err = run(capsys, "verify-attestation", str(bad), "--ca", CA)
    assert rc == 2
    assert "BEAMSIG VERIFY FAILED" in err


@pytest.mark.parametrize("cluster", ["../../etc", "evil.com/x", "a b", "127.0.0.1"])
def test_trust_rejects_bad_cluster_names(capsys, tmp_path, cluster):
    rc, _, err = run(capsys, "trust", cluster, "--store", str(tmp_path))
    assert rc == 2
    assert "not a cluster hostname" in err
    assert list(tmp_path.iterdir()) == []


def test_trust_parses_before_writing(capsys, tmp_path, monkeypatch):
    from beamsig import discover
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: b"<html>nope</html>")
    rc, _, err = run(capsys, "trust", CLUSTER, "--store", str(tmp_path))
    assert rc == 1
    assert list(tmp_path.iterdir()) == []


def test_trust_pins(capsys, tmp_path, monkeypatch):
    from beamsig import discover
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: fixture("teleport-user-ca.txt"))
    rc, out, _ = run(capsys, "trust", CLUSTER, "--store", str(tmp_path))
    assert rc == 0
    assert (tmp_path / f"{CLUSTER}.ca").read_bytes() == fixture("teleport-user-ca.txt")


def test_trust_refuses_to_replace_a_pin(capsys, tmp_path, monkeypatch, mint):
    """Pinned to one CA, the host now serves another: keep the pin and say so."""
    from beamsig import discover, verify
    import base64
    other = mint.pubkey_blob(mint.seeded_key("other CA"))
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: fixture("teleport-user-ca.txt"))
    assert run(capsys, "trust", CLUSTER, "--store", str(tmp_path))[0] == 0
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: (
        f"cert-authority ecdsa-sha2-nistp256 {base64.b64encode(other).decode()} "
        f"clustername={CLUSTER}&type=user\n").encode())
    rc, _, err = run(capsys, "trust", CLUSTER, "--store", str(tmp_path))
    assert rc != 0
    assert CA_FP in err and verify.fp(other) in err
    assert (tmp_path / f"{CLUSTER}.ca").read_bytes() == fixture("teleport-user-ca.txt")


@pytest.mark.skipif(not shutil.which("git"), reason="needs git")
def test_verify_commit(capsys, tmp_path, mint):
    """A commit signed by the fixture beam, built by hand so no agent is needed."""
    repo = tmp_path / "repo"
    subprocess.run(["git", "init", "-q", str(repo)], check=True)
    git = lambda *a, **k: subprocess.run(["git", "-C", str(repo), *a], check=True,
                                         capture_output=True, **k).stdout
    tree = git("write-tree").strip().decode()

    def commit_at(when):
        payload = (f"tree {tree}\n"
                   f"author beam-{BEAM_ID} <owner@example.com> {when} +0000\n"
                   f"committer beam-{BEAM_ID} <owner@example.com> {when} +0000\n"
                   "\na beam did this\n").encode()
        cert = mint.beam_certificate(mint.seeded_key("user CA"),
                                     mint.seeded_key("beam key"))
        sig = mint.sshsig_over(mint.seeded_key("beam key"), cert, payload, "git")
        head, body = payload.split(b"\n\n", 1)
        gpgsig = b"gpgsig " + sig.rstrip(b"\n").replace(b"\n", b"\n ")
        obj = head + b"\n" + gpgsig + b"\n\n" + body
        return git("hash-object", "-t", "commit", "-w", "--stdin",
                   input=obj).strip().decode()

    good = commit_at(INSIDE)
    rc, out, _ = run(capsys, "verify-commit", good, "-C", str(repo), "--ca", CA,
                     "--beam-id", BEAM_ID, "--json")
    assert rc == 0
    att = json.loads(out)
    assert att["commit"] == good
    assert att["claimed_time_source"] == "git committer date"

    # A committer date outside the certificate window does not verify.
    late = commit_at(INSIDE + 86400)
    rc, _, err = run(capsys, "verify-commit", late, "-C", str(repo), "--ca", CA)
    assert rc == 2
    assert "outside the certificate" in err


def test_plain_http_ca_is_a_clean_failure(capsys):
    rc, _, err = run(capsys, *verify_args(ca="http://example.beams.run/ca"))
    assert rc == 2
    assert "plain HTTP" in err


def test_missing_file_is_a_clean_error(capsys, tmp_path):
    rc, _, err = run(capsys, "verify", str(tmp_path / "nope"), "-s", fixture_path("sig-from-cert.sig"))
    assert rc == 1
    assert "No such file" in err


def test_a_pin_always_wins(capsys, tmp_path, monkeypatch, mint):
    """Pin a cluster to one CA, have it serve another: never accept the other."""
    from beamsig import discover
    other = mint.pubkey_blob(mint.seeded_key("other CA"))
    import base64
    (tmp_path / f"{CLUSTER}.ca").write_text(
        f"cert-authority ecdsa-sha2-nistp256 {base64.b64encode(other).decode()}\n")
    fetched = []
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: fetched.append(a) or fixture("teleport-user-ca.txt"))
    monkeypatch.delenv("BEAMSIG_OFFLINE")
    rc, _, err = run(capsys, *verify_args("--trust-store", str(tmp_path), "--cluster", CLUSTER, ca=None))
    assert rc == 2
    assert "not signed by the pinned CA" in err
    assert fetched == []


def test_a_cached_ca_is_not_replaced(capsys, tmp_path, monkeypatch, mint):
    from beamsig import discover
    import base64, os
    cache = discover.cache_dir()
    os.makedirs(cache)
    other = mint.pubkey_blob(mint.seeded_key("other CA"))
    with open(os.path.join(cache, f"{CLUSTER}.ca"), "w") as f:
        f.write(f"cert-authority ecdsa-sha2-nistp256 {base64.b64encode(other).decode()}\n")
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: pytest.fail("fetched"))
    monkeypatch.delenv("BEAMSIG_OFFLINE")
    rc, _, err = run(capsys, *verify_args("--trust-store", str(tmp_path), ca=None))
    assert rc == 2
    assert "cached CA" in err


def test_a_cached_ca_is_used_with_ca(capsys, tmp_path, mint):
    """--ca skips the cache, but a good signature from a cached CA is not a false claim."""
    from beamsig import discover
    import base64, os
    os.makedirs(discover.cache_dir())
    shutil.copy(CA, os.path.join(discover.cache_dir(), f"{CLUSTER}.ca"))
    other = tmp_path / "other.ca"
    other.write_text("cert-authority ecdsa-sha2-nistp256 " + base64.b64encode(
        mint.pubkey_blob(mint.seeded_key("other CA"))).decode() + "\n")
    rc, out, _ = run(capsys, *verify_args(ca=str(other)))
    assert rc == 0
    assert json.loads(out)["cluster_trust"] == "discovered"


def test_a_cached_ca_still_refuses_a_false_claim_with_ca(capsys, tmp_path, mint):
    """--ca skips the cache, but a cert claiming a cached cluster must be signed by its CA."""
    from beamsig import discover
    import base64, os
    os.makedirs(discover.cache_dir())
    for path, label in ((os.path.join(discover.cache_dir(), f"{CLUSTER}.ca"), "cached CA"),
                        (tmp_path / "other.ca", "other CA")):
        with open(path, "w") as f:
            f.write("cert-authority ecdsa-sha2-nistp256 " + base64.b64encode(
                mint.pubkey_blob(mint.seeded_key(label))).decode() + "\n")
    rc, _, err = run(capsys, *verify_args(ca=str(tmp_path / "other.ca")))
    assert rc == 2
    assert "not signed by the cached CA" in err


def test_a_store_pin_wins_over_ca(capsys, tmp_path, monkeypatch, mint):
    """--ca replaces the anchors, but a cluster pinned in the store is never discovered."""
    from beamsig import discover
    import base64
    store, other = tmp_path / "store", tmp_path / "other.ca"
    store.mkdir()
    for path, label in ((store / f"{CLUSTER}.ca", "pinned CA"), (other, "other CA")):
        path.write_text("cert-authority ecdsa-sha2-nistp256 " + base64.b64encode(
            mint.pubkey_blob(mint.seeded_key(label))).decode() + "\n")
    fetched = []
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: fetched.append(a) or fixture("teleport-user-ca.txt"))
    monkeypatch.delenv("BEAMSIG_OFFLINE")
    rc, _, err = run(capsys, *verify_args("--trust-store", str(store), "--cluster", CLUSTER, ca=str(other)))
    assert rc == 2
    assert "not signed by the pinned CA" in err
    assert fetched == []


def test_forged_signature_for_a_pinned_cluster_is_invalid(capsys, tmp_path, monkeypatch):
    from beamsig import discover
    shutil.copy(CA, tmp_path / f"{CLUSTER}.ca")
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: pytest.fail("fetched"))
    monkeypatch.delenv("BEAMSIG_OFFLINE")
    rc, _, err = run(capsys, *verify_args("--trust-store", str(tmp_path), sig="sig-forged.sig", ca=None))
    assert rc == 2
    assert "not signed by the pinned CA" in err


@pytest.mark.parametrize("claim", [CLUSTER, CLUSTER + "."])
def test_a_ca_cached_for_another_cluster_cannot_vouch_for_a_pinned_one(capsys, tmp_path, monkeypatch, mint, claim):
    """CLUSTER is pinned, evil.beams.run is cached, and evil's CA signs a cert claiming CLUSTER."""
    from beamsig import discover
    import base64, os
    shutil.copy(CA, tmp_path / f"{CLUSTER}.ca")
    os.makedirs(discover.cache_dir())
    with open(os.path.join(discover.cache_dir(), "evil.beams.run.ca"), "w") as f:
        f.write("cert-authority ecdsa-sha2-nistp256 " + base64.b64encode(
            mint.pubkey_blob(mint.seeded_key("rogue CA"))).decode() + "\n")
    monkeypatch.setattr(mint, "CLUSTER", claim)
    key = mint.seeded_key("beam key")
    (tmp_path / "forged.sig").write_bytes(mint.sshsig_over(
        key, mint.beam_certificate(mint.seeded_key("rogue CA"), key), fixture("msg.txt"), "git"))
    rc, _, err = run(capsys, *verify_args("--trust-store", str(tmp_path), "--beam-id", BEAM_ID,
                                          sig=str(tmp_path / "forged.sig"), ca=None))
    assert rc == 2
    assert "not signed by the pinned CA" in err


def test_a_cached_export_listing_another_clusters_ca_does_not_relabel_it(capsys, tmp_path, monkeypatch, mint):
    """evil.beams.run's cached export also lists CLUSTER's CA; CLUSTER still verifies as CLUSTER."""
    from beamsig import discover
    import base64, os
    os.makedirs(discover.cache_dir())
    with open(os.path.join(discover.cache_dir(), "evil.beams.run.ca"), "w") as f:
        f.write("cert-authority ecdsa-sha2-nistp256 " + base64.b64encode(
            mint.pubkey_blob(mint.seeded_key("evil CA"))).decode()
            + " clustername=evil.beams.run&type=user\n" + open(CA).read())
    monkeypatch.setattr(discover, "fetch_ca", lambda c, **k: fixture("teleport-user-ca.txt")
                        if c == CLUSTER else pytest.fail(f"fetched {c}"))
    monkeypatch.delenv("BEAMSIG_OFFLINE")
    rc, out, _ = run(capsys, *verify_args("--trust-store", str(tmp_path), "--cluster", CLUSTER, ca=None))
    assert rc == 0
    assert json.loads(out)["cluster"] == CLUSTER
