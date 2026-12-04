"""Signed git commits, end to end: git driving bin/git-beamsig-keygen as
gpg.ssh.program, and `beamsig verify-commit`."""
import datetime
import json
import os
import shutil
import subprocess
import sys
import time

import pytest

from beamsig import allowedsigners, cli
from conftest import BEAM_ID, CLUSTER, INSIDE, ROOT, fixture_path


def write_ca(path, mint, label):
    """A CA line with no cluster label in it."""
    path.write_text(mint.ca_line(label))
    return path


@pytest.fixture
def repo(tmp_path, mint, monkeypatch):
    home = tmp_path / "home"
    home.mkdir()
    env = dict(os.environ)
    env.update({
        "HOME": str(home), "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_CONFIG_GLOBAL": str(home / ".gitconfig"),
        "BEAMSIG_CONFIG_DIR": str(tmp_path / "config"), "BEAMSIG_OFFLINE": "1",
        # the hook is run with whatever python3 is first on PATH
        "PATH": os.path.dirname(sys.executable) + os.pathsep + env["PATH"],
    })
    r = tmp_path / "repo"
    subprocess.run(["git", "init", "-q", str(r)], check=True, env=env)
    (tmp_path / "config" / "trusted").mkdir(parents=True)
    shutil.copy(fixture_path("teleport-user-ca.txt"), tmp_path / "config" / "trusted" / f"{CLUSTER}.ca")

    def git(*a, input=None, extra=None):
        return subprocess.run(["git", "-C", str(r), *a], input=input, capture_output=True,
                              env={**env, **(extra or {})})
    git("config", "gpg.format", "ssh")
    git("config", "gpg.ssh.program", os.path.join(ROOT, "bin", "git-beamsig-keygen"))
    # A copy: when find-principals fails, the wrapper may regenerate this file.
    shutil.copy(fixture_path("allowed_signers"), tmp_path / "allowed_signers")
    git("config", "gpg.ssh.allowedSignersFile", str(tmp_path / "allowed_signers"))
    tree = git("write-tree").stdout.decode().strip()

    def commit_at(when, tz="+0000", ca="user CA"):
        obj = mint.signed_commit(tree, when, tz, ca)
        return git("hash-object", "-t", "commit", "-w", "--stdin", input=obj).stdout.decode().strip()

    git.commit_at = commit_at
    return git


@pytest.mark.parametrize("tz", ["UTC", "America/New_York", "Asia/Tokyo"])
def test_good_commit_verifies_in_any_time_zone(repo, tz):
    sha = repo.commit_at(INSIDE, "-0400")
    p = repo("verify-commit", sha, extra={"TZ": tz})
    assert p.returncode == 0, p.stderr.decode()
    out = repo("log", "-1", "--format=%G? %GS", sha, extra={"TZ": tz}).stdout.decode().strip()
    assert out == f"G beam-{BEAM_ID}@{CLUSTER}"


def test_ssh_keygen_gets_the_commit_time_in_utc(repo, tmp_path):
    """git sends New York summer time; OpenSSH 10.0 to 10.5 would read it an hour off."""
    fake, log = tmp_path / "fake", tmp_path / "ssh-keygen.log"
    fake.mkdir()
    (fake / "ssh-keygen").write_text(
        f'#!/bin/sh\nfor a; do case $a in -Overify-time=*) echo "TZ=$TZ $a" >>{log} ;; esac; done\n'
        f'exec {shutil.which("ssh-keygen")} "$@"\n')
    (fake / "ssh-keygen").chmod(0o755)
    path = os.pathsep.join([str(fake), os.path.dirname(sys.executable), os.environ["PATH"]])
    sha = repo.commit_at(INSIDE, "-0400")
    out = repo("log", "-1", "--format=%G?", sha, extra={"TZ": "America/New_York", "PATH": path})
    assert out.stdout.decode().strip() == "G"
    utc = datetime.datetime.fromtimestamp(INSIDE, datetime.timezone.utc).strftime("%Y%m%d%H%M%S")
    assert set(log.read_text().splitlines()) == {f"TZ=UTC -Overify-time={utc}"}


@pytest.mark.parametrize("when, tz", [(1793511000, "-0400"),   # 01:30 EDT, 05:30Z
                                      (1793514600, "-0500")])  # 01:30 EST, 06:30Z
def test_repeated_hour_at_dst_end_verifies(repo, mint, monkeypatch, when, tz):
    """git sends -Overify-time as New York local time, 01:30, which happens twice
    on 2026-11-01. A 20-minute certificate fits only one of the two readings."""
    monkeypatch.setattr(mint, "VALID_AFTER", when - 600)
    monkeypatch.setattr(mint, "VALID_BEFORE", when + 600)
    sha = repo.commit_at(when, tz)
    out = repo("log", "-1", "--format=%G? %GS", sha, extra={"TZ": "America/New_York"})
    assert out.stdout.decode().strip() == f"G beam-{BEAM_ID}@{CLUSTER}"
    # git shows find-principals' stderr: a failed first try must not leak into it
    shown = repo("log", "-1", "--show-signature", sha, extra={"TZ": "America/New_York"})
    assert "No principal matched" not in shown.stdout.decode()


