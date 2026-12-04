"""The CLI's exit codes are its contract: 0 verified, 2 invalid, 3 untrusted
tenant. These run offline against the fixtures."""
import base64
import json
import os
import pathlib
import shlex
import shutil
import subprocess

import pytest

from beamsig import attest, cli, discover, sshcert, verify
from beamsig.wire import Writer
from conftest import BEAM_ID, CA_FP, CLUSTER, INSIDE, ROOT, fixture, fixture_path

CA = fixture_path("teleport-user-ca.txt")


def run(capsys, *argv):
    rc = cli.main(list(argv))
    out, err = capsys.readouterr()
    return rc, out, err


def store():
    """discover.default_store(), under conftest's BEAMSIG_CONFIG_DIR."""
    path = pathlib.Path(discover.default_store())
    path.mkdir(parents=True, exist_ok=True)
    return path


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


def test_verify_untrusted_tenant(capsys):
    # No pins at all, and offline (conftest): discovery cannot run.
    rc, _, err = run(capsys, *verify_args(ca=None))
    assert rc == 3
    assert "UNTRUSTED CLUSTER" in err and "offline" in err
    assert f"`{shlex.quote(os.path.join(ROOT, 'bin', 'beamsig'))} trust {CLUSTER}`" in err


def test_the_trust_hint_quotes_a_cluster_name_the_signer_chose(capsys, tmp_path, mint):
    key = mint.seeded_key("beam key")
    cert = mint.beam_certificate(mint.seeded_key("user CA"), key, cluster="x.beams.run;touch y")
    (tmp_path / "evil.sig").write_bytes(mint.sshsig_over(key, cert, fixture("msg.txt"), "git"))
    rc, _, err = run(capsys, *verify_args(sig=str(tmp_path / "evil.sig"), ca=None))
    assert rc == 3
    assert f"`{verify.BEAMSIG} trust 'x.beams.run;touch y'`" in err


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


def test_a_claimed_time_past_year_9999_is_invalid(capsys):
    rc, _, err = run(capsys, *verify_args("--claimed-time", "999999999999"))
    assert rc == 2
    assert "claimed time 999999999999 (out of range) is outside" in err


def test_verify_attestation(capsys):
    rc, out, _ = run(capsys, "verify-attestation", fixture_path("attestation-bundle.json"),
                     "--subject-dir", fixture_path(""), "--ca", CA,
                     "--claimed-time", str(INSIDE))
    assert rc == 0
    assert "digests verified against disk: yes" in out


@pytest.mark.parametrize("alias, shown", [
    ("copper-kite", ["beam alias           : copper-kite   (in the certificate)"]),
    ("other-alias", ["beam alias           : copper-kite   (in the certificate)",
                     "beam alias           : 'other-alias'  <-- unverifiable"]),
])
def test_verify_attestation_shows_the_alias_once(capsys, tmp_path, mint, alias, shown):
    """The certificate's alias is proven; a self-reported one is news only if it differs."""
    stmt, _, _ = attest.open_envelope(json.loads(fixture("attestation-bundle.json")))
    stmt["predicate"]["selfReported"]["beamAlias"] = alias
    key = mint.seeded_key("beam key")
    cert = mint.beam_certificate(mint.seeded_key("user CA"), key)
    (tmp_path / "env.json").write_text(json.dumps(
        attest.build_envelope(stmt, lambda p, ns: mint.sshsig_over(key, cert, p, ns))))
    rc, out, _ = run(capsys, "verify-attestation", str(tmp_path / "env.json"), "--ca", CA,
                     "--claimed-time", str(INSIDE))
    assert rc == 0
    assert [l.strip() for l in out.splitlines() if "beam alias" in l] == shown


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
    rc, _, err = run(capsys, "trust", cluster)
    assert rc == 2
    assert "not a cluster hostname" in err
    assert list(tmp_path.iterdir()) == []


def test_trust_parses_before_writing(capsys, tmp_path, monkeypatch):
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: b"<html>nope</html>")
    rc, _, err = run(capsys, "trust", CLUSTER)
    assert rc == 1
    assert list(tmp_path.iterdir()) == []


def test_trust_pins(capsys, tmp_path, monkeypatch):
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: fixture("teleport-user-ca.txt"))
    rc, out, _ = run(capsys, "trust", CLUSTER)
    assert rc == 0
    assert (store() / f"{CLUSTER}.ca").read_bytes() == fixture("teleport-user-ca.txt")


