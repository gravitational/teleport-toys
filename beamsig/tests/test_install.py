"""~/.gitconfig handling and the installer's guard on what it deletes."""
import base64
import os
import re
import shutil
import subprocess
import sys

import pytest

from beamsig import gitconfig, verify
from conftest import BEAM_ID, CA_FP, CLUSTER, ROOT, fixture_path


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


@pytest.mark.parametrize("change, after", [
    (["user.name", "New Name"], ["New Name"]),
    (["--unset", "user.name"], []),
    (["--add", "user.name", "Extra"], ["Extra"]),
])
def test_reinstall_keeps_a_change_made_since_the_last_install(home, change, after):
    cfg("user.name", "Real Person")
    rec = str(home / "record.json")
    gitconfig.apply(rec, {"user.name": "beam-x"})
    cfg(*change)
    gitconfig.apply(rec, {"user.name": "beam-x"})
    gitconfig.restore(rec)
    assert gitconfig.get_all("user.name") == after


def test_a_reinstall_killed_after_its_write_is_still_undone(home):
    rec = str(home / "record.json")
    gitconfig.apply(rec, {"commit.gpgsign": "true"})
    cfg("commit.gpgsign", "false")          # a re-install's write landed, its record did not
    gitconfig.apply(rec, {"commit.gpgsign": "false"})
    assert gitconfig.restore(rec) == ([], ["commit.gpgsign"], [])
    assert cfg("commit.gpgsign") == ""


def test_an_identical_user_setting_is_not_claimed(home):
    cfg("gpg.format", "ssh")
    rec = str(home / "record.json")
    gitconfig.apply(rec, {"gpg.format": "ssh"})
    gitconfig.restore(rec)
    assert cfg("gpg.format") == "ssh"


def test_a_failed_write_loses_no_earlier_value(home):
    cfg("user.name", "Real Person")
    rec = str(home / "record.json")
    with pytest.raises(subprocess.CalledProcessError):    # git rejects the key
        gitconfig.apply(rec, {"user.name": "beam-x", "nodot": "v"})
    assert gitconfig.load(rec)["user.name"]["prev"] == ["Real Person"]
    gitconfig.restore(rec)
    assert cfg("user.name") == "Real Person"


@pytest.mark.parametrize("before", ["Real Person", ""])
def test_a_write_that_never_landed_is_restored_not_kept(home, before):
    """git could not lock ~/.gitconfig, so user.name still holds the user's value."""
    if before:
        cfg("user.name", before)
    rec = str(home / "record.json")
    (home / ".gitconfig.lock").touch()
    with pytest.raises(subprocess.CalledProcessError):
        gitconfig.apply(rec, {"user.name": "beam-x"})
    (home / ".gitconfig.lock").unlink()
    assert gitconfig.restore(rec) == (["user.name"], [], [])
    assert cfg("user.name") == before


def test_a_write_cut_short_keeps_the_old_value(home, monkeypatch):
    """Another git can take ~/.gitconfig.lock between two of our calls."""
    cfg("user.name", "Real Person")
    fake = home / "fake"
    fake.mkdir()
    (fake / "git").write_text('#!/bin/sh\ncase " $* " in *" --add "*|*" --replace-all "*) exit 255 ;; esac\n'
                              f'exec {shutil.which("git")} "$@"\n')
    (fake / "git").chmod(0o755)
    monkeypatch.setenv("PATH", f"{fake}:{os.environ['PATH']}")
    with pytest.raises(subprocess.CalledProcessError):
        gitconfig.apply(str(home / "record.json"), {"user.name": "beam-x"})
    assert cfg("user.name") == "Real Person"


def test_a_failed_reinstall_write_leaves_the_record_as_it_was(home):
    """The lock appears during a --no-autosign re-install: undo must still find beamsig's true."""
    rec = str(home / "record.json")
    gitconfig.apply(rec, {"commit.gpgsign": "true"})
    (home / ".gitconfig.lock").touch()
    with pytest.raises(subprocess.CalledProcessError):
        gitconfig.apply(rec, {"commit.gpgsign": "false"})
    (home / ".gitconfig.lock").unlink()
    assert gitconfig.restore(rec) == ([], ["commit.gpgsign"], [])
    assert cfg("commit.gpgsign") == ""


