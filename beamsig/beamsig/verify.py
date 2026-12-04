"""Beam-specific verification of SSHSIG signatures made with a Teleport bot cert.

What this adds over `ssh-keygen -Y verify`:

  * requires the signature to carry a *certificate* (not a bare key)
  * verifies the certificate against a pinned Teleport SSH user CA
  * requires a `bot-name@goteleport.com` extension matching `beam-<uuid>`
  * checks a caller-supplied claimed time against the certificate window
  * surfaces bot instance id / delegation / roles / owner / alias

`ssh-keygen -Y verify` cannot do any of the beam-specific parts: it only
matches certificate *principals*, which on a beam are the generic Unix logins
`root` / `beams` and are shared by every user cert in the cluster.
"""
import base64
import datetime
import hashlib
import json
import os
import re
import shlex
from dataclasses import dataclass, field

from cryptography.exceptions import InvalidSignature

from . import sshcert, sshcrypto, sshsig
from .wire import Reader

# Hints give beamsig by its path: it is not on PATH, in a beam or on a laptop.
BEAMSIG = shlex.quote(os.path.join(
    os.path.dirname(os.path.dirname(os.path.abspath(__file__))), "bin", "beamsig"))

BOT_NAME_EXT = "bot-name@goteleport.com"
BOT_INSTANCE_EXT = "bot-instance-id@goteleport.com"
# The beam's UUID, and a protobuf delegation chain naming the owner and the
# beam (with its alias). Both are signed by the CA.
BEAM_ID_EXT = "beam-id@goteleport.com"
DELEGATION_CHAIN_EXT = "delegation@goteleport.com"
ROLES_EXT = "teleport-roles"
ROUTE_EXT = "teleport-route-to-cluster"
LOGIN_IP_EXT = "login-ip"

BEAM_BOT_RE = re.compile(
    r"^beam-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$")

CERT_TYPE_USER = 1


class VerifyError(Exception):
    """Verification failed. The message says exactly which check failed."""


class UnknownTenant(VerifyError):
    """The signature is self-consistent but its issuing CA is not pinned.

    Distinct from a bad signature: nothing is wrong with the bytes, we simply
    have no basis for trusting the tenant that issued the certificate. Callers
    should report this differently from tampering, and may offer to pin the
    cluster -- see beamsig.discover.
    """

    def __init__(self, message, cluster_claimed="", beam_id="", ca_fp=""):
        super().__init__(message)
        self.cluster_claimed = cluster_claimed
        self.beam_id = beam_id
        self.ca_fp = ca_fp


@dataclass
class Attestation:
    ok: bool = False
    namespace: str = ""
    payload_sha256: str = ""
    # beam identity
    beam_id: str = ""
    bot_name: str = ""
    bot_instance_id: str = ""
    owner: str = ""              # the human the beam acts for, NOT the signer
    key_id: str = ""             # cert Key ID: bot-beam-<uuid>
    beam_alias: str = ""         # from the delegation chain; "" if the cert has none
    # cluster -> owner -> beam, outermost first: [{"kind": "cluster"|"user"|
    # "beam", "name": ..., "beam_id": ... (beams)}]. Everything in it comes
    # from the certificate.
    delegation_chain: list = field(default_factory=list)
    roles: list = field(default_factory=list)
    principals: list = field(default_factory=list)
    login_ip: str = ""
    cluster: str = ""            # authoritative: the cluster of the matching anchor
    cluster_claimed: str = ""    # what the certificate itself says
    cluster_pinned: bool = False # the anchor carried a cluster label
    cluster_trust: str = ""      # "pinned" | "discovered" | "unlabelled"
    # crypto
    signing_key_fp: str = ""
    ca_fp: str = ""
    cert_serial: int = 0
    sig_algorithm: str = ""
    # time
    valid_after: int = 0
    valid_before: int = 0
    claimed_time: int = None
    claimed_time_source: str = ""
    warnings: list = field(default_factory=list)


def printable(s: str) -> str:
    """`s` with control and format characters shown as escapes.

    Everything a certificate says is attacker-chosen, and it ends up on a
    terminal: in `git log --show-signature`, in error messages, in `beamsig`
    output. A newline or an ANSI escape in a cluster name could otherwise
    print a fake `Good "git" signature` line.
    """
    if s.isprintable():
        return s
    return "".join(ch if ch.isprintable() else
                   (f"\\x{ord(ch):02x}" if ord(ch) < 0x100 else f"\\u{ord(ch):04x}")
                   for ch in s)


