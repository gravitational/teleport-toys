"""beamsig CLI: sign and verify beam-attributable signatures."""
import argparse
import base64
import dataclasses
import hashlib
import json
import os
import shlex
import subprocess
import sys

from . import allowedsigners as as_mod, attest as attest_mod, \
    discover as disc_mod, gitobj, identity as ident_mod, sshsig, \
    verify as vmod


# ---------------------------------------------------------------- signing

def _sign_blob(payload: bytes, namespace: str) -> bytes:
    # Imported here so that verifying needs neither grpc nor the generated
    # stubs: only signing talks to the hardware key agent.
    from .hwagent import HardwareKeyAgent, HASH_SHA256
    from .sshcrypto import SUPPORTED_KEY_TYPE, der_to_ssh_ecdsa_sig
    ident = ident_mod.load()
    if not ident.hw_key:
        raise SystemExit("identity has no hardware key reference")
    hw = HardwareKeyAgent()
    parts = ident.ssh_cert_line.split()
    cert_blob = base64.b64decode(parts[1])
    keytype = parts[0].decode().replace("-cert-v01@openssh.com", "")
    if keytype != SUPPORTED_KEY_TYPE:
        raise SystemExit(f"beam key type {keytype} is not supported; "
                         f"beamsig signs {SUPPORTED_KEY_TYPE} only")
    sdata = sshsig.signed_data(namespace, "sha512", payload)
    der = hw.sign(ident.hw_key, hashlib.sha256(sdata).digest(), HASH_SHA256,
                  command=f"beamsig sign (ns={namespace})")
    inner = der_to_ssh_ecdsa_sig(keytype, der)
    return sshsig.armor(sshsig.build(cert_blob, namespace, "sha512", inner))


def cmd_sign(a):
    data = sys.stdin.buffer.read() if a.file == "-" else open(a.file, "rb").read()
    out = _sign_blob(data, "beamsig.artifact.v1")
    if a.out:
        with open(a.out, "wb") as f:
            f.write(out)
        print(f"wrote {a.out}", file=sys.stderr)
    else:
        sys.stdout.buffer.write(out)
    return 0


# ---------------------------------------------------------------- verifying

def _verify_with_discovery(a, fn):
    """Run `fn(anchors)`; on an unknown tenant, optionally pin and retry once.

    Exit codes: 0 verified, 2 invalid, 3 untrusted tenant. 3 is distinct on
    purpose -- "we do not trust that tenant" is a different outcome from "this
    signature is bad", and callers (CI, a UI) should be able to tell them
    apart.
    """
    try:
        anchors = disc_mod.trust_anchors(a.ca)
    except vmod.VerifyError as e:
        print(f"BEAMSIG VERIFY FAILED: {e}", file=sys.stderr)
        return 2
    offline = disc_mod.is_offline(a.offline)
    try:
        return fn(anchors)
    except vmod.UnknownTenant as e:
        # Fetch the CA of the cluster the certificate names, unless it is pinned.
        try:
            new = disc_mod.discover(e.cluster_claimed,
                                    offline=offline, ca_fp=e.ca_fp,
                                    known=anchors)
        except disc_mod.PinConflict as conflict:
            print(f"BEAMSIG VERIFY FAILED: {conflict}", file=sys.stderr)
            return 2
        except disc_mod.PinLeftOut as left_out:
            print(f"BEAMSIG UNTRUSTED CLUSTER: {left_out}", file=sys.stderr)
            return 3
        except disc_mod.DiscoveryRefused as refused:
            print(f"BEAMSIG UNTRUSTED CLUSTER: {e}", file=sys.stderr)
            print(f"  {refused}", file=sys.stderr)
            return 3
        print(f"NOTE: using the user CA for {e.cluster_claimed} discovered over "
              f"HTTPS ({', '.join(x.fingerprint for x in new)}) and cached.",
              file=sys.stderr)
        try:
            return fn(anchors + new)
        except vmod.VerifyError as e2:
            print(f"BEAMSIG VERIFY FAILED: {e2}", file=sys.stderr)
            return 2
    except vmod.VerifyError as e:
        print(f"BEAMSIG VERIFY FAILED: {e}", file=sys.stderr)
        return 2


