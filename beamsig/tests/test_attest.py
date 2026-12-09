import base64
import json

import pytest

from beamsig import attest
from conftest import fixture


def envelope():
    return json.loads(fixture("attestation-bundle.json"))


def test_opens_the_fixture():
    stmt, raw, sig = attest.open_envelope(envelope())
    assert [s["name"] for s in stmt["subject"]] == ["out1.bin", "out2.bin"]
    assert raw == attest.canonical(stmt)
    assert sig.startswith(b"-----BEGIN SSH SIGNATURE-----")


@pytest.mark.parametrize("mutate, message", [
    (lambda e: e.update(payloadType="text/plain"), "payloadType"),
    (lambda e: e.pop("payload"), "payload"),
    (lambda e: e.update(payload="***"), "payload"),
    (lambda e: e.update(signatures=[]), "exactly 1 signature"),
    (lambda e: e.update(signatures=[{}]), "sshsig"),
    (lambda e: e.update(payload=base64.b64encode(b'{"b":1, "a":2}').decode()),
     "canonical"),
    (lambda e: e.update(payload=base64.b64encode(
        attest.canonical({"subject": [{"name": "x"}]})).decode()), "subjects"),
])
def test_malformed_envelopes_raise_value_error(mutate, message):
    env = envelope()
    mutate(env)
    with pytest.raises(ValueError, match=message):
        attest.open_envelope(env)


def test_not_an_object():
    with pytest.raises(ValueError):
        attest.open_envelope([])


@pytest.mark.parametrize("name, ok", [
    ("out1.bin", True), ("a b.txt", True),
    ("", False), (".", False), ("..", False), ("../etc/passwd", False),
    ("/etc/passwd", False), ("dir/file", False), ("a\\b", False),
    ("a\0b", False), (None, False),
])
def test_safe_subject_name(name, ok):
    assert attest.safe_subject_name(name) is ok