def test_undo_gives_back_every_value_of_a_key(home):
    cfg("--add", "user.name", "a")
    cfg("--add", "user.name", "b")
    rec = str(home / "record.json")
    gitconfig.apply(rec, {"user.name": "beam-x"})
    gitconfig.restore(rec)
    assert gitconfig.get_all("user.name") == ["a", "b"]


def test_an_undo_that_cannot_write_keeps_the_record(home):
    rec = str(home / "record.json")
    gitconfig.apply(rec, {"user.name": "beam-x"})
    (home / ".gitconfig.lock").touch()
    with pytest.raises(subprocess.CalledProcessError):
        gitconfig.restore(rec)
    (home / ".gitconfig.lock").unlink()
    assert gitconfig.restore(rec) == ([], ["user.name"], [])


def test_undo_removes_the_gitconfig_it_left_empty(home):
    rec = str(home / "record.json")
    gitconfig.apply(rec, {"user.name": "beam-x"})
    gitconfig.restore(rec)
    assert not (home / ".gitconfig").exists()


@pytest.fixture
def install(home, tsh_home):
    """Run bin/install-global.sh in a beamsig tree whose venv is this
    interpreter, with a curl that serves home/served, the fixture CA unless a
    test changes it (install-global.sh calls it as curl -fsS URL -o FILE, and
    prints a line that calls it without -o). --uninstall runs setup-beamsig.sh."""
    lab, stub = home / "lab", home / "stub"
    (lab / "venv" / "bin").mkdir(parents=True)
    stub.mkdir()
    for d in ("beamsig", "bin"):
        (lab / d).symlink_to(os.path.join(ROOT, d))
    (lab / "venv" / "bin" / "python").write_text(f'#!/bin/sh\nexec {sys.executable} "$@"\n')
    (lab / "venv" / ".beamsig-ready").touch()
    shutil.copy(fixture_path("teleport-user-ca.txt"), home / "served")
    (stub / "curl").write_text(f'#!/bin/sh\n[ -n "$4" ] || exec cat {home / "served"}\n'
                               f'cp {home / "served"} "$4"\n')
    for f in (lab / "venv" / "bin" / "python", stub / "curl"):
        f.chmod(0o755)
    (lab / ".beamsig-install").touch()
    env = {**os.environ, "BEAMSIG_HOME": str(lab), "BEAMSIG_DIR": str(lab), "BEAM_ID": BEAM_ID,
           "BEAM_ALIAS": "copper-kite", "TELEPORT_CLUSTER": CLUSTER,
           "PATH": f"{stub}:{os.environ['PATH']}"}

    def run(*a, check=True, cwd=None):
        script = ["setup-beamsig.sh"] if "--uninstall" in a else ["bin", "install-global.sh"]
        return subprocess.run(["bash", os.path.join(ROOT, *script), *a],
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
    assert cfg("tag.gpgsign") == "" and cfg("log.showSignature") == ""
    install("--no-autosign")
    assert cfg("commit.gpgsign") == "false"
    install("--uninstall")
    assert cfg("user.name") == "Real Person"
    assert cfg("user.email") == "me@example.com"
    assert cfg("user.signingkey") == "~/.ssh/id_ed25519.pub"
    assert cfg("commit.gpgsign") == "true"
    assert cfg("tag.gpgsign") == "" and cfg("log.showSignature") == ""


def test_a_failed_gitconfig_write_says_why(home, install):
    (home / ".gitconfig.lock").touch()
    p = install(check=False)
    assert p.returncode != 0 and "Traceback" not in p.stderr, p.stderr
    assert "could not lock config file" in p.stderr, p.stderr


def write_pin(text):
    pin = os.path.join(os.environ["BEAMSIG_CONFIG_DIR"], "trusted", f"{CLUSTER}.ca")
    os.makedirs(os.path.dirname(pin), exist_ok=True)
    with open(pin, "w") as f:
        f.write(text)
    return pin


def test_installer_refuses_to_replace_a_pin(install, mint):
    """CLUSTER is pinned to another CA, and the cluster now serves the fixture CA."""
    other = mint.pubkey_blob(mint.seeded_key("other CA"))
    pin = os.path.join(os.environ["BEAMSIG_CONFIG_DIR"], "trusted", f"{CLUSTER}.ca")
    os.makedirs(os.path.dirname(pin))
    with open(pin, "w") as f:
        f.write(mint.ca_line("other CA", CLUSTER))
    before = open(pin).read()
    p = install(check=False)
    assert p.returncode == 3, p.stderr     # so main.sh does not offer to uninstall
    assert CA_FP in p.stderr and verify.fp(other) in p.stderr
    # main.sh shows this on the laptop.
    assert "In the beam (tsh beams ssh copper-kite), run:" in p.stderr, p.stderr
    assert "Do not uninstall: that deletes the old pin." in p.stderr, p.stderr
    assert open(pin).read() == before


def as_line(mint, label):
    """seeded_key(label) as an allowed_signers line, which beamsig reads and ssh-keygen -lf does not."""
    b64 = base64.b64encode(mint.pubkey_blob(mint.seeded_key(label))).decode()
    return f"beams cert-authority {mint.KEYTYPE} {b64} teleport-user-ca {CLUSTER}\n"


def test_installer_reads_a_pin_in_allowed_signers_form_as_trust_does(install, mint):
    pin = write_pin(as_line(mint, "other CA"))
    p = install(check=False)
    assert p.returncode != 0 and verify.fp(mint.pubkey_blob(mint.seeded_key("other CA"))) in p.stderr, p.stderr
    assert open(pin).read() == as_line(mint, "other CA")
    write_pin(as_line(mint, "user CA"))     # the CA the cluster serves
    install()
    assert open(pin).read() == as_line(mint, "user CA")


def test_installer_keeps_a_pin_with_no_keys_but_replaces_an_empty_one(install):
    pin = write_pin("not a key\n")
    p = install(check=False)
    assert p.returncode != 0 and "pinned : (no keys)" in p.stderr, p.stderr
    assert "holds no keys beamsig can read" in p.stderr, p.stderr
    assert open(pin).read() == "not a key\n"
    write_pin("")
    install()
    assert open(pin).read() == open(fixture_path("teleport-user-ca.txt")).read()


def test_installer_pins_nothing_from_a_reply_with_no_keys(home, install):
    """An error page that came back with HTTP 200, once pinned, would block every later setup."""
    (home / "served").write_text("<html>nope</html>\n")
    p = install(check=False)
    assert p.returncode != 0 and "no SSH CA public keys" in p.stderr, p.stderr
    assert os.listdir(os.path.join(os.environ["BEAMSIG_CONFIG_DIR"], "trusted")) == []


def test_installer_refuses_a_pin_that_lacks_a_served_key(home, install, mint):
    """Mid-rotation the cluster serves its old and new CA; the pin holds only the old one."""
    old = open(fixture_path("teleport-user-ca.txt")).read()
    pin = write_pin(old)
    (home / "served").write_text(old + mint.ca_line("other CA", CLUSTER))
    p = install(check=False)
    assert p.returncode != 0 and "refusing to replace" in p.stderr, p.stderr
    assert open(pin).read() == old


@pytest.mark.parametrize("end", ["\n", ""])
def test_the_printed_line_adds_the_served_ca_next_to_the_old_one(install, mint, end):
    """Run as printed, also on a pin with no final newline, it gives a pin setup accepts."""
    old = mint.ca_line("other CA", CLUSTER).rstrip("\n") + end
    pin = write_pin(old)
    p = install(check=False)
    line = next(x for x in p.stderr.splitlines() if "curl" in x)
    subprocess.run(["bash", "-c", line], env=install.env, check=True)
    install()
    text = open(pin).read()
    assert text.startswith(old)
    other = mint.pubkey_blob(mint.seeded_key("other CA"))
    assert {a.fingerprint for a in verify.parse_anchors(text, pin)} == {CA_FP, verify.fp(other)}


def test_installer_keeps_an_old_ca_pinned_next_to_the_served_one(install, mint):
    """After a rotation the user adds the new CA under the old one; setup keeps both."""
    pin = os.path.join(os.environ["BEAMSIG_CONFIG_DIR"], "trusted", f"{CLUSTER}.ca")
    os.makedirs(os.path.dirname(pin))
    with open(pin, "w") as f:
        f.write(mint.ca_line("other CA", CLUSTER) + open(fixture_path("teleport-user-ca.txt")).read())
    before = open(pin).read()
    install()
    assert open(pin).read() == before


def test_nothing_is_imported_from_the_current_folder(home, install):
    """Python started from a repo full of planted stdlib names runs none of them:
    not when verifying that repo, nor when installing or uninstalling there."""
    repo, ran = home / "repo", home / "ran"
    subprocess.run(["git", "init", "-q", str(repo)], check=True)
    for mod in ("argparse", "base64", "json", "subprocess"):
        (repo / f"{mod}.py").write_text(f"open({str(ran)!r}, 'a').write('{mod}\\n')\n")
    runs = [install(cwd=repo, check=False)]
    subprocess.run([os.path.join(ROOT, "bin", "beamsig"), "verify-commit"], cwd=repo,
                   env=install.env, capture_output=True)
    runs.append(install("--uninstall", cwd=repo, check=False))
    assert not ran.exists(), "ran from the repo: " + ran.read_text()
    assert [p.returncode for p in runs] == [0, 0], [p.stderr for p in runs]


def without(home, path):
    """Make lab/<path> missing: swap its symlinked folder for links to the rest."""
    d, name = os.path.split(path)
    sub = home / "lab" / d
    sub.unlink()
    sub.mkdir()
    for f in os.listdir(os.path.join(ROOT, d)):
        if f != name:
            (sub / f).symlink_to(os.path.join(ROOT, d, f))


def test_uninstall_without_install_global_gives_git_back(home, install):
    """Uninstalling once install-global.sh was gone used to leave ~/.gitconfig
    pointing into the deleted tree, so every git commit failed."""
    cfg("user.name", "Real Person")
    cfg("user.email", "me@example.com")
    install()
    without(home, "bin/install-global.sh")
    install("--uninstall")
    assert sorted(cfg("--list").splitlines()) == ["user.email=me@example.com", "user.name=Real Person"]
    assert not (home / "lab").exists()
    subprocess.run(["git", "init", "-q", str(home / "r")], check=True)
    subprocess.run(["git", "-C", str(home / "r"), "commit", "-q", "--allow-empty", "-m", "m"],
                   check=True)


def test_uninstall_keeps_the_tree_when_it_cannot_restore(home, install):
    install()
    without(home, "beamsig/gitconfig.py")
    p = install("--uninstall", check=False)
    assert p.returncode != 0 and "kept" in p.stderr
    assert (home / "lab" / "bin" / "git-beamsig-keygen").exists()
    assert os.path.exists(os.path.join(os.environ["BEAMSIG_CONFIG_DIR"], "gitconfig-installed"))
    assert cfg("gpg.ssh.program") == str(home / "lab" / "bin" / "git-beamsig-keygen")


def test_uninstall_without_a_record_keeps_the_tree_git_still_runs(home, install):
    """With no record to restore from, uninstall used to delete the tree that
    gpg.ssh.program points into, so every signed git commit failed."""
    install()
    os.remove(os.path.join(os.environ["BEAMSIG_CONFIG_DIR"], "gitconfig-installed"))
    p = install("--uninstall", check=False)
    # No key agent here, so sign with the user's own key: git still runs gpg.ssh.program.
    key, r = home / "own_key", home / "r"
    subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", str(key)], check=True)
    subprocess.run(["git", "init", "-q", str(r)], check=True)
    subprocess.run(["git", "-C", str(r), "-c", f"user.signingkey={key}", "commit", "-q",
                    "--allow-empty", "-m", "m"], check=True)
    assert p.returncode == 1 and "gpg.ssh.program" in p.stderr
    assert (home / "lab" / "bin" / "git-beamsig-keygen").exists()
    # The message names every key install-global.sh sets.
    with open(os.path.join(ROOT, "bin", "install-global.sh")) as f:
        keys = re.findall(r'^  "([\w.]+)=', f.read(), re.M)   # the SETTINGS lines
    assert keys and [k for k in keys if k not in p.stderr] == [], p.stderr


@pytest.mark.parametrize("unset, key", [
    (["gpg.ssh.program"], "user.signingkey"),
    (["gpg.ssh.program", "user.signingkey"], "gpg.ssh.allowedSignersFile"),
])
def test_uninstall_without_a_record_keeps_the_config_git_still_reads(home, install, unset, key):
    """Likewise for user.signingkey and gpg.ssh.allowedSignersFile, which point into the config folder."""
    install()
    os.remove(os.path.join(os.environ["BEAMSIG_CONFIG_DIR"], "gitconfig-installed"))
    for k in unset:
        cfg("--unset", k)
    p = install("--uninstall", check=False)
    assert p.returncode == 1 and f"({key})" in p.stderr
    assert (home / "lab").is_dir() and os.path.isdir(os.environ["BEAMSIG_CONFIG_DIR"])


# tsh beams exec and scp, run here, with $HOME standing in for the Beam's /home/beams.
# Only the Beam-side paths are rewritten: on a Beam this checkout is under /home/beams too.
FAKE_TSH = r"""#!/bin/bash
case $2 in
    exec) shift 4; exec "${@/#\/home\/beams/$HOME}" ;;
    scp) dest=${4#*:}; cp "$3" "${dest/#\/home\/beams/$HOME}" ;;
esac
"""


def test_undo_works_when_setup_stopped_before_unpacking(home):
    """Setup failed before ~/.beamsig existed, leaving only what main.sh copied
    across, so uninstall had no script to run."""
    (home / "bin").mkdir()
    (home / "bin" / "tsh").write_text(FAKE_TSH)
    (home / "bin" / "tsh").chmod(0o755)
    for f in ("setup-beamsig.sh", "beamsig.tar.gz"):
        (home / f).write_text("")
    p = subprocess.run(["bash", os.path.join(ROOT, "main.sh"), "beam", "--uninstall"],
                       env={**os.environ, "PATH": f"{home / 'bin'}:{os.environ['PATH']}"},
                       capture_output=True, text=True)
    assert p.returncode == 0, p.stderr
    assert not (home / "setup-beamsig.sh").exists() and not (home / "beamsig.tar.gz").exists()


@pytest.mark.parametrize("code, undo", [(3, False), (1, True)])
def test_no_undo_line_when_setup_kept_a_pin(home, code, undo):
    """Setup exits 3 when it refuses to replace a pin, which uninstalling would delete."""
    clone = home / "clone"
    subprocess.run(["git", "init", "-q", str(clone)], check=True)
    shutil.copy(os.path.join(ROOT, "main.sh"), clone)
    (clone / "setup-beamsig.sh").write_text(f"exit {code}\n")
    (home / "bin").mkdir()
    (home / "bin" / "tsh").write_text(FAKE_TSH)
    (home / "bin" / "tsh").chmod(0o755)
    p = subprocess.run(["bash", str(clone / "main.sh"), "beam"],
                       env={**os.environ, "PATH": f"{home / 'bin'}:{os.environ['PATH']}"},
                       capture_output=True, text=True)
    assert p.returncode == 1 and ("Undo with:" in p.stderr) == undo, p.stderr


@pytest.mark.parametrize("args, hint", [([], "Then: git commit, and"),
                                        (["--no-autosign"], "Then: git commit -S, and")])
def test_the_closing_hint_says_how_to_sign(home, args, hint):
    clone = home / "clone"                        # main.sh packs only from a git clone
    subprocess.run(["git", "init", "-q", str(clone)], check=True)
    shutil.copy(os.path.join(ROOT, "main.sh"), clone)
    (home / "bin").mkdir()
    (home / "bin" / "tsh").write_text("#!/bin/sh\n")   # every exec and scp succeeds
    (home / "bin" / "tsh").chmod(0o755)
    p = subprocess.run(["bash", str(clone / "main.sh"), "beam", *args],
                       env={**os.environ, "PATH": f"{home / 'bin'}:{os.environ['PATH']}"},
                       capture_output=True, text=True)
    assert p.returncode == 0 and hint in p.stdout, p.stdout + p.stderr


def main_sh(home, tsh):
    """Run main.sh from a git clone, with tsh the given script and home/bin first on PATH.
    The Beam's setup-beamsig.sh succeeds."""
    clone = home / "clone"
    subprocess.run(["git", "init", "-q", str(clone)], check=True)
    shutil.copy(os.path.join(ROOT, "main.sh"), clone)
    (clone / "setup-beamsig.sh").write_text("exit 0\n")
    (home / "bin").mkdir(exist_ok=True)
    (home / "bin" / "tsh").write_text(tsh)
    (home / "bin" / "tsh").chmod(0o755)
    return subprocess.run(["bash", str(clone / "main.sh"), "beam"],
                          env={**os.environ, "PATH": f"{home / 'bin'}:{os.environ['PATH']}"},
                          capture_output=True, text=True)


def test_the_packed_size_has_no_padding(home):
    (home / "bin").mkdir()
    (home / "bin" / "wc").write_text(f'#!/bin/sh\nprintf "%8s\\n" "$({shutil.which("wc")} "$@")"\n')  # as on macOS
    (home / "bin" / "wc").chmod(0o755)
    p = main_sh(home, "#!/bin/sh\n")
    assert re.search(r"^Packed \d+ bytes\.$", p.stdout, re.M), p.stdout + p.stderr


def test_main_stops_at_once_when_tsh_is_not_logged_in(home):
    """tsh beams exec used to fail for about 30 seconds, and then the Beam was called unreachable."""
    log = home / "tsh.log"
    p = main_sh(home, f'#!/bin/sh\necho "$1 $2" >> {log}\n[ "$1" != status ]\n')
    assert p.returncode == 1 and "tsh login --proxy=<cluster>" in p.stderr, p.stdout + p.stderr
    assert log.read_text() == "status \n"         # nothing reached the Beam


def test_a_finished_install_leaves_no_copies_in_the_beam(home):
    p = main_sh(home, FAKE_TSH)
    assert p.returncode == 0, p.stdout + p.stderr
    assert not (home / "setup-beamsig.sh").exists() and not (home / "beamsig.tar.gz").exists()


def test_a_failed_cleanup_still_reports_a_finished_install(home):
    p = main_sh(home, '#!/bin/sh\n[ "$5" != rm ]\n')     # only tsh beams exec <beam> -- rm fails
    assert p.returncode == 0 and "beamsig is ready" in p.stdout, p.stdout + p.stderr


@pytest.mark.parametrize("files", [
    ["work/keep.txt"],
    ["bin/setup.sh", "beamsig/cli.py", "setup-beamsig.sh"],   # a plain checkout
])
def test_uninstall_refuses_to_delete_a_directory_that_is_not_ours(home, files):
    """Only a directory marked as an install is ours, however much it looks like one."""
    projects = home / "projects"
    for f in files:
        (projects / f).parent.mkdir(parents=True, exist_ok=True)
        (projects / f).write_text("mine")
    p = subprocess.run(["bash", os.path.join(ROOT, "setup-beamsig.sh"), "--uninstall"],
                       env={**os.environ, "BEAMSIG_DIR": str(projects),
                            "BEAMSIG_CONFIG_DIR": str(home / "cfg")},
                       capture_output=True, text=True)
    assert p.returncode != 0
    assert "refusing to delete" in p.stderr
    assert all((projects / f).exists() for f in files)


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


def setup_sh(home, python3):
    """Run bin/setup.sh in home, with python3 the given script."""
    (home / "stub").mkdir(exist_ok=True)
    (home / "stub" / "python3").write_text(python3)
    (home / "stub" / "python3").chmod(0o755)
    return subprocess.run(["bash", os.path.join(ROOT, "bin", "setup.sh")],
                          env={**os.environ, "BEAMSIG_HOME": str(home),
                               "PATH": f"{home / 'stub'}:{os.environ['PATH']}"},
                          capture_output=True, text=True)


@pytest.mark.parametrize("version, too_old", [((3, 9, 6), True), ((3, 10, 0), False)])
def test_setup_names_a_python3_that_is_too_old(tmp_path, version, too_old):
    """macOS ships Python 3.9.6, which used to fail deep in pip, on grpcio."""
    # This interpreter claiming another version, for setup's python3 -I -c <check>.
    p = setup_sh(tmp_path, f'#!/bin/sh\nexec {sys.executable} -I -c '
                           f'"import sys; sys.version_info = {version}; exec(sys.argv[1])" "$3"\n')
    assert ("3.10 or later" in p.stderr) == too_old, p.stdout + p.stderr
    if too_old:
        assert p.returncode == 1 and not (tmp_path / "venv").exists()
        assert "python3 is 3.9.6." in p.stderr, p.stderr


def beamsig_help(lab):
    return subprocess.run([os.path.join(ROOT, "bin", "beamsig"), "--help"],
                          env={**os.environ, "BEAMSIG_HOME": str(lab)}, capture_output=True, text=True)


def test_beamsig_does_not_run_from_a_venv_setup_did_not_finish(tmp_path):
    (tmp_path / "venv" / "bin").mkdir(parents=True)
    (tmp_path / "beamsig").symlink_to(os.path.join(ROOT, "beamsig"))
    # A venv a failed setup left: python runs, the packages are missing.
    (tmp_path / "venv" / "bin" / "python").write_text(f'#!/bin/sh\nexec {sys.executable} -S "$@"\n')
    (tmp_path / "venv" / "bin" / "python").chmod(0o755)
    p = beamsig_help(tmp_path)
    assert p.returncode == 1 and "Traceback" not in p.stderr and "bin/setup.sh" in p.stderr, p.stderr


@pytest.mark.parametrize("finished", [False, True])
def test_a_rerun_of_setup_rebuilds_the_venv_a_failed_run_left(tmp_path, finished):
    """The venv came from an older python3, or its python is gone since setup finished.
    A rerun used to keep it and fail."""
    (tmp_path / "venv" / "bin").mkdir(parents=True)
    (tmp_path / "venv" / "bin" / "python").write_text("#!/bin/sh\nexit 1\n")
    (tmp_path / "venv" / "bin" / "python").chmod(0o755)
    if finished:
        (tmp_path / "venv" / ".beamsig-ready").touch()
    for f in ("beamsig", "proto", "requirements.txt"):
        (tmp_path / f).symlink_to(os.path.join(ROOT, f))
    # python3 -m venv makes a venv of this interpreter, whose pip installs nothing.
    p = setup_sh(tmp_path, f'#!/bin/sh\n[ "$1 $2" = "-m venv" ] || exec {sys.executable} "$@"\n'
                           f'echo "$@" >> {tmp_path / "venv.log"}\n'
                           f'printf \'#!/bin/sh\\nexec {sys.executable} "$@"\\n\' > venv/bin/python\n'
                           "printf '#!/bin/sh\\n' > venv/bin/pip\n"
                           "chmod +x venv/bin/python venv/bin/pip\n")
    assert p.returncode == 0, p.stdout + p.stderr
    assert (tmp_path / "venv.log").read_text() == "-m venv --clear venv\n"
    assert beamsig_help(tmp_path).returncode == 0
