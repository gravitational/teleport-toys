import pytest

from beamsig import discover


@pytest.mark.parametrize("host", [
    "brisk-otter.beams.run", "example.beams.run", "a.b.beams.run",
    # staging tenants are allowed whenever discovery is on
    "brisk-otter.beams.sh",
])
def test_allowed_by_default(host):
    assert discover.allowed(host, discover.allow_patterns())


@pytest.mark.parametrize("host", [
    "beams.run", "evilbeams.run", "beams.run.evil.com", "evil.com",
    "brisk-otter.beams.run:8443", "user@brisk-otter.beams.run",
    "brisk-otter.beams.run/x", "https://brisk-otter.beams.run", "a..beams.run",
    "-x.beams.run", "127.0.0.1", "", "../etc", "evilbeams.sh",
])
def test_refused_by_default(host):
    assert not discover.allowed(host, discover.allow_patterns())


def test_explicit_patterns_replace_the_default():
    assert discover.allowed("ci.corp.example", ["*.corp.example"])
    assert not discover.allowed("brisk-otter.beams.run", ["*.corp.example"])
    # ...staging tenants included
    assert not discover.allowed("brisk-otter.beams.sh", ["*.corp.example"])
    assert not discover.allowed("brisk-otter.beams.sh", discover.allow_patterns(["*.beams.run"]))
    assert discover.allowed("brisk-otter.beams.sh", discover.allow_patterns(["*.beams.sh"]))


def test_no_patterns_allows_nothing():
    assert not discover.allowed("brisk-otter.beams.sh", [])
    assert not discover.allowed("brisk-otter.beams.run", [""])


def test_env_patterns(monkeypatch):
    monkeypatch.setenv("BEAMSIG_DISCOVER_ALLOW", "*.corp.example, x.example")
    assert discover.allow_patterns() == ["*.corp.example", "x.example"]
    assert discover.allow_patterns(["a.example"]) == [
        "a.example", "*.corp.example", "x.example"]


def test_default_patterns_do_not_advertise_staging():
    assert discover.allow_patterns() == ["*.beams.run"]


def test_offline_refuses_before_any_fetch(monkeypatch):
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: pytest.fail("fetched"))
    with pytest.raises(discover.DiscoveryRefused, match="offline"):
        discover.discover("example.beams.run", patterns=["*.beams.run"], offline=True)


def test_outside_allowlist_refuses_before_any_fetch(monkeypatch):
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: pytest.fail("fetched"))
    with pytest.raises(discover.DiscoveryRefused, match="outside the discovery"):
        discover.discover("evil.example.com", patterns=["*.beams.run"])


def test_junk_export_is_not_cached(monkeypatch, tmp_path):
    monkeypatch.setattr(discover, "fetch_ca", lambda *a, **k: b"<html>nope</html>")
    with pytest.raises(discover.DiscoveryRefused, match="no SSH CA"):
        discover.discover("example.beams.run", patterns=["*.beams.run"],
                          cache=str(tmp_path))
    assert list(tmp_path.iterdir()) == []


def test_discovered_ca_is_cached_and_flagged(monkeypatch, tmp_path):
    from conftest import CA_FP, fixture
    monkeypatch.setattr(discover, "fetch_ca",
                        lambda *a, **k: fixture("teleport-user-ca.txt"))
    got = discover.discover("example.beams.run", patterns=["*.beams.run"],
                            cache=str(tmp_path))
    assert [(a.cluster, a.fingerprint, a.discovered) for a in got] == [
        ("example.beams.run", CA_FP, True)]
    assert (tmp_path / "example.beams.run.ca").exists()