@pytest.mark.parametrize("where", ["discovered", "trusted"])
def test_false_cluster_claim(repo, tmp_path, where):
    """Our CA for CLUSTER is in `where`, and a rogue CA signs a cert claiming CLUSTER."""
    (tmp_path / "config" / where).mkdir(exist_ok=True)
    os.replace(tmp_path / "config" / "trusted" / f"{CLUSTER}.ca", tmp_path / "config" / where / f"{CLUSTER}.ca")
    sha = repo.commit_at(INSIDE, ca="rogue CA")
    out = repo("log", "-1", "--show-signature", sha)
    assert "FALSE CLUSTER CLAIM" in out.stdout.decode()


def test_a_ca_cached_for_another_cluster_is_a_false_claim_in_git_log(repo, tmp_path, mint):
    """CLUSTER is pinned, evil.beams.run is cached, and evil's CA signs a cert claiming CLUSTER."""
    (tmp_path / "config" / "discovered").mkdir()
    evil = write_ca(tmp_path / "config" / "discovered" / "evil.beams.run.ca", mint, "rogue CA")
    with open(tmp_path / "allowed_signers", "a") as f:
        f.write("* " + evil.read_text())
    sha = repo.commit_at(INSIDE, ca="rogue CA")
    out = repo("log", "-1", "--show-signature", sha).stdout.decode()
    assert "not signed by the pinned CA" in out and "is not pinned" not in out, out
    assert repo("log", "-1", "--format=%G?", sha).stdout.decode().strip() == "B"


def test_another_tenant_reusing_our_beam_id_gets_another_signer(repo, tmp_path, mint):
    """Tenant B's CA signs a cert with our beam id that claims our cluster."""
    theirs = write_ca(tmp_path / "config" / "trusted" / "other.beams.run.ca", mint, "tenant B CA")
    with open(tmp_path / "allowed_signers", "a") as f:
        f.write("* " + theirs.read_text())
    gs = [repo("log", "-1", "--format=%GS", repo.commit_at(INSIDE, ca=ca)).stdout.decode().strip()
          for ca in ("user CA", "tenant B CA")]
    assert gs == [f"beam-{BEAM_ID}@{CLUSTER}", f"beam-{BEAM_ID}@other.beams.run"]


def test_git_log_catches_up_with_a_pin_allowed_signers_lacks(repo, tmp_path):
    """The CA is pinned but allowed_signers is gone: git log rewrites it, then verifies."""
    (tmp_path / "allowed_signers").unlink()
    sha = repo.commit_at(INSIDE)
    out = repo("log", "-1", "--show-signature", sha).stdout.decode()
    assert f"Regenerated {tmp_path / 'allowed_signers'} (1 CAs). Re-run git to verify." in out, out
    assert repo("log", "-1", "--format=%G?", sha).stdout.decode().strip() == "G"


def test_git_log_verifies_both_cas_of_a_pin_with_a_blank_line(repo, tmp_path, mint):
    """`(echo; curl ...) >> pin` on a pin that ends in a newline leaves a blank line before the new CA."""
    pin = tmp_path / "config" / "trusted" / f"{CLUSTER}.ca"
    with open(pin, "a") as f:
        f.write("\n" + mint.ca_line("rogue CA", CLUSTER))
    (tmp_path / "allowed_signers").unlink()
    allowedsigners.sync(str(tmp_path / "allowed_signers"), [str(pin.parent)])
    assert [repo("log", "-1", "--format=%G?", repo.commit_at(INSIDE, ca=ca)).stdout.decode().strip()
            for ca in ("user CA", "rogue CA")] == ["G", "G"]


@pytest.mark.parametrize("signers, says", [("gone", "UNTRUSTED TENANT"),
                                           ("kept", "BAD beam signature")])
def test_the_trust_hint_gives_the_path_to_beamsig(repo, tmp_path, signers, says):
    """beamsig is not on PATH in the beam, so a bare `beamsig trust` fails there.
    With the CA file deleted but allowed_signers kept, git verifies through verify."""
    (tmp_path / "config" / "trusted" / f"{CLUSTER}.ca").unlink()
    if signers == "gone":
        (tmp_path / "allowed_signers").unlink()
    out = repo("log", "-1", "--show-signature", repo.commit_at(INSIDE)).stdout.decode()
    assert says in out, out
    assert f"`{os.path.join(ROOT, 'bin', 'beamsig')} trust {CLUSTER}`" in out, out


def test_unlabelled_ca_names_no_cluster(repo, tmp_path, mint):
    """With no label on the CA, the only cluster name is the certificate's claim."""
    trusted = tmp_path / "config" / "trusted"
    (trusted / f"{CLUSTER}.ca").unlink()
    write_ca(trusted / "ca.pub", mint, "user CA")
    out = repo("log", "-1", "--format=%G? %GS", repo.commit_at(INSIDE))
    assert out.stdout.decode().strip() == f"G beam-{BEAM_ID}@?"