def _pb_fields(buf: bytes) -> list:
    """(field number, wire type, value) for each field of a protobuf message.

    Just enough protobuf to read the delegation chain without a schema:
    varints, length-delimited fields, and fixed 8- and 4-byte fields (wire
    types 1 and 5), which callers skip. Groups raise. The whole message is
    read, so a bad field anywhere raises, as in the extension's pbFields.
    """
    def varint(i):
        n = shift = 0
        while True:
            if i >= len(buf) or shift > 63:
                raise ValueError("truncated varint")
            b = buf[i]
            i += 1
            n |= (b & 0x7F) << shift
            shift += 7
            if b < 0x80:
                return n, i
    out = []
    i = 0
    while i < len(buf):
        key, i = varint(i)
        if key >> 32:  # keys are 32-bit; JS could not read a larger one exactly
            raise ValueError("bad field key")
        num, wt = key >> 3, key & 7
        if wt == 0:
            v, i = varint(i)
        elif wt in (1, 2, 5):
            n, i = varint(i) if wt == 2 else (8 if wt == 1 else 4, i)
            if i + n > len(buf):
                raise ValueError("truncated field")
            v, i = buf[i:i + n], i + n
        else:
            raise ValueError(f"unsupported wire type {wt}")
        out.append((num, wt, v))
    return out


def _pb_str(buf: bytes, num: int) -> str:
    for n, wt, v in _pb_fields(buf):
        if n == num and wt == 2:
            return printable(v.decode("utf-8", "replace"))
    return ""


def _pb_msg(buf: bytes, num: int) -> bytes:
    for n, wt, v in _pb_fields(buf):
        if n == num and wt == 2:
            return v
    return b""


def parse_delegation(value: bytes) -> list:
    """Decode the delegation@goteleport.com extension into its chain.

    The value is unpadded base64 of a protobuf whose repeated field 1 is the
    chain, outermost first. Each link is either a user (field 1: {1: name})
    or a bot (field 2: {1: bot name, 3: {1: beam id, 2: beam alias}}).
    Returns [{"kind": "user", "name": ...} | {"kind": "beam", "bot": ...,
    "beam_id": ..., "alias": ...}, ...]. Raises ValueError if malformed.
    """
    text = value.decode("ascii", "replace").strip().replace("-", "+").replace("_", "/")
    try:
        raw = base64.b64decode(text + "=" * (-len(text) % 4), validate=True)
    except Exception as e:
        raise ValueError(f"not base64: {e}")
    chain = []
    for num, wt, link in _pb_fields(raw):
        if num != 1 or wt != 2:
            continue
        user = _pb_msg(link, 1)
        bot = _pb_msg(link, 2)
        if user:
            chain.append({"kind": "user", "name": _pb_str(user, 1)})
        elif bot:
            beam = _pb_msg(bot, 3)
            chain.append({"kind": "beam", "bot": _pb_str(bot, 1),
                          "beam_id": _pb_str(beam, 1) if beam else "",
                          "alias": _pb_str(beam, 2) if beam else ""})
        else:
            chain.append({"kind": "unknown"})
    return chain


def chain_lines(att) -> list:
    """The delegation chain as a tree, like `tsh status`:

        cluster (example.beams.run)
        └── user (owner@example.com)
            └── beam (brisk-otter)
    """
    out = []
    for depth, link in enumerate(att.delegation_chain):
        label = f"{link['kind']} ({link.get('name') or link.get('beam_id') or '?'})"
        out.append(("    " * (depth - 1) + "└── " if depth else "") + label)
    return out


def cert_owner(cert) -> str:
    """The human a beam certificate acts for, without verifying anything."""
    raw = cert.extensions.get(DELEGATION_CHAIN_EXT)
    if raw:
        users = [x["name"] for x in parse_delegation(raw)
                 if x["kind"] == "user" and x["name"]]
        return users[0] if users else ""
    return ""


FOREVER = 0xFFFFFFFFFFFFFFFF   # an OpenSSH certificate that never expires


def _iso(v):
    if v >= FOREVER:
        return "forever"
    try:
        return datetime.datetime.fromtimestamp(v, datetime.timezone.utc).isoformat()
    except (ValueError, OverflowError, OSError):    # past year 9999, or before year 1
        return "out of range"