def test_trust_refuses_to_replace_a_pin(capsys, tmp_path, monkeypatch, mint):
    """Pinned to one CA, the host now serves another: keep the pin and say so."""
    other = mint.pubkey_blob(mint.seeded_key("other CA"))
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: fixture("teleport-user-ca.txt"))
    assert run(capsys, "trust", CLUSTER)[0] == 0
    monkeypatch.setattr(discover, "fetch_ca",
                        lambda *a, **k: mint.ca_line("other CA", CLUSTER).encode())
    rc, _, err = run(capsys, "trust", CLUSTER)
    assert rc != 0
    assert CA_FP in err and verify.fp(other) in err
    assert (store() / f"{CLUSTER}.ca").read_bytes() == fixture("teleport-user-ca.txt")


def test_a_pin_with_a_byte_that_is_not_utf8_still_loads(capsys):
    """A hand-edited pin with a Latin-1 comment byte loads instead of crashing."""
    (store() / f"{CLUSTER}.ca").write_bytes(b"# caf\xe9\n" + open(CA, "rb").read())
    assert run(capsys, *verify_args(ca=None))[0] == 0
    assert run(capsys, "trust", "--list")[0] == 0


def test_trust_keeps_a_pin_it_cannot_read(capsys, monkeypatch):
    """A non-empty pin with no keys beamsig reads is the user's; never overwrite it."""
    pin = store() / f"{CLUSTER}.ca"
    pin.write_text("a line beamsig does not read\n")
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: fixture("teleport-user-ca.txt"))
    rc, _, err = run(capsys, "trust", CLUSTER)
    assert rc == 1 and "holds no keys beamsig can read" in err and "(no keys)" in err
    assert pin.read_text() == "a line beamsig does not read\n"
    pin.write_text("")
    assert run(capsys, "trust", CLUSTER)[0] == 0 and pin.read_bytes() == fixture("teleport-user-ca.txt")


def test_trust_refuses_a_pin_that_lacks_a_served_key(capsys, monkeypatch, mint):
    """Mid-rotation the cluster serves its old and new CA; the pin holds only the old one."""
    shutil.copy(CA, store() / f"{CLUSTER}.ca")
    monkeypatch.setattr(discover, "fetch_ca",
                        lambda *a, **k: fixture("teleport-user-ca.txt") + mint.ca_line("other CA", CLUSTER).encode())
    rc, _, err = run(capsys, "trust", CLUSTER)
    assert rc == 1 and "refusing to replace" in err
    assert (store() / f"{CLUSTER}.ca").read_bytes() == fixture("teleport-user-ca.txt")


# Signed under seeded_key("rogue CA"), which stands in for a cluster's new CA here.
NEW_CA_SIG = "sig-forged.sig"


@pytest.mark.parametrize("end", ["\n", ""])
def test_a_rotated_pin_keeps_the_old_ca_next_to_the_new_one(capsys, monkeypatch, mint, tmp_path, end):
    """trust refuses the new CA, and prints how to add it next to the old one,
    which also works on a pin with no final newline."""
    served = mint.ca_line("rogue CA", CLUSTER)
    pin = store() / f"{CLUSTER}.ca"
    old = open(CA).read().rstrip("\n") + end
    pin.write_text(old)
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: served.encode())
    rc, _, err = run(capsys, "trust", CLUSTER)
    assert rc == 1
    line = f"echo >> {pin}; curl -fsS 'https://{CLUSTER}/webapi/auth/export?type=user' >> {pin}"
    assert f"  {line}\n" in err
    (tmp_path / "served").write_text(served)
    (tmp_path / "bin").mkdir()
    (tmp_path / "bin" / "curl").write_text(f"#!/bin/sh\ncat {tmp_path / 'served'}\n")
    (tmp_path / "bin" / "curl").chmod(0o755)
    subprocess.run(["bash", "-c", line], check=True,
                   env={**os.environ, "PATH": f"{tmp_path / 'bin'}:{os.environ['PATH']}"})
    for sig in ("sig-from-cert.sig", NEW_CA_SIG):
        assert run(capsys, *verify_args("--cluster", CLUSTER, sig=sig, ca=None))[0] == 0
    rc, out, _ = run(capsys, "trust", CLUSTER)
    assert rc == 0 and verify.fp(mint.pubkey_blob(mint.seeded_key("rogue CA"))) in out
    assert pin.read_text() == old + "\n" + served


