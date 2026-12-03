"""The SSH signature format for the beam key, used by `beamsig sign`."""
from .wire import Writer

# Teleport's PIV-backed beam keys are P-256, and an ecdsa-sha2-nistp256
# signature is over SHA-256. Other curves would need other digests.
SUPPORTED_KEY_TYPE = "ecdsa-sha2-nistp256"


def der_to_ssh_ecdsa_sig(keytype: str, der: bytes) -> bytes:
    """Convert a DER ECDSA signature into an SSH signature blob."""
    from cryptography.hazmat.primitives.asymmetric.utils import decode_dss_signature
    r, s = decode_dss_signature(der)
    inner = Writer().mpint(r).mpint(s).bytes()
    return Writer().string(keytype).string(inner).bytes()