def _emit(att, as_json, **extra):
    if as_json:
        print(json.dumps({**dataclasses.asdict(att), **extra}, indent=2, sort_keys=True))
    else:
        for k, v in extra.items():
            print(f"{k:21s}: {vmod.printable(v)}")
        print(vmod.render(att))


def cmd_verify(a):
    data = sys.stdin.buffer.read() if a.file == "-" else open(a.file, "rb").read()
    sig = open(a.signature, "rb").read()

    def run(anchors):
        att = vmod.verify_sshsig(
            sig, data, anchors, namespace=a.namespace,
            claimed_time=a.claimed_time, claimed_time_source="--claimed-time",
            expect_beam_id=a.beam_id,
            expect_cluster=a.cluster)
        _emit(att, a.json)
        return 0

    return _verify_with_discovery(a, run)


def cmd_verify_commit(a):
    repo = a.repo
    try:
        rev = subprocess.check_output(
            ["git", "-C", repo, "rev-parse", a.commit]).decode().strip()
        obj = gitobj.raw_object(rev, repo)
    except subprocess.CalledProcessError:
        print(f"BEAMSIG VERIFY FAILED: cannot read commit {a.commit!r}", file=sys.stderr)
        return 2
    payload, sig = gitobj.split_signature(obj)
    if not sig:
        print(f"BEAMSIG VERIFY FAILED: commit {rev} is not signed", file=sys.stderr)
        return 2
    meta = gitobj.commit_metadata(obj)
    try:
        ctime = gitobj.timestamp(obj)
    except ValueError as e:
        print(f"BEAMSIG VERIFY FAILED: commit {rev}: {e}", file=sys.stderr)
        return 2

    def run(anchors):
        att = vmod.verify_sshsig(
            sig, payload, anchors, namespace="git",
            claimed_time=ctime, claimed_time_source="git committer date",
            expect_beam_id=a.beam_id,
            expect_cluster=a.cluster)
        _emit(att, a.json, commit=rev, **meta)
        return 0

    return _verify_with_discovery(a, run)


def cmd_attest(a):
    subjects = []
    names = [os.path.basename(f) for f in a.files]
    dupes = sorted({n for n in names if names.count(n) > 1})
    if dupes:
        print(f"beamsig attest: subjects are named by file name, and these "
              f"repeat: {', '.join(dupes)}", file=sys.stderr)
        return 2
    for f in a.files:
        subjects.append({"name": os.path.basename(f),
                         "digest": {"sha256": attest_mod.digest_file(f)}})
    stmt = attest_mod.build_statement(subjects)
    env = attest_mod.build_envelope(stmt, _sign_blob)
    out = json.dumps(env, indent=2, sort_keys=True) + "\n"
    if a.out:
        with open(a.out, "w") as fh:
            fh.write(out)
        print(f"wrote {a.out}", file=sys.stderr)
    else:
        sys.stdout.write(out)
    return 0


def cmd_verify_attestation(a):
    try:
        with open(a.envelope) as fh:
            env = json.load(fh)
        stmt, raw, sig = attest_mod.open_envelope(env)
    except (ValueError, RecursionError) as e:   # RecursionError: deeply nested JSON
        print(f"BEAMSIG VERIFY FAILED: {e}", file=sys.stderr)
        return 2
    def run(anchors):
        att = vmod.verify_sshsig(
            sig, raw, anchors, namespace=attest_mod.NAMESPACE,
            claimed_time=a.claimed_time, claimed_time_source="--claimed-time",
            expect_beam_id=a.beam_id,
            expect_cluster=a.cluster)
        return _finish_attestation(a, att, stmt)

    return _verify_with_discovery(a, run)


