"""git driving bin/git-beamsig-keygen as gpg.ssh.program, end to end."""
import base64
import os
import shutil
import subprocess
import sys

import pytest

from conftest import BEAM_ID, CLUSTER, INSIDE, ROOT, fixture_path

pytestmark = pytest.mark.skipif(
    not (shutil.which("git") and shutil.which("ssh-keygen")),
    reason="needs git and ssh-keygen")


def write_ca(path, mint, label):
    """A CA line with no cluster label in it."""
    path.write_text("cert-authority ecdsa-sha2-nistp256 " + base64.b64encode(
        mint.pubkey_blob(mint.seeded_key(label))).decode() + "\n")
    return path


@pytest.fixture
def repo(tmp_path, mint, monkeypatch):
    home = tmp_path / "home"
    home.mkdir()
    env = dict(os.environ)
    env.update({
        "HOME": str(home), "GIT_CONFIG_NOSYSTEM": "1",
        "GIT_CONFIG_GLOBAL": str(home / ".gitconfig"),
        "BEAMSIG_CA": fixture_path("teleport-user-ca.txt"),
        "BEAMSIG_CONFIG_DIR": str(tmp_path / "config"), "BEAMSIG_OFFLINE": "1",
        "BEAMSIG_PLAIN": "1", "BEAMSIG_AVATAR": "off",
        # the hook is run with whatever python3 is first on PATH
        "PATH": os.path.dirname(sys.executable) + os.pathsep + env["PATH"],
    })
    r = tmp_path / "repo"
    subprocess.run(["git", "init", "-q", str(r)], check=True, env=env)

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
        payload = (f"tree {tree}\n"
                   f"author beam-{BEAM_ID} <owner@example.com> {when} {tz}\n"
                   f"committer beam-{BEAM_ID} <owner@example.com> {when} {tz}\n"
                   "\na beam did this\n").encode()
        key = mint.seeded_key("beam key")
        cert = mint.beam_certificate(mint.seeded_key(ca), key)
        sig = mint.sshsig_over(key, cert, payload, "git")
        head, body = payload.split(b"\n\n", 1)
        obj = head + b"\ngpgsig " + sig.rstrip(b"\n").replace(b"\n", b"\n ") + b"\n\n" + body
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
def test_false_cluster_claim_under_beamsig_ca(repo, tmp_path, mint, where):
    """BEAMSIG_CA names another tenant's CA; ours for CLUSTER is in `where`,
    and a rogue CA signs a cert claiming CLUSTER."""
    (tmp_path / "config" / where).mkdir(parents=True)
    shutil.copy(fixture_path("teleport-user-ca.txt"), tmp_path / "config" / where / f"{CLUSTER}.ca")
    other = write_ca(tmp_path / "other.beams.run.ca", mint, "other CA")
    sha = repo.commit_at(INSIDE, ca="rogue CA")
    out = repo("log", "-1", "--show-signature", sha, extra={"BEAMSIG_CA": str(other)})
    assert "FALSE CLUSTER CLAIM" in out.stdout.decode()


@pytest.mark.parametrize("claim", [CLUSTER, CLUSTER + "."])
def test_a_ca_cached_for_another_cluster_is_a_false_claim_in_git_log(repo, tmp_path, monkeypatch, mint, claim):
    """CLUSTER is pinned, evil.beams.run is cached, and evil's CA signs a cert claiming CLUSTER."""
    monkeypatch.setattr(mint, "CLUSTER", claim)
    (tmp_path / "config" / "trusted").mkdir(parents=True)
    (tmp_path / "config" / "discovered").mkdir()
    shutil.copy(fixture_path("teleport-user-ca.txt"), tmp_path / "config" / "trusted" / f"{CLUSTER}.ca")
    evil = write_ca(tmp_path / "config" / "discovered" / "evil.beams.run.ca", mint, "rogue CA")
    with open(tmp_path / "allowed_signers", "a") as f:
        f.write("* " + evil.read_text())
    sha = repo.commit_at(INSIDE, ca="rogue CA")
    out = repo("log", "-1", "--show-signature", sha, extra={"BEAMSIG_CA": ""}).stdout.decode()
    assert "not signed by the pinned CA" in out and "beamsig trust" not in out, out
    assert repo("log", "-1", "--format=%G?", sha, extra={"BEAMSIG_CA": ""}).stdout.decode().strip() == "B"


def test_another_tenant_reusing_our_beam_id_gets_another_signer(repo, tmp_path, mint):
    """Tenant B's CA signs a cert with our beam id that claims our cluster."""
    store = tmp_path / "config" / "trusted"
    store.mkdir(parents=True)
    shutil.copy(fixture_path("teleport-user-ca.txt"), store / f"{CLUSTER}.ca")
    theirs = write_ca(store / "other.beams.run.ca", mint, "tenant B CA")
    with open(tmp_path / "allowed_signers", "a") as f:
        f.write("* " + theirs.read_text())
    gs = [repo("log", "-1", "--format=%GS", repo.commit_at(INSIDE, ca=ca),
               extra={"BEAMSIG_CA": ""}).stdout.decode().strip()
          for ca in ("user CA", "tenant B CA")]
    assert gs == [f"beam-{BEAM_ID}@{CLUSTER}", f"beam-{BEAM_ID}@other.beams.run"]