def test_a_rotated_cached_ca_keeps_verifying_older_signatures(capsys, mint):
    """The new CA pinned next to the cached old one: both verify."""
    os.makedirs(discover.cache_dir())
    shutil.copy(CA, os.path.join(discover.cache_dir(), f"{CLUSTER}.ca"))
    (store() / f"{CLUSTER}.ca").write_text(mint.ca_line("rogue CA", CLUSTER))
    for sig in ("sig-from-cert.sig", NEW_CA_SIG):
        assert run(capsys, *verify_args("--cluster", CLUSTER, sig=sig, ca=None))[0] == 0


def test_missing_file_is_a_clean_error(capsys, tmp_path):
    rc, _, err = run(capsys, "verify", str(tmp_path / "nope"), "-s", fixture_path("sig-from-cert.sig"))
    assert rc == 1
    assert "No such file" in err


def test_ca_refuses_a_url(capsys):
    rc, _, err = run(capsys, *verify_args(ca=f"https://{CLUSTER}/webapi/auth/export?type=user"))
    assert rc == 2
    assert f"{verify.BEAMSIG} trust" in err


def test_inspect_an_ed25519_certificate(capsys, tmp_path):
    for key in ("ca", "user"):
        subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", str(tmp_path / key)], check=True)
    subprocess.run(["ssh-keygen", "-q", "-s", str(tmp_path / "ca"), "-I", "id", str(tmp_path / "user.pub")], check=True)
    (tmp_path / "msg").write_text("hi\n")
    subprocess.run(["ssh-keygen", "-q", "-Y", "sign", "-f", str(tmp_path / "user-cert.pub"), "-n", "file",
                    str(tmp_path / "msg")], check=True)
    rc, _, err = run(capsys, "inspect", "-s", str(tmp_path / "msg.sig"))
    assert rc == 1
    assert err == "beamsig inspect: unsupported cert key type ssh-ed25519-cert-v01@openssh.com\n"


def test_inspect_a_file_that_is_not_a_signature(capsys):
    rc, _, err = run(capsys, "inspect", "-s", fixture_path("msg.txt"))
    assert rc == 1
    assert err == "beamsig inspect: bad SSHSIG magic\n"


def test_a_cached_ca_is_not_replaced(capsys, monkeypatch, mint):
    cache = discover.cache_dir()
    os.makedirs(cache)
    with open(os.path.join(cache, f"{CLUSTER}.ca"), "w") as f:
        f.write(mint.ca_line("other CA"))
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: pytest.fail("fetched"))
    monkeypatch.delenv("BEAMSIG_OFFLINE")
    rc, _, err = run(capsys, *verify_args(ca=None))
    assert rc == 2
    assert "cached CA" in err


def test_a_cached_ca_is_used_with_ca(capsys, tmp_path, mint):
    """--ca skips the cache, but a good signature from a cached CA is not a false claim."""
    os.makedirs(discover.cache_dir())
    shutil.copy(CA, os.path.join(discover.cache_dir(), f"{CLUSTER}.ca"))
    other = tmp_path / "other.ca"
    other.write_text(mint.ca_line("other CA"))
    rc, out, _ = run(capsys, *verify_args(ca=str(other)))
    assert rc == 0
    assert json.loads(out)["cluster_trust"] == "discovered"


def test_a_cached_ca_still_refuses_a_false_claim_with_ca(capsys, tmp_path, mint):
    """--ca skips the cache, but a cert claiming a cached cluster must be signed by its CA."""
    os.makedirs(discover.cache_dir())
    for path, label in ((os.path.join(discover.cache_dir(), f"{CLUSTER}.ca"), "cached CA"),
                        (tmp_path / "other.ca", "other CA")):
        with open(path, "w") as f:
            f.write(mint.ca_line(label))
    rc, _, err = run(capsys, *verify_args(ca=str(tmp_path / "other.ca")))
    assert rc == 2
    assert "not signed by the cached CA" in err


