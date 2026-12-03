"""An in-toto-flavoured attestation envelope for beam-signed artifacts.

Envelope layout (DSSE-like, but using SSHSIG as the signature primitive so
that stock OpenSSH tooling can at least inspect it):

    {
      "payloadType": "application/vnd.beamsig.statement+json",
      "payload":     "<base64 of the canonical statement JSON>",
      "signatures": [{"sshsig": "<armored SSHSIG over the raw statement>"}]
    }

The statement is signed in the SSHSIG namespace "beamsig.attestation.v1".
Every beam fact that a verifier should rely on is taken from the certificate
embedded in the SSHSIG, NOT from the statement body. Fields in the statement
that cannot be proved (notably the beam alias and the wall-clock signing time)
live under `selfReported` and are rendered as untrusted.
"""
import base64
import binascii
import datetime
import hashlib
import json
import os

STATEMENT_TYPE = "https://github.com/gravitational/teleport-toys/beamsig/Statement/v1"
PREDICATE_TYPE = "https://github.com/gravitational/teleport-toys/beamsig/BeamProvenance/v1"
PAYLOAD_TYPE = "application/vnd.beamsig.statement+json"
NAMESPACE = "beamsig.attestation.v1"


def canonical(obj) -> bytes:
    """Deterministic JSON: sorted keys, no insignificant whitespace."""
    return json.dumps(obj, sort_keys=True, separators=(",", ":")).encode()


def digest_file(path: str) -> str:
    h = hashlib.sha256()
    with open(path, "rb") as f:
        for chunk in iter(lambda: f.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def build_statement(subjects, predicate_extra=None) -> dict:
    now = datetime.datetime.now(datetime.timezone.utc)
    stmt = {
        "_type": STATEMENT_TYPE,
        "subject": subjects,
        "predicateType": PREDICATE_TYPE,
        "predicate": {
            # Anything here is ADVISORY. The authoritative copy of beam id,
            # bot instance id, cluster, roles and the validity window comes
            # from the certificate inside the signature.
            "selfReported": {
                "beamAlias": os.environ.get("BEAM_ALIAS", ""),
                "beamId": os.environ.get("BEAM_ID", ""),
                "cluster": os.environ.get("TELEPORT_CLUSTER", ""),
                "signedAt": now.isoformat(),
                "note": ("beamAlias and signedAt are NOT bound by the Teleport "
                         "certificate and must be treated as unverified claims"),
            },
        },
    }
    if predicate_extra:
        stmt["predicate"].update(predicate_extra)
    return stmt


def build_envelope(statement: dict, sign_fn) -> dict:
    payload = canonical(statement)
    sig = sign_fn(payload, NAMESPACE)
    return {
        "payloadType": PAYLOAD_TYPE,
        "payload": base64.b64encode(payload).decode(),
        "signatures": [{"sshsig": sig.decode()}],
    }


def safe_subject_name(name) -> bool:
    """A subject is named by a plain file name, never a path."""
    return (isinstance(name, str) and name not in ("", ".", "..")
            and "/" not in name and "\\" not in name and "\0" not in name)


def open_envelope(env: dict):
    """Return (statement_dict, raw_payload_bytes, armored_sshsig_bytes).

    Raises ValueError for anything malformed.
    """
    if not isinstance(env, dict):
        raise ValueError("envelope is not a JSON object")
    if env.get("payloadType") != PAYLOAD_TYPE:
        raise ValueError(f"unexpected payloadType {env.get('payloadType')!r}")
    try:
        raw = base64.b64decode(env["payload"], validate=True)
    except (KeyError, TypeError, binascii.Error):
        raise ValueError("envelope has no valid base64 payload")
    stmt = json.loads(raw)
    if canonical(stmt) != raw:
        raise ValueError("payload is not canonical JSON; refusing to verify "
                         "(a non-canonical payload allows two readings of the "
                         "same signed bytes)")
    sigs = env.get("signatures") or []
    if not isinstance(sigs, list):
        raise ValueError("signatures is not a list")
    if len(sigs) != 1:
        raise ValueError(f"expected exactly 1 signature, got {len(sigs)}")
    sig = sigs[0].get("sshsig") if isinstance(sigs[0], dict) else None
    if not isinstance(sig, str):
        raise ValueError("signature has no sshsig field")
    subjects = stmt.get("subject") if isinstance(stmt, dict) else None
    if not isinstance(subjects, list) or not all(
            isinstance(x, dict) and isinstance(x.get("name"), str)
            and isinstance(x.get("digest"), dict)
            and isinstance(x["digest"].get("sha256"), str)
            for x in subjects):
        raise ValueError("statement subjects are malformed")
    return stmt, raw, sig.encode()
