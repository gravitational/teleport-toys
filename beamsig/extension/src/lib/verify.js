// Beam-specific verification of SSHSIG signatures made with a Teleport bot cert.
// Port of beamsig/verify.py — keep the two in step.
//
// What this adds over what GitHub (or `ssh-keygen -Y verify`) can do:
//   * requires the signature to carry a *certificate*, not a bare key
//   * verifies that certificate against a PINNED Teleport SSH user CA
//   * requires a `bot-name@goteleport.com` extension matching `beam-<uuid>`
//   * checks the committer date against the certificate window
//   * surfaces bot instance id / delegation / roles / owner / alias
//
// GitHub verifies SSH signatures only against keys a user registered; it has no
// notion of an SSH certificate authority, so it reports `unknown_signature_type`. That is
// GitHub's model, not a defect in the signature.
(function (root) {
  "use strict";

  const ns = (root.Beamsig = root.Beamsig || {});
  const { Reader, TD, b64encode } = ns.wire;
  const { sshcert, sshsig, sshcrypto } = ns;

  const BOT_NAME_EXT = "bot-name@goteleport.com";
  const BOT_INSTANCE_EXT = "bot-instance-id@goteleport.com";
  const DELEGATION_EXT = "delegation-session-id@goteleport.com"; // earlier Beams
  // Current Beams: the beam's UUID, and a protobuf delegation chain naming the
  // owner and the beam (with its alias). Both are signed by the CA.
  const BEAM_ID_EXT = "beam-id@goteleport.com";
  const DELEGATION_CHAIN_EXT = "delegation@goteleport.com";
  const ROLES_EXT = "teleport-roles";
  const ROUTE_EXT = "teleport-route-to-cluster";
  const LOGIN_IP_EXT = "login-ip";

  const BEAM_BOT_RE =
    /^beam-([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$/;

  // `code` is set only for the "this is somebody else's signature" outcomes, so
  // callers never have to pattern-match on message text to tell them apart from
  // a real failure.
  class VerifyError extends Error {
    constructor(message, code) {
      super(message);
      this.code = code;
    }
  }
  // ---- delegation@goteleport.com (port of parse_delegation in verify.py) ----
  // Just enough protobuf to read the chain without a schema: varints and
  // length-delimited fields. Repeated field 1 is the chain, outermost first;
  // a link is a user (1: {1: name}) or a bot (2: {1: bot name, 3: {1: beam
  // id, 2: alias}}).
  function pbFields(buf) {
    const out = [];
    let i = 0;
    const varint = () => {
      let n = 0;
      let mul = 1;
      for (let k = 0; k < 10; k++) {
        if (i >= buf.length) throw new Error("truncated varint");
        const b = buf[i++];
        n += (b & 0x7f) * mul;
        mul *= 128;
        if (b < 0x80) return n;
      }
      throw new Error("varint too long");
    };
    while (i < buf.length) {
      const key = varint();
      const num = Math.floor(key / 8);
      const wt = key % 8;
      if (wt === 0) {
        out.push([num, wt, varint()]);
      } else if (wt === 2) {
        const n = varint();
        if (i + n > buf.length) throw new Error("truncated field");
        out.push([num, wt, buf.subarray(i, i + n)]);
        i += n;
      } else {
        throw new Error(`unsupported wire type ${wt}`);
      }
    }
    return out;
  }
  const pbMsg = (buf, num) => {
    const f = pbFields(buf).find(([n, wt]) => n === num && wt === 2);
    return f ? f[2] : null;
  };
  const pbStr = (buf, num) => {
    const v = buf && pbMsg(buf, num);
    return v ? TD.decode(v) : "";
  };

  function parseDelegation(value) {
    let text = TD.decode(value).trim().replace(/-/g, "+").replace(/_/g, "/");
    if (!/^[A-Za-z0-9+/]*={0,2}$/.test(text)) throw new Error("not base64");
    text = text.replace(/=+$/, "");
    text += "=".repeat((4 - (text.length % 4)) % 4);
    let raw;
    try {
      raw = ns.wire.b64decode(text);
    } catch (e) {
      throw new Error(`not base64: ${e.message}`);
    }
    const chain = [];
    for (const [num, wt, link] of pbFields(raw)) {
      if (num !== 1 || wt !== 2) continue;
      const user = pbMsg(link, 1);
      const bot = pbMsg(link, 2);
      if (user) {
        chain.push({ kind: "user", name: pbStr(user, 1) });
      } else if (bot) {
        const beam = pbMsg(bot, 3);
        chain.push({ kind: "beam", bot: pbStr(bot, 1), beamId: pbStr(beam, 1), alias: pbStr(beam, 2) });
      } else {
        chain.push({ kind: "unknown" });
      }
    }
    return chain;
  }

  // The delegation chain as tree lines, like `tsh status` (port of
  // chain_lines in verify.py).
  function chainLines(att) {
    return att.delegationChain.map((l, depth) => {
      const label = `${l.kind} (${l.name || l.beamId || "?"})`;
      return (depth ? "    ".repeat(depth - 1) + "└── " : "") + label;
    });
  }

  // A cluster name as compared with another: DNS names are case-insensitive,
  // and `example.beams.run.` is `example.beams.run` (as norm_cluster in verify.py).
  const normCluster = (name) => String(name || "").trim().toLowerCase().replace(/\.$/, "");

  const NOT_BEAM_CODES = new Set(["bare-key", "untrusted-ca", "no-bot-name", "not-beam-name"]);

  function iso(v) {
    if (!Number.isFinite(v)) return "forever";
    return new Date(v * 1000).toISOString().replace(".000", "");
  }

  async function fingerprint(bytes) {
    const d = await crypto.subtle.digest("SHA-256", bytes);
    return "SHA256:" + b64encode(new Uint8Array(d)).replace(/=+$/, "");
  }

  // Load pinned CA public key blobs, and check each against its recorded
  // fingerprint so a corrupted or swapped blob fails loudly rather than
  // silently failing to match a certificate.
  async function loadPinnedCAs(pinned) {
    const out = [];
    for (const entry of pinned) {
      let cert;
      try {
        // parseLine pulls the AAAA... token; for a CA line that token is a bare
        // public key blob, not a certificate, so parse it as a key blob.
        const tok = entry.line.trim().split(/\s+/).find((t) => t.startsWith("AAAA"));
        if (!tok) throw new Error("no base64 blob in pinned CA line");
        cert = ns.wire.b64decode(tok);
        new Reader(cert).string(); // sanity: it must start with a length-prefixed type
      } catch (e) {
        throw new VerifyError(`pinned CA for ${entry.cluster} is malformed: ${e.message}`);
      }
      const fp = await fingerprint(cert);
      if (entry.fingerprint && fp !== entry.fingerprint) {
        throw new VerifyError(
          `pinned CA for ${entry.cluster} does not match its recorded ` +
            `fingerprint (blob is ${fp}, expected ${entry.fingerprint})`
        );
      }
      out.push({
        cluster: entry.cluster,
        blob: cert,
        fingerprint: fp,
        userAdded: !!entry.userAdded,
        // True for a CA found by discovery (see discover.js), not chosen
        // by the user. Mirrors TrustAnchor.discovered in verify.py.
        discovered: !!entry.discovered,
      });
    }
    // An empty set is legitimate: verification then fails with untrusted-ca,
    // which is what triggers discovery.
    return out;
  }

  // sig: armored SSHSIG string or raw bytes. payload: Uint8Array of the exact
  // signed bytes. cas: output of loadPinnedCAs.
  async function verifySSHSig(sig, payload, cas, opts) {
    const o = opts || {};
    const namespace = o.namespace === undefined ? "git" : o.namespace;
    const claimedTime = o.claimedTime;
    const claimedTimeSource = o.claimedTimeSource || "caller";
    const requireBeam = o.requireBeam !== false;
    const expectBeamId = o.expectBeamId;

    const att = {
      ok: false,
      warnings: [],
      namespace: "",
      payloadSha256: "",
      beamId: "",
      botName: "",
      botInstanceId: "",
      delegationSessionId: "",
      owner: "",
      keyId: "",
      beamAlias: "",
      // cluster -> owner -> beam, outermost first; see verify.py
      delegationChain: [],
      delegationSource: "",
      roles: [],
      principals: [],
      loginIp: "",
      cluster: "",
      clusterClaimed: "",
      clusterPinned: false,
      signingKeyFp: "",
      caFp: "",
      certSerial: 0,
      sigAlgorithm: "",
      validAfter: 0,
      validBefore: 0,
      claimedTime: claimedTime === undefined ? null : claimedTime,
      claimedTimeSource,
    };

    // ---- 1. parse the SSHSIG envelope
    let s;
    try {
      s = sshsig.parse(sig);
    } catch (e) {
      throw new VerifyError(`malformed SSHSIG: ${e.message}`);
    }
    if (s.version !== 1) {
      throw new VerifyError(`unsupported SSHSIG version ${s.version}`);
    }
    att.namespace = s.namespace;
    att.payloadSha256 = ns.wire.hex(
      new Uint8Array(await crypto.subtle.digest("SHA-256", payload))
    );
    if (namespace !== null && s.namespace !== namespace) {
      throw new VerifyError(
        `namespace mismatch: signature is for "${s.namespace}", expected "${namespace}"`
      );
    }
    if (!sshsig.HASHES[s.hashAlgorithm]) {
      throw new VerifyError(`unsupported hash algorithm ${s.hashAlgorithm}`);
    }

    // ---- 2. the signature MUST carry a certificate, else there is no identity
    if (!s.isCertificate) {
      throw new VerifyError(
        "signature carries a bare public key, not a certificate; no beam " +
          "identity can be established",
        "bare-key"
      );
    }
    let cert;
    try {
      cert = sshcert.parse(s.publickey);
    } catch (e) {
      throw new VerifyError(`malformed certificate in signature: ${e.message}`);
    }

    // ---- 3. the certificate must chain to a pinned Teleport user CA
    const routeRaw = cert.extensions.get(ROUTE_EXT);
    const claimed = routeRaw && routeRaw.length ? TD.decode(routeRaw) : "";
    let matched = null;
    const chainErrors = [];
    for (const ca of cas) {
      // A CA fetched for one cluster vouches only for certificates naming
      // that cluster; only a pinned CA may vouch across clusters (as verify.py).
      if (ca.discovered && normCluster(ca.cluster) !== normCluster(claimed)) continue;
      try {
        await sshcrypto.verify(ca.blob, cert.signature, cert.signedBytes);
        matched = ca;
        break;
      } catch (e) {
        chainErrors.push(`${ca.cluster}: ${e.message}`);
      }
    }
    if (!matched) {
      const certCaFp = await fingerprint(cert.signatureKey);
      const err = new VerifyError(
        "certificate is not signed by any pinned Teleport user CA " +
          `(certificate says CA=${certCaFp}; pinned=${cas
            .map((c) => c.fingerprint)
            .join(", ")})`,
        "untrusted-ca"
      );
      // UNAUTHENTICATED: the cluster the cert claims, read before its chain is
      // checked. It may only be used to decide where to fetch a CA from (and
      // only from a trusted domain); never displayed as fact.
      err.clusterHint = claimed;
      throw err;
    }
    att.caFp = matched.fingerprint;
    att.caCluster = matched.cluster;
    att.caDiscovered = !!matched.discovered;
    if (att.caDiscovered) {
      att.warnings.push(
        `the trust anchor for ${matched.cluster} was discovered, not chosen: it ` +
          "was fetched over HTTPS from a cluster named by a certificate and pinned " +
          "on first use. It shows the signer controls a Teleport cluster at that " +
          "hostname, which is not the same statement as an operator-pinned CA"
      );
    }
    att.caUserAdded = !!matched.userAdded;
    if (att.caUserAdded) {
      att.warnings.push(
        `the trust anchor that accepted this certificate (${matched.cluster}) was ` +
          "added in the extension's options, not shipped with it — it is only as " +
          "trustworthy as wherever you got it"
      );
    }
    att.signingKeyFp = await fingerprint(cert.pubkeyBlob);
    att.certSerial = cert.serial;

    if (cert.certType !== sshcert.CERT_TYPE_USER) {
      throw new VerifyError(
        `certificate is not a user certificate (type=${cert.certType})`
      );
    }

    // ---- 4. the SSHSIG signature itself, over the SSHSIG signed-data blob
    const sdata = await sshsig.signedData(
      s.namespace,
      s.hashAlgorithm,
      payload,
      s.reserved
    );
    try {
      att.sigAlgorithm = await sshcrypto.verify(cert.pubkeyBlob, s.signature, sdata);
    } catch (e) {
      if (e instanceof sshcrypto.InvalidSignature) {
        throw new VerifyError(
          "signature does not match the payload (payload tampered, or the " +
            "signature does not belong to this payload)"
        );
      }
      throw new VerifyError(`signature could not be checked: ${e.message}`);
    }

    // ---- 5. beam identity from the certificate extensions
    const ext = (name) => {
      const v = cert.extensions.get(name);
      return v && v.length ? TD.decode(v) : "";
    };

    att.botName = ext(BOT_NAME_EXT);
    att.botInstanceId = ext(BOT_INSTANCE_EXT);
    att.delegationSessionId = ext(DELEGATION_EXT);
    att.keyId = cert.keyId;
    // Earlier Beams put the owner in the Key ID. Current ones make the Key ID
    // bot-beam-<uuid> and name the owner, and the beam's alias, in a signed
    // delegation chain instead. Either way the owner is NOT the signer.
    att.owner = cert.keyId;
    const chainRaw = cert.extensions.get(DELEGATION_CHAIN_EXT);
    let chain = null;
    if (chainRaw && chainRaw.length) {
      try {
        chain = parseDelegation(chainRaw);
      } catch (e) {
        throw new VerifyError(`malformed ${DELEGATION_CHAIN_EXT} extension: ${e.message}`);
      }
      const users = chain.filter((l) => l.kind === "user" && l.name);
      const beams = chain.filter((l) => l.kind === "beam");
      att.owner = users.length ? users[0].name : "";
      if (beams.length) att.beamAlias = beams[beams.length - 1].alias || "";
    }
    att.principals = cert.validPrincipals;
    att.loginIp = ext(LOGIN_IP_EXT);
    // The certificate's cluster extension is only a CLAIM, made by whoever
    // signed it. The authoritative cluster is the one bound to the CA that
    // verified the certificate (same rule as beamsig/verify.py): with two
    // tenants trusted, either could otherwise mint a cert claiming to be the
    // other. A disagreement is a warning, not an error, because a root/leaf
    // trusted-cluster setup legitimately routes to a different cluster than the
    // one that signed.
    att.clusterClaimed = ext(ROUTE_EXT);
    att.cluster = matched.cluster || att.clusterClaimed;
    att.clusterPinned = !!matched.cluster;
    if (!matched.cluster) {
      att.warnings.push(
        "the trust anchor carries no cluster label, so the cluster name " +
          `"${att.clusterClaimed}" is taken from the certificate and is not authoritative`
      );
    } else if (att.clusterClaimed && att.clusterClaimed !== matched.cluster) {
      att.warnings.push(
        `certificate claims cluster "${att.clusterClaimed}" but was signed by the ` +
          `CA for "${matched.cluster}"; treating "${matched.cluster}" as authoritative`
      );
    }

    const rolesRaw = ext(ROLES_EXT);
    if (rolesRaw) {
      try {
        att.roles = JSON.parse(rolesRaw).roles || [];
      } catch (e) {
        att.warnings.push(`could not parse teleport-roles: ${rolesRaw}`);
      }
    }

    if (requireBeam) {
      if (!att.botName) {
        throw new VerifyError(
          "certificate has no bot-name@goteleport.com extension: this is an " +
            "ordinary Teleport user certificate, not a beam identity",
          "no-bot-name"
        );
      }
      const m = BEAM_BOT_RE.exec(att.botName);
      if (!m) {
        throw new VerifyError(
          `bot-name "${att.botName}" is not of the form beam-<uuid>; this is a ` +
            "Machine ID bot but not a beam",
          "not-beam-name"
        );
      }
      att.beamId = m[1];
      // Where the certificate also says which beam it is, in the dedicated
      // extension or the delegation chain, all of them must agree.
      const named = new Set([att.beamId, ext(BEAM_ID_EXT) || att.beamId]);
      if (chain) {
        for (const l of chain) if (l.kind === "beam" && l.beamId) named.add(l.beamId);
      }
      if (named.size !== 1) {
        throw new VerifyError(`certificate names more than one beam: ${[...named].sort().join(", ")}`);
      }
      if (expectBeamId && att.beamId !== expectBeamId) {
        throw new VerifyError(
          `beam id mismatch: signature is from beam ${att.beamId}, expected ${expectBeamId}`
        );
      }
      if (!att.botInstanceId) att.warnings.push("no bot-instance-id extension");
    }

    // The provenance, root first: the cluster that issued the certificate, the
    // person it acts for, and the beam. Current Beams sign the chain into
    // delegation@goteleport.com; on earlier ones the owner is the Key ID.
    const links = [{ kind: "cluster", name: att.cluster }];
    if (chain) {
      att.delegationSource = DELEGATION_CHAIN_EXT;
      for (const l of chain) {
        if (l.kind === "user") links.push({ kind: "user", name: l.name });
        else if (l.kind === "beam") links.push({ kind: "beam", name: l.alias || "", beamId: l.beamId || "" });
      }
    } else {
      att.delegationSource = "key id";
      if (att.owner) links.push({ kind: "user", name: att.owner });
      if (att.beamId) links.push({ kind: "beam", name: "", beamId: att.beamId });
    }
    att.delegationChain = links;

    // ---- 6. time window
    att.validAfter = cert.validAfter;
    att.validBefore = cert.validBefore;
    if (claimedTime !== undefined && claimedTime !== null) {
      if (!(cert.validAfter <= claimedTime && claimedTime < cert.validBefore)) {
        throw new VerifyError(
          `claimed time ${claimedTime} (${iso(claimedTime)}) is outside the ` +
            `certificate validity window ${iso(cert.validAfter)} .. ` +
            `${iso(cert.validBefore)}; the timestamp is self-reported and does ` +
            "not match when the signing certificate was valid"
        );
      }
    } else {
      att.warnings.push(
        "no claimed time supplied: nothing checks when this was signed. The " +
          "certificate window shown is one the signer chose (any certificate " +
          "the beam ever held), so it does not bound the time either"
      );
    }

    // Standing caveats that are true of every beam signature. These are not
    // failures; they are limits on what a passing check means, and the UI must
    // show them. See REPORT.md §4(b) and §4(c).
    att.caveats = [
      "Anything running inside the beam can sign as the beam (the signing agent " +
        "has no client auth, no PIN and no touch). This attests to a SANDBOX, " +
        "never to a program, an author, or human intent.",
      "The beam's key never rotates — only its certificate is reissued. A " +
        "signer can embed an older certificate it still holds and so " +
        "choose the window shown here. The time can be backdated within the " +
        "beam's lifetime, and forward-dated up to the embedded certificate's expiry.",
    ];

    att.ok = true;
    return att;
  }

  ns.verify = {
    VerifyError,
    NOT_BEAM_CODES,
    normCluster,
    loadPinnedCAs,
    verifySSHSig,
    fingerprint,
    iso,
    BEAM_BOT_RE,
    BOT_NAME_EXT,
    parseDelegation,
    chainLines,
  };
})(typeof globalThis !== "undefined" ? globalThis : self);
