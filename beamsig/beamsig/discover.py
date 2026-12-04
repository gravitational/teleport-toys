"""Automatic, transparent discovery of a Teleport user CA.

Teams do not share one Beams tenant, so a repository routinely holds commits
from several. Requiring every tenant to be pinned in advance makes the common
case fail, and makes the failure look like a bad signature.

So discovery is on by default, bounded to `*.beams.run` and `*.beams.sh` --
every Beams tenant, production and staging -- and refused elsewhere unless the
caller widens it with `--discover-allow`. That bound matters more than it
looks: discovery also rewrites `allowed_signers`, so it decides which hosts can
cause a local file to change. The browser extension uses the same default.

When a certificate names an allowed cluster we have no CA for, we fetch it:

    GET https://<cluster>/webapi/auth/export?type=user

Why that is sound, and why an earlier version of this file was wrong about it:

  * **The fetch is authenticated.** It is HTTPS with full certificate
    verification, so WebPKI proves we are talking to whoever controls that DNS
    name. "Discovered" is not "unauthenticated" -- the earlier wording here
    claiming otherwise was simply incorrect.
  * **The cluster name is part of the identity, not a trust decision.** A
    verified signature says "beam <uuid> of cluster <host>". An attacker can
    certainly mint their own CA and a certificate claiming
    `teleport-route-to-cluster=attacker.example`, and discovery will fetch
    their CA and validate it -- but the resulting statement is *true*: that
    signature really is from a beam of a Teleport cluster at
    attacker.example. It is not, and cannot be made into, a statement about
    your cluster.
  * **Pins still win.** A cluster you have pinned is never replaced by
    discovery, so an attacker cannot talk us out of an existing anchor by
    claiming to be one.

The actual hazard is therefore not forgery, it is a reader seeing "VERIFIED"
and ignoring *which* cluster. That is a presentation problem, addressed by
always reporting the cluster and whether it was pinned or discovered, and by
`--cluster` for callers that want to enforce a policy.

Two genuine residual caveats:

  * Discovery needs the network. Offline verification still requires a pin,
    which is why `beamsig trust <cluster>` and `--offline` exist.
  * A verifier makes an HTTPS request to a hostname that came from the artifact
    it is checking. In a CI runner that is a (minor) outbound-request
    consideration; `--discover-allow` can restrict it to domains you own, and
    `--offline` switches it off entirely.
"""
import fnmatch
import os
import re
import ssl
import urllib.error
import urllib.request

from .verify import load_trust_anchors, norm_cluster, parse_anchors

# Every Beams tenant, production and staging. Discovery is hands-free inside
# this, and refused outside it unless the caller widens it. Mirrors
# DEFAULT_ALLOW in the browser extension's discover.js so the two agree.
DEFAULT_ALLOW = ("*.beams.run", "*.beams.sh")

# A bare, lowercase DNS hostname: no scheme, port, path, userinfo, and no IP
# literal (the final label must start with a letter). Matches the extension's
# HOSTNAME_RE. Stricter than an earlier version here, which accepted
# `127.0.0.1` -- that failed TLS in practice, but there is no reason to make
# the request at all.
CLUSTER_RE = re.compile(
    r"^(?=.{1,253}$)(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+"
    r"[a-z][a-z0-9-]{0,61}[a-z0-9]$")

USER_AGENT = "beamsig/0.1"


class DiscoveryRefused(Exception):
    """Discovery was not attempted, and why."""


class PinConflict(DiscoveryRefused):
    """A CA for this cluster is already pinned or cached, and it did not sign
    the certificate. That is a false claim (or a rotation to confirm by hand),
    never a reason to fetch and trust whatever the cluster serves now."""


def valid_cluster(cluster: str) -> bool:
    if not cluster or ".." in cluster:
        return False
    return bool(CLUSTER_RE.match(cluster.strip().lower()))


def allowed(cluster: str, patterns) -> bool:
    """A cluster is allowed only if it matches at least one pattern.

    There is deliberately no "empty means everything" case: `allow_patterns()`
    supplies DEFAULT_ALLOW when nothing is configured, and `--discover-allow
    '*'` is how you ask for everything. `--offline` is how you turn discovery
    off.
    """
    if not valid_cluster(cluster):
        return False
    pats = [p for p in (patterns or ()) if p.strip()]
    c = cluster.strip().lower()
    return any(fnmatch.fnmatch(c, p.strip().lower()) for p in pats)


def config_dir() -> str:
    # Read on every call, not at import, so BEAMSIG_CONFIG_DIR set later wins.
    # Empty counts as unset, as in the shell scripts; "" would mean the current folder.
    return (os.environ.get("BEAMSIG_CONFIG_DIR")
            or os.path.expanduser("~/.config/beamsig"))


def default_store() -> str:
    """The operator's pins: a directory of cluster-labelled <cluster>.ca files."""
    return os.path.join(config_dir(), "trusted")


def cache_dir() -> str:
    """Discovered CAs are cached separately from operator-placed pins.

    Keeping them apart means the distinction survives: a pin stays a pin, and
    anything that arrived by discovery can always be reported as such.
    """
    return os.path.join(config_dir(), "discovered")


def store_pins(store=None) -> list:
    store = store or default_store()
    return (load_trust_anchors([store], allow_empty=True)
            if os.path.isdir(store) else [])