def _finish_attestation(a, att, stmt):
    # check the subject digests against files on disk, if asked
    problems = []
    if a.subject_dir:
        for subj in stmt.get("subject", []):
            # The name comes from the envelope, so it must not be able to
            # point outside --subject-dir.
            if not attest_mod.safe_subject_name(subj["name"]):
                problems.append(f"subject name {subj['name']!r} is not a plain "
                                "file name")
                continue
            path = os.path.join(a.subject_dir, subj["name"])
            if not os.path.exists(path):
                problems.append(f"subject {subj['name']} not found")
                continue
            got = attest_mod.digest_file(path)
            want = subj["digest"]["sha256"]
            if got != want:
                problems.append(f"subject {subj['name']} digest mismatch: "
                                f"expected {want}, got {got}")
    if problems:
        for p_ in problems:
            print(f"BEAMSIG VERIFY FAILED: {vmod.printable(p_)}", file=sys.stderr)
        return 2

    _emit(att, a.json)
    if not a.json:
        print()
        print("  -- subjects (digests verified against disk: "
              f"{'yes' if a.subject_dir else 'NO, --subject-dir not given'}) --")
        for subj in stmt.get("subject", []):
            print("  " + vmod.printable(f"{subj['digest']['sha256']}  {subj['name']}"))
        sr = (stmt.get("predicate") or {}).get("selfReported") or {}
        print()
        print("  -- self-reported, NOT PROVEN by the certificate --")
        if sr.get("beamAlias") and sr["beamAlias"] != att.beam_alias:
            print(f"  beam alias           : {sr['beamAlias']!r}  <-- unverifiable")
        print(f"  signedAt             : {sr.get('signedAt')!r}  <-- unverifiable")
        if sr.get("beamId") and sr["beamId"] != att.beam_id:
            print(f"  ! selfReported beamId {vmod.printable(str(sr['beamId']))} != "
                  f"certificate beam id {att.beam_id}")
    return 0


def cmd_inspect(a):
    from . import sshcert
    sig = open(a.signature, "rb").read()
    try:
        s = sshsig.parse(sig)
        c = sshcert.parse(s.publickey) if s.is_certificate else None
    except ValueError as e:
        print(f"beamsig inspect: {e}", file=sys.stderr)
        return 1
    print(f"version        : {s.version}")
    print(f"namespace      : {vmod.printable(s.namespace)}")
    print(f"hash algorithm : {vmod.printable(s.hash_algorithm)}")
    print(f"publickey type : {vmod.printable(s.publickey_type)}")
    print(f"is certificate : {s.is_certificate}")
    if c:
        print(f"key id         : {vmod.printable(c.key_id)}")
        print(f"principals     : {[vmod.printable(x) for x in c.valid_principals]}")
        print(f"valid          : {c.valid_after} .. {c.valid_before}")
        print("extensions     :")
        for k in sorted(c.extensions):
            v = c.extensions[k]
            try:
                v = v.decode()
            except Exception:
                v = v.hex()
            print(f"  {vmod.printable(k)} = {vmod.printable(v)}")
    return 0


def cmd_trust(a):
    store = disc_mod.default_store()
    if a.list or not a.cluster:
        for label, d in (("pinned", store), ("discovered", disc_mod.cache_dir())):
            print(f"{label}: {d}")
            if not os.path.isdir(d):
                print("  (none)")
                continue
            anchors = vmod.load_trust_anchors([d], allow_empty=True)
            if not anchors:
                print("  (none)")
                continue
            for anchor in anchors:
                print(f"  {anchor.cluster or '(unlabelled)':36s} "
                      f"{anchor.fingerprint}")
        return 0
    cluster = a.cluster.strip().lower()
    if not disc_mod.valid_cluster(cluster):
        print(f"beamsig trust: {a.cluster!r} is not a cluster hostname",
              file=sys.stderr)
        return 2
    try:
        data = disc_mod.fetch_ca(cluster)
    except disc_mod.DiscoveryRefused as e:
        print(f"beamsig trust: {e}", file=sys.stderr)
        return 1
    anchors = vmod.parse_anchors(data.decode("utf-8", "replace"),
                                 f"https://{cluster}", cluster)
    if not anchors:
        print(f"beamsig trust: no SSH CA public keys in {cluster}'s export",
              file=sys.stderr)
        return 1
    dest = os.path.join(store, f"{cluster}.ca")
    # A non-empty pin is the user's, even when it holds no keys beamsig can read.
    kept = os.path.isfile(dest) and os.path.getsize(dest) > 0
    if kept:
        with open(dest, errors="replace") as f:
            old = {x.fingerprint for x in vmod.parse_anchors(f.read(), dest, cluster)}
        new = {x.fingerprint for x in anchors}
        if not new <= old:
            why = (f"already pins other keys for {cluster}; refusing to replace them" if old
                   else "holds no keys beamsig can read; refusing to replace it")
            print(f"beamsig trust: {dest} {why}", file=sys.stderr)
            print(f"  pinned : {', '.join(sorted(old)) or '(no keys)'}", file=sys.stderr)
            print(f"  served : {', '.join(sorted(new))}", file=sys.stderr)
            print("If the cluster rotated its CA, confirm the new fingerprint "
                  "with the cluster's operator, then add it next to the pinned "
                  "one, which still verifies older signatures:", file=sys.stderr)
            q = shlex.quote(dest)
            print(f"  echo >> {q}; curl -fsS 'https://{cluster}/webapi/auth/export?type=user' "
                  f">> {q}", file=sys.stderr)
            print("Then run this again to see the fingerprint it pinned.",
                  file=sys.stderr)
            return 1
    if not kept:    # a pin that holds every served key stays as it is, older keys too
        os.makedirs(store, mode=0o700, exist_ok=True)
        tmp = dest + ".tmp"
        with open(tmp, "wb") as f:
            f.write(data)
        os.replace(tmp, dest)
    print(f"pinned {cluster}:")
    for anchor in anchors:
        print(f"  {anchor.fingerprint}  -> {dest}")
    n = as_mod.sync()
    if n >= 0:
        print(f"  {as_mod.default_path()} regenerated ({n} CAs), so git log "
              "can use it too")
    else:
        print(f"  left {as_mod.default_path()} alone (hand-maintained)")
    print("Confirm that fingerprint with the cluster's operator; fetching it "
          "over HTTPS only proves you reached the host.")
    return 0