@dataclass
class TrustAnchor:
    """A pinned Teleport user CA, bound to the cluster it belongs to.

    The binding matters as soon as more than one tenant is trusted. A
    certificate's `teleport-route-to-cluster` extension is only a claim made by
    whichever CA signed it, so if two tenants are trusted, tenant A can mint a
    certificate claiming to be from tenant B. The authoritative cluster is
    therefore the one attached to the *pin*, never the one in the certificate.
    """
    blob: bytes
    cluster: str = ""      # "" means the pin carries no cluster label
    source: str = ""
    discovered: bool = False   # fetched over HTTPS rather than operator-placed

    @property
    def fingerprint(self) -> str:
        return fp(self.blob)


def norm_cluster(name: str) -> str:
    """A cluster name as compared with another: DNS names are case-insensitive,
    and `example.beams.run.` is `example.beams.run`. Mirrors normCluster in
    the extension's verify.js."""
    c = (name or "").strip().lower()
    return c[:-1] if c.endswith(".") else c


def _cluster_from_name(name: str) -> str:
    """Treat a trust-store filename like `example.teleport.sh.ca` as a label."""
    stem = re.sub(r"\.(ca|txt|pub|pem)$", "", os.path.basename(name))
    return stem if "." in stem and " " not in stem else ""


def parse_anchors(text: str, source: str, label: str = "",
                   discovered: bool = False) -> list:
    """Pull CA keys out of a Teleport export, allowed_signers or known_hosts.

    Teleport's /webapi/auth/export?type=user response ends with
    `clustername=<cluster>&type=user`, which is used as the cluster label when
    one was not supplied explicitly. That label is operator-asserted pin
    metadata -- it is not signed -- and it is trustworthy only because you
    fetched the file from that cluster over TLS and chose to pin it.
    """
    out = []
    for line in text.splitlines():
        line = line.strip()
        if not line or line.startswith("#"):
            continue
        cluster = label
        m = re.search(r"clustername=([^&\s]+)", line)
        if not cluster and m:
            cluster = m.group(1)
        for tok in line.split():
            if tok.startswith("AAAA"):
                try:
                    blob = base64.b64decode(tok)
                    Reader(blob).string()
                except Exception:
                    break
                out.append(TrustAnchor(blob=blob, cluster=cluster, source=source,
                                       discovered=discovered))
                break
    return out


def load_trust_anchors(sources, allow_empty: bool = False) -> list:
    """Build a trust store from files and/or directories.

    A directory is treated as a trust store: every file in it is a pin, and the
    filename (minus extension) is the cluster label, so dropping
    `other-tenant.teleport.sh.ca` in makes that tenant verifiable without
    touching anything else. Nothing here is specific to one tenant.
    """
    if isinstance(sources, (str, bytes)):
        sources = [sources]
    anchors = []
    for src in sources:
        if not src:
            continue
        if "://" in src:
            raise VerifyError(
                f"--ca takes a file or a directory, not a URL ({src}); pin the "
                f"cluster's CA with `{BEAMSIG} trust <cluster>` instead")
        if os.path.isdir(src):
            for name in sorted(os.listdir(src)):
                path = os.path.join(src, name)
                if not os.path.isfile(path):
                    continue
                with open(path, errors="replace") as f:
                    anchors += parse_anchors(f.read(), path,
                                              _cluster_from_name(name))
        else:
            # An explicit "cluster=path" pins the label regardless of content.
            label = ""
            if "=" in src and not os.path.exists(src):
                label, _, src = src.partition("=")
            with open(src, errors="replace") as f:
                anchors += parse_anchors(f.read(), src,
                                          label or _cluster_from_name(src))
    if not anchors and not allow_empty:
        raise VerifyError(f"no SSH CA public keys found in {sources}")
    return anchors


def fp(blob: bytes) -> str:
    return "SHA256:" + base64.b64encode(
        hashlib.sha256(blob).digest()).decode().rstrip("=")


