#!/usr/bin/env python3
"""Regenerate the synthetic fixtures in this directory.

    python3 fixtures/make-fixtures.py

The fixtures have the same shape as signatures made on a real Beam: an SSHSIG
that embeds a Teleport user certificate whose extensions name the beam, plus
the cluster's CA exports. They are minted here, offline, so no real cluster's
CA or certificate is committed.

Every key is derived from a fixed, public seed, so this script is
reproducible and needs no key files. It also means that ANYONE can mint
certificates under the fixture CA. Never pin it anywhere but a test.

Needs only `cryptography`. The output is byte-for-byte stable: ECDSA uses
deterministic nonces (RFC 6979).
"""
import base64
import hashlib
import json
import os
import sys

from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.dirname(HERE))
from beamsig import attest, sshcrypto, sshsig  # noqa: E402
from beamsig.wire import Writer  # noqa: E402

CLUSTER = "example.beams.run"
BEAM_ID = "3c9e1f7a-5b2d-4e8c-a61f-9d04b7e2c58a"
BEAM_ALIAS = "copper-kite"
BOT_INSTANCE_ID = "7d2a9c41-0e8b-4f63-b5d7-2a1c6e9f3b80"
DELEGATION_SESSION_ID = "5e8b3f2d-9c47-4a1e-8d06-b3f7a2c9e514"
OWNER = "owner@example.com"
LOGIN_IP = "203.0.113.17"
ROLES = ["editor", "access", "auditor", "beam-user"]
PRINCIPALS = ["root", "beams", "-teleport-internal-join"]
# A 61 minute window, as tbot issues them.
VALID_AFTER = 1791210987   # 2026-10-05T14:36:27Z
VALID_BEFORE = 1791214647  # 2026-10-05T15:37:27Z
SIGNED_AT = "2026-10-05T15:15:40.570576+00:00"

TRAITS = {
    "aws_role_arns": None, "azure_identities": None, "db_names": None,
    "db_roles": None, "db_users": None, "gcp_service_accounts": None,
    "host_user_gid": [""], "host_user_uid": [""], "kubernetes_groups": None,
    "kubernetes_users": None, "linux_desktop_logins": None, "logins": ["root"],
    "mcp_tools": ["parallel"], "windows_logins": None,
}

# A beam on current Beams, whose certificate carries beam-id@ and a
# delegation@ chain (owner -> beam, with the alias), has a bot Key ID, and
# lives about 12 hours.
DELEGATED_BEAM_ID = "6f1c8a52-3d4e-4b7a-9c21-0e5d7b8a9f34"
DELEGATED_ALIAS = "brisk-otter"
DELEGATED_BOT_INSTANCE_ID = "0b7e2f4c-9a13-4d58-8e6b-3c2f1a9d7e05"
DELEGATED_VALID_AFTER = 1796057564   # 2026-11-30T16:52:44Z
DELEGATED_VALID_BEFORE = 1796100819  # 2026-12-01T04:53:39Z
DELEGATED_SIGNED_AT = 1796058000

KEYTYPE = "ecdsa-sha2-nistp256"
CERT_TYPE = KEYTYPE + "-cert-v01@openssh.com"


def seeded_key(label: str) -> ec.EllipticCurvePrivateKey:
    n = 0xFFFFFFFF00000000FFFFFFFFFFFFFFFFBCE6FAADA7179E84F3B9CAC2FC632551
    seed = hashlib.sha256(b"beamsig fixture: " + label.encode()).digest()
    return ec.derive_private_key(int.from_bytes(seed, "big") % (n - 1) + 1,
                                 ec.SECP256R1())


def pubkey_blob(key) -> bytes:
    return Writer().string(KEYTYPE).string("nistp256").string(point(key)).bytes()


def point(key) -> bytes:
    return key.public_key().public_bytes(
        serialization.Encoding.X962,
        serialization.PublicFormat.UncompressedPoint)


def ssh_sign(key, data: bytes) -> bytes:
    der = key.sign(data, ec.ECDSA(hashes.SHA256(), deterministic_signing=True))
    return sshcrypto.der_to_ssh_ecdsa_sig(KEYTYPE, der)


def options(pairs: dict) -> bytes:
    # Teleport wraps each non-empty value in a second string layer, like
    # OpenSSH does. Names must be sorted.
    w = Writer()
    for name in sorted(pairs):
        value = pairs[name]
        w.string(name)
        w.string(Writer().string(value).bytes() if value else b"")
    return w.bytes()


def pb_field(num: int, payload: bytes) -> bytes:
    """A length-delimited protobuf field (lengths here are < 2**14)."""
    def varint(n):
        out = b""
        while True:
            b, n = n & 0x7F, n >> 7
            out += bytes([b | (0x80 if n else 0)])
            if not n:
                return out
    return varint(num << 3 | 2) + varint(len(payload)) + payload