def trust_anchors(ca=None, store=None) -> list:
    """Explicit `ca` sources win; else the operator pins in the store, then
    anything discovered earlier.

    Both may be absent on a fresh machine, which is fine: starting with no
    anchors raises UnknownTenant at verification, which is what triggers
    discovery. Cached anchors are flagged, so a discovered CA keeps reporting
    itself as discovered rather than looking like an operator's choice.
    """
    if ca:
        return load_trust_anchors(ca, allow_empty=True)
    anchors = store_pins(store)
    cache = cache_dir()
    if os.path.isdir(cache):
        for anchor in load_trust_anchors([cache], allow_empty=True):
            anchor.discovered = True
            anchors.append(anchor)
    return anchors


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    """Refuse redirects: the response must come from the host we asked."""

    def redirect_request(self, req, fp, code, msg, headers, newurl):
        raise DiscoveryRefused(
            f"the CA export for {req.host} redirected to {newurl!r}; refusing "
            "to follow it")


def fetch_ca(cluster: str, timeout: float = 10.0) -> bytes:
    """Fetch a cluster's SSH user CA export over verified HTTPS."""
    if not valid_cluster(cluster):
        raise DiscoveryRefused(f"{cluster!r} is not a valid cluster hostname")
    url = f"https://{cluster}/webapi/auth/export?type=user"
    ctx = ssl.create_default_context()      # verifies hostname and chain
    ctx.check_hostname = True
    ctx.verify_mode = ssl.CERT_REQUIRED
    opener = urllib.request.build_opener(
        _NoRedirect, urllib.request.HTTPSHandler(context=ctx))
    req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT})
    try:
        with opener.open(req, timeout=timeout) as r:
            return r.read(1 << 20)
    except urllib.error.URLError as e:
        raise DiscoveryRefused(f"could not fetch the user CA for {cluster}: "
                               f"{getattr(e, 'reason', e)}")


def _conflict(cluster, a):
    return PinConflict(
        f"the certificate claims cluster {cluster!r}, but it is not "
        f"signed by the {'cached' if a.discovered else 'pinned'} CA for "
        f"that cluster ({a.fingerprint}). If the cluster rotated its CA, "
        "confirm the new one out of band and re-pin it")


def discover(cluster: str, patterns=None, timeout: float = 10.0,
             offline: bool = False, cache=None, known=(), ca_fp="") -> list:
    """Fetch, cache and return the trust anchors for `cluster`.

    `known` is the anchors already in use. If any of them is labelled with
    this cluster, nothing is fetched: a pin always wins. A CA already cached
    for the cluster is returned as it is, never replaced.

    Raises DiscoveryRefused with a usable explanation on any refusal, and
    PinConflict when `known` holds a CA for the cluster, or when `ca_fp` (the
    CA that signed the certificate) is not among the CAs found for it.
    """
    c = norm_cluster(cluster)
    cache = cache or cache_dir()
    for a in known:
        if a.cluster and norm_cluster(a.cluster) == c:
            raise _conflict(cluster, a)
    if not valid_cluster(c):
        raise DiscoveryRefused(
            f"the certificate names {cluster!r} as its cluster, which is not a "
            "valid hostname, so there is nothing to fetch")
    cached = os.path.join(cache, f"{c}.ca")
    if os.path.exists(cached):
        # The caller did not load the cache (--ca). Use what is there; the
        # retry then passes or fails on its own.
        with open(cached) as f:
            anchors = parse_anchors(f.read(), cached, c, discovered=True)
        if anchors and ca_fp and ca_fp not in {a.fingerprint for a in anchors}:
            raise _conflict(cluster, anchors[0])
        return anchors
    if offline:
        raise DiscoveryRefused(
            f"offline: cluster {cluster!r} is not pinned locally. Pin it with "
            f"`beamsig trust {cluster}` on a machine with network access")
    if not allowed(c, patterns):
        raise DiscoveryRefused(
            f"cluster {cluster!r} is outside the discovery allowlist "
            f"{list(patterns)}; pin it explicitly with `beamsig trust "
            f"{cluster}` if you mean to accept it")

    cluster = c
    data = fetch_ca(cluster, timeout=timeout)
    # Parse before caching, so a junk response never lands in the cache.
    if not parse_anchors(data.decode("utf-8", "replace"), cluster, cluster):
        raise DiscoveryRefused(
            f"{cluster}'s CA export contained no SSH CA public keys")

    os.makedirs(cache, mode=0o700, exist_ok=True)
    dest = os.path.join(cache, f"{cluster}.ca")
    tmp = dest + ".tmp"
    with open(tmp, "wb") as f:
        f.write(data)
    os.replace(tmp, dest)

    anchors = load_trust_anchors([f"{cluster}={dest}"])
    for a in anchors:
        a.discovered = True

    # `beamsig verify` reads the store directly, but `git log` goes through
    # stock ssh-keygen against gpg.ssh.allowedSignersFile. Without this, a
    # commit from a newly discovered tenant verifies under `beamsig
    # verify-commit` while git keeps reporting %G?=U forever.
    try:
        from . import allowedsigners
        allowedsigners.sync()
    except Exception:
        pass        # never fail a verification because a convenience file did

    if ca_fp and ca_fp not in {a.fingerprint for a in anchors}:
        raise _conflict(cluster, anchors[0])
    return anchors


def allow_patterns(explicit=None):
    """Patterns from flags and/or $BEAMSIG_DISCOVER_ALLOW, else DEFAULT_ALLOW.

    Use `*` to permit any cluster; `--offline` to permit none. Anything given
    explicitly replaces the default entirely.
    """
    pats = list(explicit or [])
    env = os.environ.get("BEAMSIG_DISCOVER_ALLOW", "")
    pats += [p.strip() for p in env.split(",") if p.strip()]
    return pats or list(DEFAULT_ALLOW)


def is_offline(explicit=False) -> bool:
    return bool(explicit) or bool(os.environ.get("BEAMSIG_OFFLINE"))