def test_a_store_pin_wins_over_ca(capsys, tmp_path, monkeypatch, mint):
    """--ca replaces the anchors, but a cluster pinned in the store is never discovered."""
    other = tmp_path / "other.ca"
    for path, label in ((store() / f"{CLUSTER}.ca", "pinned CA"), (other, "other CA")):
        path.write_text(mint.ca_line(label))
    fetched = []
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: fetched.append(a) or fixture("teleport-user-ca.txt"))
    monkeypatch.delenv("BEAMSIG_OFFLINE")
    rc, _, err = run(capsys, *verify_args("--cluster", CLUSTER, ca=str(other)))
    assert rc == 2
    assert "not signed by the pinned CA" in err
    assert fetched == []


def test_a_pinned_signer_left_out_by_ca_is_untrusted_not_forged(capsys, tmp_path, mint):
    """CLUSTER's pin signed it, but --ca names only another CA."""
    shutil.copy(CA, store() / f"{CLUSTER}.ca")
    other = tmp_path / "other.ca"
    other.write_text(mint.ca_line("other CA"))
    rc, _, err = run(capsys, *verify_args(ca=str(other)))
    assert rc == 3
    assert "--ca leaves that pin out" in err and "not signed by" not in err
    assert len(err.splitlines()) == 1
    assert "is not pinned" not in err and f"{verify.BEAMSIG} trust" not in err


def test_a_certificate_naming_the_pinned_ca_but_signed_by_another_is_invalid(capsys, tmp_path, mint):
    """The certificate names CLUSTER's pinned CA as its signer, but a rogue key signed it."""
    shutil.copy(CA, store() / f"{CLUSTER}.ca")
    key = mint.seeded_key("beam key")
    body = sshcert.parse(mint.beam_certificate(mint.seeded_key("user CA"), key)).signed_bytes
    cert = body + Writer().string(mint.ssh_sign(mint.seeded_key("rogue CA"), body)).bytes()
    (tmp_path / "forged.sig").write_bytes(mint.sshsig_over(key, cert, fixture("msg.txt"), "git"))
    rc, _, err = run(capsys, *verify_args(sig=str(tmp_path / "forged.sig"), ca=None))
    assert rc == 2
    assert "not signed by" in err


@pytest.mark.parametrize("sig", ["sig-forged.sig", "sig-forged-upper.sig", "sig-forged-dot.sig"])
def test_forged_signature_for_a_pinned_cluster_is_invalid(capsys, monkeypatch, sig):
    shutil.copy(CA, store() / f"{CLUSTER}.ca")
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: pytest.fail("fetched"))
    monkeypatch.delenv("BEAMSIG_OFFLINE")
    rc, _, err = run(capsys, *verify_args(sig=sig, ca=None))
    assert rc == 2
    assert "not signed by the pinned CA" in err
    assert f"add it with `{verify.BEAMSIG} trust {CLUSTER}`, keeping the old one" in err


@pytest.mark.parametrize("sig", ["sig-forged.sig", "sig-forged-dot.sig"])
def test_a_ca_cached_for_another_cluster_cannot_vouch_for_a_pinned_one(capsys, mint, sig):
    """CLUSTER is pinned, evil.beams.run is cached, and evil's CA signs a cert claiming CLUSTER."""
    shutil.copy(CA, store() / f"{CLUSTER}.ca")
    os.makedirs(discover.cache_dir())
    with open(os.path.join(discover.cache_dir(), "evil.beams.run.ca"), "w") as f:
        f.write(mint.ca_line("rogue CA"))
    rc, _, err = run(capsys, *verify_args("--beam-id", BEAM_ID, sig=sig, ca=None))
    assert rc == 2
    assert "not signed by the pinned CA" in err


def test_a_cached_export_listing_another_clusters_ca_does_not_relabel_it(capsys, monkeypatch, mint):
    """evil.beams.run's cached export also lists CLUSTER's CA; CLUSTER still verifies as CLUSTER."""
    os.makedirs(discover.cache_dir())
    with open(os.path.join(discover.cache_dir(), "evil.beams.run.ca"), "w") as f:
        f.write(mint.ca_line("evil CA", "evil.beams.run") + open(CA).read())
    monkeypatch.setattr(discover, "fetch_ca", lambda c, **k: fixture("teleport-user-ca.txt")
                        if c == CLUSTER else pytest.fail(f"fetched {c}"))
    monkeypatch.delenv("BEAMSIG_OFFLINE")
    rc, out, _ = run(capsys, *verify_args("--cluster", CLUSTER, ca=None))
    assert rc == 0
    assert json.loads(out)["cluster"] == CLUSTER