def test_unlabelled_ca_names_no_cluster(repo, tmp_path, mint):
    """With no label on the CA, the only cluster name is the certificate's claim."""
    ca = write_ca(tmp_path / "ca.pub", mint, "user CA")
    out = repo("log", "-1", "--format=%G? %GS", repo.commit_at(INSIDE), extra={"BEAMSIG_CA": str(ca)})
    assert out.stdout.decode().strip() == f"G beam-{BEAM_ID}@?"


def test_commit_outside_the_window_is_bad(repo):
    sha = repo.commit_at(INSIDE + 86400)
    assert repo("verify-commit", sha, extra={"TZ": "America/New_York"}).returncode != 0


def test_certificate_text_cannot_forge_log_lines(repo, mint):
    """A cluster name with a newline and ANSI escapes stays on its own line."""
    import base64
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
    assert out[good + 3].strip() == f"└── beam ({BEAM_ID})"


def seed_recorder(tmp_path):
    """An avatar module that records each seed; a fake cairosvg makes it draw nothing."""
    seeds = tmp_path / "seeds"
    stub = tmp_path / "stub_avatar.py"
    stub.write_text(
        "import sys, types\n"
        "sys.modules['cairosvg'] = types.SimpleNamespace(svg2png=lambda **k: b'')\n"
        "def choices_for(seed, version=None):\n"
        f"    open({str(seeds)!r}, 'a').write(seed + '\\n')\n"
        "def render(c, size=None, background=True):\n"
        "    return ''\n")
    return stub, seeds


def test_git_log_robot_is_seeded_by_cluster_and_beam_id(repo, tmp_path):
    """Another tenant can mint our beam id, so the robot is seeded by (cluster, beam id)."""
    stub, seeds = seed_recorder(tmp_path)
    repo("log", "-1", "--show-signature", repo.commit_at(INSIDE),
         extra={"BEAMSIG_AVATAR": "blocks", "BEAMSIG_AVATAR_MODULE": str(stub)})
    assert set(seeds.read_text().split()) == {f"{CLUSTER}/{BEAM_ID}"}


def test_verify_robot_is_seeded_by_cluster_and_beam_id(tmp_path, monkeypatch, capsys):
    from beamsig import cli
    stub, seeds = seed_recorder(tmp_path)
    monkeypatch.setenv("BEAMSIG_AVATAR_MODULE", str(stub))
    assert cli.main(["verify", fixture_path("msg.txt"), "-s", fixture_path("sig-from-cert.sig"),
                     "-n", "git", "--claimed-time", str(INSIDE),
                     "--ca", fixture_path("teleport-user-ca.txt")]) == 0
    assert set(seeds.read_text().split()) == {f"{CLUSTER}/{BEAM_ID}"}


@pytest.mark.parametrize("ca, cluster", [("user CA", CLUSTER), ("tenant B CA", "other.beams.run")])
def test_avatar_command_draws_the_same_robot_as_git_log(repo, tmp_path, mint, monkeypatch, capsys, ca, cluster):
    """Tenant B's CA can sign a cert with our beam id that claims our cluster."""
    from beamsig import cli
    store = tmp_path / "config" / "trusted"
    store.mkdir(parents=True)
    shutil.copy(fixture_path("teleport-user-ca.txt"), store / f"{CLUSTER}.ca")
    theirs = write_ca(store / "other.beams.run.ca", mint, "tenant B CA")
    with open(tmp_path / "allowed_signers", "a") as f:
        f.write("* " + theirs.read_text())
    sha = repo.commit_at(INSIDE, ca=ca)
    stub, seeds = seed_recorder(tmp_path)
    repo("log", "-1", "--show-signature", sha,
         extra={"BEAMSIG_CA": "", "BEAMSIG_AVATAR": "blocks", "BEAMSIG_AVATAR_MODULE": str(stub)})
    in_git_log = set(seeds.read_text().split())
    seeds.unlink()
    monkeypatch.setenv("BEAMSIG_AVATAR_MODULE", str(stub))
    monkeypatch.setattr(cli, "DEFAULT_TRUST_STORE", str(store))
    cli.main(["avatar", sha, "-C", str(tmp_path / "repo")])
    assert set(seeds.read_text().split()) == in_git_log == {f"{cluster}/{BEAM_ID}"}


def test_avatar_command_draws_nothing_for_a_commit_that_fails(repo, tmp_path, capsys):
    from beamsig import cli
    stub, seeds = seed_recorder(tmp_path)
    sha = repo.commit_at(INSIDE, ca="rogue CA")
    assert cli.main(["avatar", sha, "-C", str(tmp_path / "repo"),
                     "--ca", fixture_path("teleport-user-ca.txt")]) == 2
    assert not seeds.exists()