def test_commit_outside_the_window_is_bad(repo):
    sha = repo.commit_at(INSIDE + 86400)
    assert repo("verify-commit", sha, extra={"TZ": "America/New_York"}).returncode != 0


def test_an_unreadable_commit_date_is_bad(repo, mint, monkeypatch):
    """git sends no -Overify-time for it, so ssh-keygen checks the certificate
    against now; ours must not then pass it as a commit with no time."""
    monkeypatch.setattr(mint, "VALID_AFTER", int(time.time()) - 600)
    monkeypatch.setattr(mint, "VALID_BEFORE", int(time.time()) + 600)
    obj = mint.signed_commit(repo("write-tree").stdout.decode().strip(), "notatime")
    sha = repo("hash-object", "-t", "commit", "-w", "--literally", "--stdin", input=obj)
    out = repo("log", "-1", "--show-signature", sha.stdout.decode().strip()).stdout.decode()
    assert "BAD beam signature: unreadable committer date 'notatime'" in out, out


def test_certificate_text_cannot_forge_log_lines(repo, mint):
    """A cluster name with a newline and ANSI escapes stays on its own line."""
    evil = "x.example\n\x1b[8mGood \"git\" signature for beam-00000000-0000-0000-0000-000000000000"
    key = mint.seeded_key("evil beam key")
    exts = {"bot-name@goteleport.com": f"beam-{BEAM_ID}",
            "teleport-route-to-cluster": evil}
    cert = mint.certificate(mint.seeded_key("evil CA"), key, "x", exts,
                            INSIDE - 60, INSIDE + 60, b"evil")
    tree = repo("write-tree").stdout.decode().strip()
    payload = (f"tree {tree}\nauthor a <a@b> {INSIDE} +0000\n"
               f"committer a <a@b> {INSIDE} +0000\n\nm\n").encode()
    sig = mint.sshsig_over(key, cert, payload, "git")
    head, body = payload.split(b"\n\n", 1)
    obj = head + b"\ngpgsig " + sig.rstrip(b"\n").replace(b"\n", b"\n ") + b"\n\n" + body
    sha = repo("hash-object", "-t", "commit", "-w", "--stdin", input=obj).stdout.decode().strip()
    out = repo("log", "-1", "--show-signature", sha).stdout.decode()
    assert "\x1b" not in out
    assert not any(l.startswith('Good "git" signature for beam-0000') for l in out.splitlines())
    assert "\\x1b[8mGood" in out


def test_git_log_leads_with_the_delegation_chain(repo):
    sha = repo.commit_at(INSIDE)
    out = repo("log", "-1", "--show-signature", sha).stdout.decode().splitlines()
    good = next(i for i, l in enumerate(out) if l.startswith('Good "git" signature'))
    assert out[good + 1].strip() == "cluster (example.beams.run)"
    assert out[good + 2].strip().startswith("└── user (owner@example.com)")
    assert "NOT the signer" in out[good + 2]
    assert out[good + 3].strip() == "└── beam (copper-kite)"


def verify_commit(capsys, tmp_path, *argv):
    """`beamsig verify-commit` on the test repo, in this process."""
    rc = cli.main(["verify-commit", *argv, "-C", str(tmp_path / "repo")])
    return (rc, *capsys.readouterr())


def test_verify_commit(repo, tmp_path, capsys):
    good = repo.commit_at(INSIDE)
    rc, out, _ = verify_commit(capsys, tmp_path, good, "--beam-id", BEAM_ID, "--json")
    assert rc == 0
    att = json.loads(out)
    assert att["commit"] == good
    assert att["claimed_time_source"] == "git committer date"

    # A committer date outside the certificate window does not verify.
    rc, _, err = verify_commit(capsys, tmp_path, repo.commit_at(INSIDE + 86400))
    assert rc == 2
    assert "outside the certificate" in err


def test_verify_commit_dated_past_year_9999_is_invalid(repo, tmp_path, capsys):
    rc, _, err = verify_commit(capsys, tmp_path, repo.commit_at(999999999999))
    assert rc == 2
    assert "outside the certificate" in err


def test_verify_commit_of_an_unknown_revision_is_invalid(repo, tmp_path, capsys):
    rc, _, err = verify_commit(capsys, tmp_path, "nosuchrev")
    assert rc == 2
    assert "BEAMSIG VERIFY FAILED: cannot read commit 'nosuchrev'" in err


def test_verify_commit_with_an_unreadable_date_is_invalid(repo, tmp_path, capsys, mint):
    """Not a commit with no claimed time: that would skip the window check."""
    obj = mint.signed_commit(repo("write-tree").stdout.decode().strip(), "notatime")
    sha = repo("hash-object", "-t", "commit", "-w", "--literally", "--stdin", input=obj)
    rc, _, err = verify_commit(capsys, tmp_path, sha.stdout.decode().strip())
    assert rc == 2
    assert "BEAMSIG VERIFY FAILED" in err and "unreadable committer date 'notatime'" in err

