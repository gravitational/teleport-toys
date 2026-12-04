"""Find and parse a Beam's Teleport credentials, in its tsh profile (~/.tsh).

keys/<proxy>/<user>.key holds a PIV reference (-----BEGIN PIV YUBIKEY PRIVATE
KEY-----, JSON naming a hardware key, NOT a key), and
keys/<proxy>/<user>-ssh/<cluster>-cert.pub the SSH certificate. The private
key is held by the agent in $TELEPORT_LOGIN_AGENT_DIR.
"""
import base64
import json
import os
import re
from dataclasses import dataclass

DEFAULT_AGENT_DIR = os.environ.get("TELEPORT_LOGIN_AGENT_DIR") or "/var/run/tbot/identity"

PIV_SLOT_ENUM = {0x9A: 1, 0x9C: 2, 0x9D: 3, 0x9E: 4}


@dataclass
class HardwareKeyRef:
    serial_number: int
    slot_key: int             # raw PIV slot byte, e.g. 0x9A
    public_key_der: bytes
    touch_required: bool = False
    pin_required: bool = False

    @property
    def slot_enum(self) -> int:
        return PIV_SLOT_ENUM[self.slot_key]


@dataclass
class Identity:
    path: str
    ssh_cert_line: bytes = b""          # "ecdsa-...-cert-v01@openssh.com AAAA..."
    hw_key: HardwareKeyRef = None


def tsh_home() -> str:
    return os.environ.get("TELEPORT_HOME") or os.path.expanduser("~/.tsh")


def _profile_paths(home: str = None):
    """(key, ssh certificate) paths of the current tsh profile."""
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
            os.path.join(keys, f"{user}-ssh", f"{cluster}-cert.pub"))


def load(home: str = None) -> Identity:
    """Load the current tsh profile."""
    key_path, cert_path = _profile_paths(home)
    text = ""
    for p in (key_path, cert_path):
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

    # -- Private key block
    m = re.search(r"-----BEGIN ([A-Z0-9 ]*PRIVATE KEY)-----(.*?)-----END \1-----",
                  text, re.S)
    if m and "PIV" in m.group(1):
        ref = json.loads(base64.b64decode("".join(m.group(2).split())))
        pol = ref.get("policy") or {}
        ident.hw_key = HardwareKeyRef(
            serial_number=ref["serial_number"],
            slot_key=ref["slot_key"],
            public_key_der=base64.b64decode(ref["public_key"]),
            touch_required=bool(pol.get("TouchRequired")),
            pin_required=bool(pol.get("PINRequired")),
        )
    return ident