def verify_sshsig(sig_bytes: bytes, payload: bytes, trust, 
                  namespace: str = "git", claimed_time: int = None,
                  claimed_time_source: str = "caller",
                  expect_beam_id: str = None,
                  expect_cluster: str = None) -> Attestation:
    """`trust` is a list of TrustAnchor."""

    att = Attestation()

    # ---- 1. parse the SSHSIG envelope
    try:
        s = sshsig.parse(sig_bytes)
    except Exception as e:
        raise VerifyError(f"malformed SSHSIG: {e}")
    if s.version != 1:
        raise VerifyError(f"unsupported SSHSIG version {s.version}")
    att.namespace = s.namespace
    att.payload_sha256 = hashlib.sha256(payload).hexdigest()
    if namespace is not None and s.namespace != namespace:
        raise VerifyError(
            f"namespace mismatch: signature is for {s.namespace!r}, "
            f"expected {namespace!r}")
    if s.hash_algorithm not in sshsig.HASHES:
        raise VerifyError(f"unsupported hash algorithm {s.hash_algorithm!r}")

    # ---- 2. the signature MUST carry a certificate, else there is no identity
    if not s.is_certificate:
        raise VerifyError(
            "signature carries a bare public key, not a certificate; "
            "no beam identity can be established (re-sign using the "
            "Teleport SSH certificate)")
    try:
        cert = sshcert.parse(s.publickey)
    except Exception as e:
        raise VerifyError(f"malformed certificate in signature: {e}")

    # ---- 3. the certificate must chain to a pinned Teleport user CA
    claimed = printable((cert.extensions.get(ROUTE_EXT, b"") or b"").decode("utf-8", "replace"))
    matched = None
    for anchor in trust:
        # A CA fetched for one cluster vouches only for certificates naming
        # that cluster; only an operator pin may vouch across clusters.
        if anchor.discovered and norm_cluster(anchor.cluster) != norm_cluster(claimed):
            continue
        try:
            sshcrypto.verify(anchor.blob, cert.signature, cert.signed_bytes)
            matched = anchor
            break
        except (InvalidSignature, ValueError):
            continue
    if matched is None:
        # Before reporting anything, establish whether the signature is at
        # least internally consistent: does it verify against the public key in
        # the certificate it carries? If so this is an untrusted tenant rather
        # than a corrupt signature, and saying so is the difference between
        # "someone tampered with this" and "we have never heard of that
        # cluster".
        self_ok = False
        try:
            # The CA the certificate names must have signed it, or ca_fp below is a forger's choice.
            sshcrypto.verify(cert.signature_key, cert.signature, cert.signed_bytes)
            sdata0 = sshsig.signed_data(s.namespace, s.hash_algorithm, payload,
                                        s.reserved)
            sshcrypto.verify(cert.pubkey_blob, s.signature, sdata0)
            self_ok = True
        except Exception:
            self_ok = False
        bot = printable((cert.extensions.get(BOT_NAME_EXT, b"") or b"").decode("utf-8", "replace"))
        m0 = BEAM_BOT_RE.match(bot or "")
        trusted = [(a.cluster or "?", a.fingerprint) for a in trust]
        if self_ok:
            # The signer picks the claimed cluster: quote it, so pasting the hint runs nothing else.
            raise UnknownTenant(
                "the signature is intact, but its issuing Teleport user CA "
                f"({fp(cert.signature_key)}) is not pinned. The certificate says "
                f"it came from cluster {claimed or '(unstated)'!r}. Pin that "
                f"cluster to verify it, e.g. `{BEAMSIG} trust "
                f"{shlex.quote(claimed) if claimed else '<cluster>'}`. Currently trusted: {trusted}",
                cluster_claimed=claimed, beam_id=(m0.group(1) if m0 else ""),
                ca_fp=fp(cert.signature_key))
        raise VerifyError(
            "certificate is not signed by any trusted Teleport user CA "
            f"(cert says CA={fp(cert.signature_key)}, trusted={trusted}), and the "
            "signature is not intact (tampered, or not made for this payload)")
    # The anchor that verified it, not merely the key the certificate names.
    att.ca_fp = matched.fingerprint
    att.signing_key_fp = fp(cert.pubkey_blob)
    att.cert_serial = cert.serial

    if cert.cert_type != CERT_TYPE_USER:
        raise VerifyError(f"certificate is not a user certificate "
                          f"(type={cert.cert_type})")

    # ---- 4. the SSHSIG signature itself, over the SSHSIG signed-data blob
    sdata = sshsig.signed_data(s.namespace, s.hash_algorithm, payload, s.reserved)
    try:
        att.sig_algorithm = sshcrypto.verify(cert.pubkey_blob, s.signature, sdata)
    except InvalidSignature:
        raise VerifyError(
            "signature does not match the payload (payload tampered, "
            "or signature does not belong to this payload)")
    except ValueError as e:
        raise VerifyError(f"signature could not be checked: {e}")

    # ---- 5. beam identity from the certificate extensions
    def ext(name):
        v = cert.extensions.get(name)
        return printable(v.decode("utf-8", "replace")) if v else ""

    att.bot_name = ext(BOT_NAME_EXT)
    att.bot_instance_id = ext(BOT_INSTANCE_EXT)
    att.key_id = printable(cert.key_id)
    # The owner and the beam's alias come from the signed delegation chain.
    chain_raw = cert.extensions.get(DELEGATION_CHAIN_EXT)
    if chain_raw:
        try:
            chain = parse_delegation(chain_raw)
        except ValueError as e:
            raise VerifyError(f"malformed {DELEGATION_CHAIN_EXT} extension: {e}")
        att.owner = cert_owner(cert)
        beams = [x for x in chain if x["kind"] == "beam"]
        if beams:
            att.beam_alias = beams[-1].get("alias", "")
    att.principals = [printable(x) for x in cert.valid_principals]
    att.login_ip = ext(LOGIN_IP_EXT)
    # The certificate's own cluster extension is a CLAIM, scoped to whoever
    # signed it. The authoritative value is the cluster bound to the pin that
    # verified the certificate.
    att.cluster_claimed = ext(ROUTE_EXT)
    att.cluster = matched.cluster or att.cluster_claimed
    att.cluster_pinned = bool(matched.cluster)
    att.cluster_trust = ("discovered" if matched.discovered
                         else "pinned" if matched.cluster else "unlabelled")
    if matched.discovered:
        att.warnings.append(
            f"the CA for {att.cluster!r} was discovered over HTTPS, not pinned")
    if not matched.cluster:
        att.warnings.append(
            "the trust anchor carries no cluster label, so the cluster name "
            f"{att.cluster_claimed!r} is taken from the certificate and is not "
            "independently verified; label the pin (e.g. name the trust-store "
            "file <cluster>.ca) to bind it")
    elif att.cluster_claimed and att.cluster_claimed != matched.cluster:
        # Legitimate in a root/leaf trusted-cluster setup, so not fatal, but it
        # is also exactly what cross-tenant spoofing looks like.
        att.warnings.append(
            f"certificate claims cluster {att.cluster_claimed!r} but was signed "
            f"by the CA pinned for {matched.cluster!r}; treating "
            f"{matched.cluster!r} as authoritative")
    if expect_cluster and not matched.cluster:
        raise VerifyError(
            f"cannot check --cluster {expect_cluster!r}: the trust anchor that "
            "verified this certificate carries no cluster label, so the only "
            f"cluster name is the certificate's own claim ({att.cluster_claimed!r})")
    if expect_cluster and att.cluster != expect_cluster:
        raise VerifyError(
            f"cluster mismatch: signature verifies under the "
            f"{att.cluster_trust} CA for {att.cluster!r}, expected "
            f"{expect_cluster!r}")
    roles_raw = ext(ROLES_EXT)
    if roles_raw:
        try:
            # Decoding JSON can turn `\u001b` back into a real ESC, so escape again.
            att.roles = [printable(str(r)) for r in json.loads(roles_raw).get("roles", [])]
        except Exception:
            att.warnings.append(f"could not parse teleport-roles: {roles_raw!r}")

    if not att.bot_name:
        raise VerifyError(
            "certificate has no bot-name@goteleport.com extension: this is "
            "an ordinary Teleport user certificate, not a beam identity")
    m = BEAM_BOT_RE.match(att.bot_name)
    if not m:
        raise VerifyError(
            f"bot-name {att.bot_name!r} is not of the form beam-<uuid>; "
            "this is a Machine ID bot but not a beam")
    att.beam_id = m.group(1)
    # Where the certificate also says which beam it is, in the dedicated
    # extension or the delegation chain, all of them must agree.
    named = {att.beam_id, ext(BEAM_ID_EXT) or att.beam_id}
    if chain_raw:
        named |= {x["beam_id"] for x in chain
                  if x["kind"] == "beam" and x.get("beam_id")}
    if len(named) != 1:
        raise VerifyError(
            f"certificate names more than one beam: {sorted(named)}")
    if expect_beam_id and att.beam_id != expect_beam_id:
        raise VerifyError(
            f"beam id mismatch: signature is from beam {att.beam_id}, "
            f"expected {expect_beam_id}")
    if not att.bot_instance_id:
        att.warnings.append("no bot-instance-id extension")

    # The provenance, root first: the cluster that issued the certificate, the
    # person it acts for, and the beam, as signed into delegation@goteleport.com.
    links = [{"kind": "cluster", "name": att.cluster}]
    if chain_raw:
        for x in chain:
            if x["kind"] == "user":
                links.append({"kind": "user", "name": x["name"]})
            elif x["kind"] == "beam":
                links.append({"kind": "beam", "name": x.get("alias", ""),
                              "beam_id": x.get("beam_id", "")})
    att.delegation_chain = links

    # ---- 6. time window
    att.valid_after = cert.valid_after
    att.valid_before = cert.valid_before
    att.claimed_time = claimed_time
    att.claimed_time_source = claimed_time_source
    if claimed_time is not None:
        if not (cert.valid_after <= claimed_time < cert.valid_before):
            raise VerifyError(
                f"claimed time {claimed_time} ({_iso(claimed_time)}) is outside "
                f"the certificate validity window "
                f"{_iso(cert.valid_after)} .. {_iso(cert.valid_before)}; "
                f"the timestamp is self-reported and does not match when the "
                f"signing certificate was valid")
    else:
        att.warnings.append(
            "no claimed time supplied: nothing checks when this was signed. The "
            "certificate window shown is one the signer chose (any certificate "
            "the beam ever held), so it does not bound the time either")

    att.ok = True
    return att


