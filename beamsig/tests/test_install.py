"""~/.gitconfig handling and the installer's guard on what it deletes."""
import os
import subprocess
import sys

import pytest

from beamsig import gitconfig
from conftest import BEAM_ID, CA_FP, CLUSTER, ROOT, fixture_path
from test_identity import PIV, cert_line


@pytest.fixture
def home(tmp_path, monkeypatch):
    monkeypatch.setenv("HOME", str(tmp_path))
    monkeypatch.setenv("GIT_CONFIG_GLOBAL", str(tmp_path / ".gitconfig"))
    monkeypatch.setenv("GIT_CONFIG_NOSYSTEM", "1")
    return tmp_path


def cfg(*a):
    return subprocess.run(["git", "config", "--global", *a], capture_output=True,
                          text=True).stdout.strip()


def test_uninstall_restores_the_users_identity(home):
    cfg("user.name", "Real Person")
    cfg("user.email", "me@example.com")
    cfg("user.signingkey", "~/.ssh/id_ed25519.pub")
    cfg("commit.gpgsign", "true")
    rec = str(home / "record.json")
    gitconfig.apply(rec, {"user.name": "beam-x", "user.email": "owner@example.com",
                          "user.signingkey": "/beam-cert.pub", "gpg.format": "ssh"})
    assert cfg("user.name") == "beam-x"
    restored, removed, kept = gitconfig.restore(rec)
    assert cfg("user.name") == "Real Person"
    assert cfg("user.email") == "me@example.com"
    assert cfg("user.signingkey") == "~/.ssh/id_ed25519.pub"
    assert cfg("commit.gpgsign") == "true"          # never touched
    assert cfg("gpg.format") == "" and removed == ["gpg.format"]
    assert not os.path.exists(rec)


def test_changed_since_install_is_left_alone(home):
    rec = str(home / "record.json")
    gitconfig.apply(rec, {"user.name": "beam-x", "log.showSignature": "true"})
    cfg("log.showSignature", "false")
    restored, removed, kept = gitconfig.restore(rec)
    assert kept == ["log.showSignature"] and cfg("log.showSignature") == "false"
    assert cfg("user.name") == ""


def test_reinstall_keeps_the_original_value(home):
    cfg("user.name", "Real Person")
    rec = str(home / "record.json")
    gitconfig.apply(rec, {"user.name": "beam-x"})
    gitconfig.apply(rec, {"user.name": "beam-y"})
    gitconfig.restore(rec)
    assert cfg("user.name") == "Real Person"


def test_an_identical_user_setting_is_not_claimed(home):
    cfg("gpg.format", "ssh")
    rec = str(home / "record.json")
    gitconfig.apply(rec, {"gpg.format": "ssh"})
    gitconfig.restore(rec)
    assert cfg("gpg.format") == "ssh"


def test_old_record_format_is_read(home):
    rec = home / "record"
    rec.write_text("user.name\tbeam-x\n")
    cfg("user.name", "beam-x")
    gitconfig.restore(str(rec))
    assert cfg("user.name") == ""


@pytest.fixture
def install(home, mint):
    """Run bin/install-global.sh in a beamsig tree whose venv is this
    interpreter, with a curl that serves the fixture CA (install-global.sh
    calls it as curl -fsS URL -o FILE)."""
    lab, stub = home / "lab", home / "stub"
    (lab / "venv" / "bin").mkdir(parents=True)
    stub.mkdir()
    for d in ("beamsig", "bin"):
        (lab / d).symlink_to(os.path.join(ROOT, d))
    (lab / "venv" / "bin" / "python").write_text(f'#!/bin/sh\nexec {sys.executable} "$@"\n')
    (stub / "curl").write_text(f'#!/bin/sh\ncp {fixture_path("teleport-user-ca.txt")} "$4"\n')
    for f in (lab / "venv" / "bin" / "python", stub / "curl"):
        f.chmod(0o755)
    (home / "identity").write_text(PIV + cert_line(mint) + "\n")
    env = {**os.environ, "BEAMSIG_HOME": str(lab), "BEAM_ID": BEAM_ID,
           "TELEPORT_CLUSTER": CLUSTER, "TELEPORT_IDENTITY_FILE": str(home / "identity"),
           "PATH": f"{stub}:{os.environ['PATH']}"}

    def run(*a, check=True, cwd=None):
        return subprocess.run(["bash", os.path.join(ROOT, "bin", "install-global.sh"), *a],
                              env=env, check=check, capture_output=True, text=True, cwd=cwd)
    run.env = env
    return run


