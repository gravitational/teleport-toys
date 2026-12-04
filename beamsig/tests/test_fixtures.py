"""The committed fixtures are exactly what fixtures/make-fixtures.py produces."""
import os

from conftest import FIXTURES, fixture_path

# Every file in fixtures/ but the generator itself (__pycache__ is a folder).
GENERATED = sorted(n for n in os.listdir(FIXTURES)
                   if n != "make-fixtures.py" and os.path.isfile(fixture_path(n)))


def test_fixtures_are_reproducible(mint, tmp_path, monkeypatch, capsys):
    monkeypatch.setattr(mint, "HERE", str(tmp_path))
    mint.main()
    assert sorted(os.listdir(tmp_path)) == GENERATED
    for name in GENERATED:
        with open(tmp_path / name, "rb") as got, open(fixture_path(name), "rb") as want:
            assert got.read() == want.read(), f"fixtures/{name} is stale; rerun make-fixtures.py"