def render(att: Attestation) -> str:
    L = []
    L.append("BEAM SIGNATURE ATTESTATION")
    L.append("=" * 64)
    L.append(f"  result               : {'VERIFIED' if att.ok else 'FAILED'}")
    L.append(f"  namespace            : {att.namespace}")
    L.append(f"  payload sha256       : {att.payload_sha256}")
    L.append("")
    L.append("  -- delegation chain --   (signer: the beam; the owner did not sign)")
    for line in chain_lines(att):
        L.append(f"  {line}")
    L.append("")
    L.append("  -- signed by --")
    L.append(f"  beam id              : {att.beam_id}")
    if att.beam_alias:
        L.append(f"  beam alias           : {att.beam_alias}   (in the certificate)")
    L.append(f"  bot name             : {att.bot_name}")
    L.append(f"  bot instance id      : {att.bot_instance_id}   (stable per beam boot)")
    suffix = {"pinned": "   (pinned CA)",
              "discovered": "   (CA discovered over HTTPS)",
              "unlabelled": "   (from the certificate; CA carries no cluster label)"}
    L.append(f"  teleport cluster     : {att.cluster}"
             + suffix.get(att.cluster_trust, ""))
    if att.cluster_claimed and att.cluster_claimed != att.cluster:
        L.append(f"  cluster claimed      : {att.cluster_claimed}   (NOT authoritative)")
    if att.owner:
        L.append(f"  owner                : {att.owner}   (the human the beam acts for, NOT the signer)")
    L.append(f"  cert Key ID          : {att.key_id}")
    L.append(f"  teleport roles       : {', '.join(att.roles)}")
    L.append(f"  cert principals      : {', '.join(att.principals)}")
    L.append(f"  login ip             : {att.login_ip}")
    L.append("")
    L.append("  -- crypto --")
    L.append(f"  signing key          : {att.signing_key_fp}")
    L.append(f"  issuing CA           : {att.ca_fp}")
    L.append(f"  signature algorithm  : {att.sig_algorithm}")
    L.append("")
    L.append("  -- time --")
    L.append(f"  cert valid after     : {att.valid_after} {_iso(att.valid_after)}")
    L.append(f"  cert valid before    : {att.valid_before} {_iso(att.valid_before)}")
    if att.claimed_time is not None:
        L.append(f"  claimed time         : {att.claimed_time} "
                 f"{_iso(att.claimed_time)}  (from {att.claimed_time_source})")
        L.append("  claimed time in window: yes")
    else:
        L.append("  claimed time         : (none supplied)")
    if att.warnings:
        L.append("")
        L.append("  -- warnings --")
        for w in att.warnings:
            L.append(f"  ! {w}")
    return "\n".join(L)