def test_installer_round_trip_gives_back_the_users_settings(home, install):
    cfg("user.name", "Real Person")
    cfg("user.email", "me@example.com")
    cfg("user.signingkey", "~/.ssh/id_ed25519.pub")
    cfg("commit.gpgsign", "true")
    install()
    assert cfg("user.name") == f"beam-{BEAM_ID}"
    assert os.path.exists(os.path.join(os.environ["BEAMSIG_CONFIG_DIR"], ".beamsig-config"))
    # Plain `git tag` and `git log --format=%H` stay as scripts expect them.
    assert cfg("tag.gpgsign") == "" and cfg("log.showSignature") == "false"
    install("--no-autosign", "--showsig")
    assert cfg("commit.gpgsign") == "false" and cfg("log.showSignature") == "true"
    install("--uninstall")
    assert cfg("user.name") == "Real Person"
    assert cfg("user.email") == "me@example.com"
    assert cfg("user.signingkey") == "~/.ssh/id_ed25519.pub"
    assert cfg("commit.gpgsign") == "true"
    assert cfg("tag.gpgsign") == "" and cfg("log.showSignature") == ""


@pytest.mark.parametrize("before", [None, "false"])
def test_reinstall_gives_back_tag_gpgsign_from_an_older_install(home, install, before):
    """An older install set tag.gpgsign=true, which makes plain `git tag` fail."""
    if before:
        cfg("tag.gpgsign", before)
    rec = os.path.join(os.environ["BEAMSIG_CONFIG_DIR"], "gitconfig-installed")
    gitconfig.apply(rec, {"tag.gpgsign": "true"})
    install()
    assert cfg("tag.gpgsign") == (before or "")
    assert "tag.gpgsign" not in gitconfig.load(rec)
    install("--uninstall")
    assert cfg("tag.gpgsign") == (before or "")


def test_installer_refuses_to_replace_a_pin(install, mint):
    """CLUSTER is pinned to another CA, and the cluster now serves the fixture CA."""
    import base64
    from beamsig import verify
    other = mint.pubkey_blob(mint.seeded_key("other CA"))
    pin = os.path.join(os.environ["BEAMSIG_CONFIG_DIR"], "trusted", f"{CLUSTER}.ca")
    os.makedirs(os.path.dirname(pin))
    with open(pin, "w") as f:
        f.write(f"cert-authority ecdsa-sha2-nistp256 {base64.b64encode(other).decode()} "
                f"clustername={CLUSTER}&type=user\n")
    before = open(pin).read()
    p = install(check=False)
    assert p.returncode != 0
    assert CA_FP in p.stderr and verify.fp(other) in p.stderr
    assert open(pin).read() == before


def test_nothing_is_imported_from_the_current_folder(home, install):
    """Python started from a repo full of planted stdlib names runs none of them:
    not when verifying that repo, nor when installing or uninstalling there."""
    repo, ran = home / "repo", home / "ran"
    subprocess.run(["git", "init", "-q", str(repo)], check=True)
    for mod in ("argparse", "base64", "json", "subprocess"):
        (repo / f"{mod}.py").write_text(f"open({str(ran)!r}, 'a').write('{mod}\\n')\n")
    runs = [install(cwd=repo, check=False), install("--uninstall", cwd=repo, check=False)]
    subprocess.run([os.path.join(ROOT, "bin", "beamsig"), "verify-commit"], cwd=repo,
                   env=install.env, capture_output=True)
    assert not ran.exists(), "ran from the repo: " + ran.read_text()
    assert [p.returncode for p in runs] == [0, 0], [p.stderr for p in runs]


def test_uninstall_refuses_to_delete_a_directory_that_is_not_ours(home):
    projects = home / "projects"
    (projects / "work").mkdir(parents=True)
    (projects / "work" / "keep.txt").write_text("mine")
    p = subprocess.run(["bash", os.path.join(ROOT, "setup-beamsig.sh"), "--uninstall"],
                       env={**os.environ, "BEAMSIG_DIR": str(projects),
                            "BEAMSIG_CONFIG_DIR": str(home / "cfg")},
                       capture_output=True, text=True)
    assert p.returncode != 0
    assert "refusing to delete" in p.stderr
    assert (projects / "work" / "keep.txt").exists()


def test_uninstall_refuses_a_config_dir_it_did_not_make(home):
    ssh = home / ".ssh"
    ssh.mkdir()
    (ssh / "id_ed25519").write_text("key")
    (ssh / "allowed_signers").write_text("")
    p = subprocess.run(["bash", os.path.join(ROOT, "setup-beamsig.sh"), "--uninstall"],
                       env={**os.environ, "BEAMSIG_DIR": str(home / "none"),
                            "BEAMSIG_CONFIG_DIR": str(ssh)},
                       capture_output=True, text=True)
    assert p.returncode != 0 and (ssh / "id_ed25519").exists()


def test_uninstall_refuses_home(home):
    p = subprocess.run(["bash", os.path.join(ROOT, "setup-beamsig.sh"), "--uninstall"],
                       env={**os.environ, "BEAMSIG_DIR": str(home),
                            "BEAMSIG_CONFIG_DIR": str(home / "cfg")},
                       capture_output=True, text=True)
    assert p.returncode != 0 and os.path.isdir(home)