def delegation_chain(owner: str, beam_id: str, alias: str) -> str:
    """delegation@goteleport.com: unpadded base64 of the chain, as observed."""
    user = pb_field(1, pb_field(1, owner.encode()))
    beam = pb_field(2, pb_field(1, f"beam-{beam_id}".encode())
                    + pb_field(3, pb_field(1, beam_id.encode())
                               + pb_field(2, alias.encode())))
    raw = pb_field(1, user) + pb_field(1, beam)
    return base64.b64encode(raw).decode().rstrip("=")


def delegated_certificate(ca, beam_key, owner=OWNER, beam_id=DELEGATED_BEAM_ID,
                          alias=DELEGATED_ALIAS, beam_id_ext=None) -> bytes:
    exts = {
        "beam-id@goteleport.com": beam_id if beam_id_ext is None else beam_id_ext,
        "bot-instance-id@goteleport.com": DELEGATED_BOT_INSTANCE_ID,
        "bot-name@goteleport.com": f"beam-{beam_id}",
        "delegation@goteleport.com": delegation_chain(owner, beam_id, alias),
        "join-token@goteleport.com": f"beam-{beam_id}",
        "login-ip": LOGIN_IP,
        "permit-agent-forwarding": "",
        "permit-port-forwarding": "",
        "permit-pty": "",
        "private-key-policy": "none",
        "teleport-roles": json.dumps(
            {"roles": ["beam", *ROLES, f"bot-beam-{beam_id}"]}, separators=(",", ":")),
        "teleport-route-to-cluster": CLUSTER,
        "teleport-traits": json.dumps({
            "host_user_gid": [""], "host_user_uid": [""], "logins": ["root"],
            "mcp_tools": ["parallel"], "teleport.internal/beams/id": [beam_id],
            "teleport.internal/beams/phase-owner": [owner],
        }, separators=(",", ":")),
    }
    return certificate(ca, beam_key, f"bot-beam-{beam_id}", exts,
                       DELEGATED_VALID_AFTER, DELEGATED_VALID_BEFORE,
                       b"beamsig fixture: delegated nonce")


def beam_certificate(ca, beam_key, cluster=None) -> bytes:
    exts = {
        "bot-instance-id@goteleport.com": BOT_INSTANCE_ID,
        "bot-name@goteleport.com": f"beam-{BEAM_ID}",
        "delegation-session-id@goteleport.com": DELEGATION_SESSION_ID,
        "disallow-reissue": "",
        "login-ip": LOGIN_IP,
        "permit-agent-forwarding": "",
        "permit-port-forwarding": "",
        "permit-pty": "",
        "private-key-policy": "none",
        "teleport-roles": json.dumps({"roles": ROLES}, separators=(",", ":")),
        "teleport-route-to-cluster": cluster or CLUSTER,
        "teleport-traits": json.dumps(TRAITS, separators=(",", ":")),
    }
    # Key ID: on earlier Beams, the owner the beam impersonates.
    return certificate(ca, beam_key, OWNER, exts, VALID_AFTER, VALID_BEFORE,
                       b"beamsig fixture: nonce")


def certificate(ca, beam_key, key_id, exts, valid_after, valid_before,
                nonce_seed) -> bytes:
    principals = Writer()
    for p in PRINCIPALS:
        principals.string(p)
    body = (Writer()
            .string(CERT_TYPE)
            .string(hashlib.sha256(nonce_seed).digest())
            .string("nistp256")
            .string(point(beam_key))
            .u64(0)            # serial: Teleport issues 0
            .u32(1)            # user certificate
            .string(key_id)
            .string(principals.bytes())
            .u64(valid_after)
            .u64(valid_before)
            .string(b"")       # no critical options
            .string(options(exts))
            .string(b"")       # reserved
            .string(pubkey_blob(ca))
            .bytes())
    return body + Writer().string(ssh_sign(ca, body)).bytes()


def sshsig_over(key, publickey: bytes, message: bytes, namespace: str) -> bytes:
    sdata = sshsig.signed_data(namespace, "sha512", message)
    return sshsig.armor(sshsig.build(publickey, namespace, "sha512",
                                     ssh_sign(key, sdata)))


def ca_line(label: str, cluster: str = "") -> str:
    """seeded_key(label) as a CA line; with a cluster, in the shape
    /webapi/auth/export?type=user returns."""
    b64 = base64.b64encode(pubkey_blob(seeded_key(label))).decode()
    return (f"cert-authority {KEYTYPE} {b64}"
            + (f" clustername={cluster}&type=user" if cluster else "") + "\n")


