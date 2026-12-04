import os

import pytest

from beamsig import discover
from conftest import CA_FP, fixture


@pytest.mark.parametrize("host", [
    "brisk-otter.beams.run", "example.beams.run", "a.b.beams.run",
    "brisk-otter.beams.sh",
])
def test_allowed_by_default(host):
    assert discover.allowed(host)


@pytest.mark.parametrize("host", [
    "beams.run", "evilbeams.run", "beams.run.evil.com", "evil.com",
    "brisk-otter.beams.run:8443", "user@brisk-otter.beams.run",
    "brisk-otter.beams.run/x", "https://brisk-otter.beams.run", "a..beams.run",
    "-x.beams.run", "127.0.0.1", "", "../etc", "evilbeams.sh",
])
def test_refused_by_default(host):
    assert not discover.allowed(host)


def test_offline_refuses_before_any_fetch(monkeypatch):
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: pytest.fail("fetched"))
    with pytest.raises(discover.DiscoveryRefused, match="offline"):
        discover.discover("example.beams.run", offline=True)


def test_outside_allowlist_refuses_before_any_fetch(monkeypatch):
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: pytest.fail("fetched"))
    with pytest.raises(discover.DiscoveryRefused, match="outside the discovery"):
        discover.discover("evil.example.com")


def test_junk_export_is_not_cached(monkeypatch, tmp_path):
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: b"<html>nope</html>")
    with pytest.raises(discover.DiscoveryRefused, match="no SSH CA"):
        discover.discover("example.beams.run", cache=str(tmp_path))
    assert list(tmp_path.iterdir()) == []


def test_discovered_ca_is_cached_and_flagged(monkeypatch, tmp_path):
    monkeypatch.setattr(discover, "fetch_ca",
                        lambda *a, **k: fixture("teleport-user-ca.txt"))
    got = discover.discover("example.beams.run", cache=str(tmp_path))
    assert [(a.cluster, a.fingerprint, a.discovered) for a in got] == [
        ("example.beams.run", CA_FP, True)]
    assert (tmp_path / "example.beams.run.ca").exists()


def test_a_pin_always_wins(monkeypatch, mint):
    """Pinned to one CA, the cluster is never asked for another."""
    os.makedirs(discover.default_store())
    with open(os.path.join(discover.default_store(), "example.beams.run.ca"), "w") as f:
        f.write(mint.ca_line("other CA"))
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: pytest.fail("fetched"))
    with pytest.raises(discover.PinConflict, match="not signed by the pinned CA"):
        discover.discover("example.beams.run")


def test_cache_lookup_needs_a_valid_cluster(tmp_path):
    """The cluster names a file under the cache, so it is checked first."""
    (tmp_path / "evil.ca").write_bytes(fixture("teleport-user-ca.txt"))
    (tmp_path / "cache").mkdir()
    with pytest.raises(discover.DiscoveryRefused, match="not a valid hostname"):
        discover.discover("../evil", cache=str(tmp_path / "cache"))


def test_empty_config_dir_is_the_default_not_the_current_folder(monkeypatch, tmp_path):
    monkeypatch.setenv("HOME", str(tmp_path))
    monkeypatch.setenv("BEAMSIG_CONFIG_DIR", "")
    assert discover.default_store() == str(tmp_path / ".config" / "beamsig" / "trusted")
