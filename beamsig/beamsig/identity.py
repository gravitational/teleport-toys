"""Find and parse a Beam's Teleport credentials.

Beams have shipped them in two layouts, and both are supported:

  * A tbot identity file (earlier Beams, $TELEPORT_IDENTITY_FILE, by default
    /var/run/tbot/identity/identity): a concatenation of PEM-ish blocks and
    OpenSSH one-liners:

      -----BEGIN PIV YUBIKEY PRIVATE KEY-----   (JSON hardware key reference, NOT a key)
      ecdsa-sha2-nistp256-cert-v01@openssh.com AAAA...   (SSH user cert)
      -----BEGIN CERTIFICATE-----               (x509 leaf, then CA chain)
      @cert-authority <hosts> ecdsa-... type=host  (SSH host CA, known_hosts format)

  * A tsh profile (current Beams, ~/.tsh): the same PIV reference in
    keys/<proxy>/<user>.key, the SSH certificate in
    keys/<proxy>/<user>-ssh/<cluster>-cert.pub, and the X.509 leaf in
    keys/<proxy>/<user>.crt.

Either way the private key is not there: the PIV reference names a key held
by the agent in $TELEPORT_LOGIN_AGENT_DIR (earlier: $TELEPORT_KEY_AGENT_DIR).
"""
import base64
import json
import os
import re
from dataclasses import dataclass, field

DEFAULT_IDENTITY = os.environ.get("TELEPORT_IDENTITY_FILE",
                                  "/var/run/tbot/identity/identity")
DEFAULT_AGENT_DIR = (os.environ.get("TELEPORT_LOGIN_AGENT_DIR")
                     or os.environ.get("TELEPORT_KEY_AGENT_DIR")
                     or "/var/run/tbot/identity")

PIV_SLOT_ENUM = {0x9A: 1, 0x9C: 2, 0x9D: 3, 0x9E: 4}


@dataclass
class HardwareKeyRef:
    serial_number: int
    slot_key: int             # raw PIV slot byte, e.g. 0x9A
    public_key_der: bytes
    touch_required: bool = False
    pin_required: bool = False
    pin_cache_ttl: int = 0

    @property
    def slot_enum(self) -> int:
        return PIV_SLOT_ENUM[self.slot_key]


@dataclass
class Identity:
    path: str
    ssh_cert_line: bytes = b""          # "ecdsa-...-cert-v01@openssh.com AAAA..."
    x509_leaf_pem: bytes = b""
    x509_chain_pem: list = field(default_factory=list)
    known_hosts_ca: list = field(default_factory=list)
    hw_key: HardwareKeyRef = None
    raw_private_key_pem: bytes = b""    # only set if a real key is present

    @property
    def ssh_cert_blob(self) -> bytes:
        parts = self.ssh_cert_line.split()
        return base64.b64decode(parts[1])


def tsh_home() -> str:
    return os.environ.get("TELEPORT_HOME") or os.path.expanduser("~/.tsh")


def _profile_paths(home: str = None):
    """(key, ssh certificate, x509 leaf) paths of the current tsh profile."""
    home = home or tsh_home()
    with open(os.path.join(home, "current-profile")) as f:
        profile = f.read().strip()
    user = cluster = ""
    with open(os.path.join(home, f"{profile}.yaml")) as f:
        for line in f:
            k, _, v = line.partition(":")
            if k.strip() == "user":
                user = v.strip()
            elif k.strip() == "cluster":
                cluster = v.strip()
    if not user or not re.fullmatch(r"[A-Za-z0-9@._-]+", user):
        raise ValueError(f"tsh profile {profile!r} names no usable user")
    cluster = cluster or profile
    keys = os.path.join(home, "keys", profile)
    return (os.path.join(keys, f"{user}.key"),
            os.path.join(keys, f"{user}-ssh", f"{cluster}-cert.pub"),
            os.path.join(keys, f"{user}.crt"))


def default_source() -> str:
    """Where load() will read from: an identity file, or a tsh home."""
    if os.environ.get("TELEPORT_IDENTITY_FILE") or os.path.exists(DEFAULT_IDENTITY):
        return DEFAULT_IDENTITY
    return tsh_home()


def load(path: str = None) -> Identity:
    """Load from `path` (an identity file or a tsh home directory), else from
    $TELEPORT_IDENTITY_FILE / the tbot identity file, else the tsh profile."""
    path = path or default_source()
    if os.path.isdir(path):
        return load_profile(path)
    with open(path, "r") as f:
        text = f.read()
    return _parse(text, path)


def load_profile(home: str = None) -> Identity:
    key_path, cert_path, crt_path = _profile_paths(home)
    text = ""
    for p in (key_path, cert_path, crt_path):
        if os.path.exists(p):
            with open(p) as f:
                text += f.read() + "\n"
    ident = _parse(text, home or tsh_home())
    if not ident.ssh_cert_line:
        raise ValueError(f"no SSH certificate at {cert_path}")
    return ident


def _parse(text: str, path: str) -> Identity:
    ident = Identity(path=path)

    # -- SSH certificate line
    for line in text.splitlines():
        if re.match(r"^(ssh-|ecdsa-|rsa-)\S*-cert-v01@openssh\.com\s+\S+", line):
            ident.ssh_cert_line = line.strip().encode()
        elif line.startswith("@cert-authority "):
            ident.known_hosts_ca.append(line.strip())

    # -- X.509 certs, leaf first
    certs = re.findall(
        r"-----BEGIN CERTIFICATE-----.*?-----END CERTIFICATE-----", text, re.S)
    if certs:
        ident.x509_leaf_pem = (certs[0] + "\n").encode()
        ident.x509_chain_pem = [(c + "\n").encode() for c in certs[1:]]

    # -- Private key block
    m = re.search(r"-----BEGIN ([A-Z0-9 ]*PRIVATE KEY)-----(.*?)-----END \1-----",
                  text, re.S)
    if m:
        label, body = m.group(1), m.group(2)
        if "PIV" in label:
            ref = json.loads(base64.b64decode("".join(body.split())))
            pol = ref.get("policy") or {}
            ident.hw_key = HardwareKeyRef(
                serial_number=ref["serial_number"],
                slot_key=ref["slot_key"],
                public_key_der=base64.b64decode(ref["public_key"]),
                touch_required=bool(pol.get("TouchRequired")),
                pin_required=bool(pol.get("PINRequired")),
                pin_cache_ttl=int(ref.get("pin_cache_ttl") or 0),
            )
        else:
            ident.raw_private_key_pem = m.group(0).encode()
    return ident