def signed_commit(tree: str, when: int, tz: str = "+0000", ca: str = "user CA") -> bytes:
    """A commit object signed by the fixture beam under the CA seeded by `ca`,
    built by hand so no agent is needed."""
    payload = (f"tree {tree}\n"
               f"author beam-{BEAM_ID} <{OWNER}> {when} {tz}\n"
               f"committer beam-{BEAM_ID} <{OWNER}> {when} {tz}\n"
               "\na beam did this\n").encode()
    key = seeded_key("beam key")
    sig = sshsig_over(key, beam_certificate(seeded_key(ca), key), payload, "git")
    head, body = payload.split(b"\n\n", 1)
    return head + b"\ngpgsig " + sig.rstrip(b"\n").replace(b"\n", b"\n ") + b"\n\n" + body


def write(name: str, data):
    if isinstance(data, str):
        data = data.encode()
    with open(os.path.join(HERE, name), "wb") as f:
        f.write(data)
    print(f"  fixtures/{name}")


def main():
    user_ca = seeded_key("user CA")
    beam_key = seeded_key("beam key")
    cert = beam_certificate(user_ca, beam_key)

    user_b64 = base64.b64encode(pubkey_blob(user_ca)).decode()
    write("teleport-user-ca.txt", ca_line("user CA", CLUSTER))
    # An allowed_signers line trusting the user CA for any principal.
    write("allowed_signers",
          f"* cert-authority {KEYTYPE} {user_b64} teleport-user-ca {CLUSTER} "
          f"clustername={CLUSTER}&type=user\n")

    msg = b"payload for beamsig experiment 2\n"
    write("msg.txt", msg)
    write("sig-from-cert.sig", sshsig_over(beam_key, cert, msg, "git"))
    # Same key and payload, but a bare key: valid, and carries no identity.
    write("sig-from-key.sig",
          sshsig_over(beam_key, pubkey_blob(beam_key), msg, "git"))

    # An artifact that claims a time near the start of the certificate window.
    # It verifies, which is the point: the signer chooses which certificate,
    # and so which window, a verifier sees.
    back = b"this artifact claims to be from early in the beam life\n"
    write("backdated.txt", back)
    write("backdated.sig",
          sshsig_over(beam_key, cert, back, "beamsig.artifact.v1"))

    # The same payload, signed by a beam on current Beams.
    write("sig-delegated.sig",
          sshsig_over(seeded_key("delegated beam key"),
                      delegated_certificate(user_ca, seeded_key("delegated beam key")),
                      msg, "git"))

    # Certified by the real CA, but not for a beam: an ordinary user, and a
    # Machine ID bot that is not a beam.
    for name, exts in (("sig-user-cert.sig", {}),
                       ("sig-other-bot.sig", {"bot-name@goteleport.com": "bot-x"})):
        write(name, sshsig_over(
            beam_key, certificate(user_ca, beam_key, OWNER, exts, VALID_AFTER,
                                  VALID_BEFORE, b"beamsig fixture: " + name.encode()),
            msg, "git"))

    # A forgery: the same beam and cluster, but certified by a rogue CA.
    write("sig-forged.sig",
          sshsig_over(beam_key, beam_certificate(seeded_key("rogue CA"), beam_key),
                      msg, "git"))
    # The same forgery, claiming the cluster in upper case and with a trailing
    # dot: a pin must still catch both spellings.
    for name, claim in (("sig-forged-upper.sig", "EXAMPLE.beams.run"),
                        ("sig-forged-dot.sig", CLUSTER + ".")):
        write(name, sshsig_over(
            beam_key, beam_certificate(seeded_key("rogue CA"), beam_key, claim),
            msg, "git"))

    subjects = []
    for name, body in (("out1.bin", b"beamsig attestation subject 1\n"),
                       ("out2.bin", b"beamsig attestation subject 2\n")):
        write(name, body)
        subjects.append({"name": name,
                         "digest": {"sha256": hashlib.sha256(body).hexdigest()}})
    stmt = {
        "_type": attest.STATEMENT_TYPE,
        "subject": subjects,
        "predicateType": attest.PREDICATE_TYPE,
        "predicate": {"selfReported": {
            "beamAlias": BEAM_ALIAS, "beamId": BEAM_ID, "cluster": CLUSTER,
            "signedAt": SIGNED_AT,
            "note": ("beamAlias and signedAt are NOT bound by the Teleport "
                     "certificate and must be treated as unverified claims"),
        }},
    }
    env = attest.build_envelope(
        stmt, lambda payload, ns: sshsig_over(beam_key, cert, payload, ns))
    write("attestation-bundle.json", json.dumps(env, indent=2, sort_keys=True) + "\n")


if __name__ == "__main__":
    main()