def main(argv=None):
    p = argparse.ArgumentParser("beamsig")
    sub = p.add_subparsers(dest="cmd", required=True)

    def add_verify_opts(q):
        q.add_argument("--ca", action="append", metavar="SRC",
                       help="trust anchor: a file, a directory of "
                            "<cluster>.ca pins, or cluster=path. "
                            "Repeatable; defaults to "
                            f"{disc_mod.default_store()}")
        q.add_argument("--cluster", help="require this exact Teleport cluster")
        q.add_argument("--offline", action="store_true",
                       help="never fetch a CA; only use local pins and cache")
        q.add_argument("--beam-id", help="require this exact beam id")
        q.add_argument("--json", action="store_true")

    s = sub.add_parser("sign", help="sign a file as this beam")
    s.add_argument("file")
    s.add_argument("-o", "--out")
    s.set_defaults(fn=cmd_sign)

    s = sub.add_parser("verify", help="verify a detached signature over a file")
    s.add_argument("file")
    s.add_argument("-s", "--signature", required=True)
    s.add_argument("-n", "--namespace", default="beamsig.artifact.v1")
    s.add_argument("--claimed-time", type=int,
                   help="unix time the artifact claims to have been signed at")
    add_verify_opts(s)
    s.set_defaults(fn=cmd_verify)

    s = sub.add_parser("verify-commit", help="verify a signed git commit")
    s.add_argument("commit", nargs="?", default="HEAD")
    s.add_argument("-C", "--repo", default=".")
    add_verify_opts(s)
    s.set_defaults(fn=cmd_verify_commit)

    s = sub.add_parser("attest", help="emit a signed attestation envelope")
    s.add_argument("files", nargs="+")
    s.add_argument("-o", "--out")
    s.set_defaults(fn=cmd_attest)

    s = sub.add_parser("verify-attestation", help="verify an attestation envelope")
    s.add_argument("envelope")
    s.add_argument("--subject-dir",
                   help="directory holding the subject files, to check digests")
    s.add_argument("--claimed-time", type=int)
    add_verify_opts(s)
    s.set_defaults(fn=cmd_verify_attestation)

    s = sub.add_parser("trust", help="pin another cluster's CA, or list pins")
    s.add_argument("cluster", nargs="?",
                   help="cluster to fetch and pin, e.g. other.teleport.sh")
    s.add_argument("--list", action="store_true")
    s.set_defaults(fn=cmd_trust)

    s = sub.add_parser("inspect", help="dump an SSHSIG without verifying")
    s.add_argument("-s", "--signature", required=True)
    s.set_defaults(fn=cmd_inspect)

    a = p.parse_args(argv)
    try:
        return a.fn(a)
    except OSError as e:
        print(f"beamsig: {e}", file=sys.stderr)
        return 1
