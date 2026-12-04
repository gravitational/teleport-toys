// Node test harness for the extension's verification libraries.
//
//   node extension/test/run-tests.mjs
//
// The libs are plain scripts that attach to globalThis.Beamsig (so they can be
// loaded as MV3 content scripts, which cannot use ES modules). Here we eval them
// in order and exercise them against the committed fixtures, which still verify
// today against their long-expired certificates.
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";

const here = dirname(fileURLToPath(import.meta.url));
const repo = join(here, "..", "..");
const lib = join(here, "..", "src", "lib");

for (const f of ["wire.js", "sshcert.js", "sshsig.js", "sshcrypto.js", "ca.js", "verify.js", "discover.js", "avatar.js"]) {
  // eslint-disable-next-line no-eval
  eval(readFileSync(join(lib, f), "utf8"));
}

const { wire, sshsig, sshcert, verify, ca } = globalThis.Beamsig;

const fixture = (p) => readFileSync(join(repo, "fixtures", p));
const text = (p) => fixture(p).toString("utf8");
const bytes = (p) => new Uint8Array(fixture(p));

let pass = 0;
let fail = 0;

function ok(name, cond, detail) {
  if (cond) {
    pass++;
    console.log(`  ok   ${name}`);
  } else {
    fail++;
    console.log(`  FAIL ${name}${detail ? ` — ${detail}` : ""}`);
  }
}

async function expectFail(name, fn, wantSubstring) {
  try {
    await fn();
    fail++;
    console.log(`  FAIL ${name} — expected a failure, got success`);
  } catch (e) {
    const matched = !wantSubstring || e.message.includes(wantSubstring);
    if (matched) {
      pass++;
      console.log(`  ok   ${name} (${e.message.slice(0, 72)}…)`);
    } else {
      fail++;
      console.log(`  FAIL ${name} — wrong error: ${e.message}`);
    }
  }
}

// A time inside the fixture certificate's window (see fixtures/make-fixtures.py).
const INSIDE_WINDOW = 1791212000;
const EXPECTED_BEAM_ID = "3c9e1f7a-5b2d-4e8c-a61f-9d04b7e2c58a";

console.log("\nshipped CAs");
ok("no CA is shipped: Beams tenants are discovered", ca.PINNED_CAS.length === 0);
ok("an empty CA set loads, so discovery can run", (await verify.loadPinnedCAs([])).length === 0);

// The fixtures are synthetic (fixtures/make-fixtures.py), signed by a CA whose
// key anyone can derive. Pin it here, in the test, and nowhere else.
const FIXTURE_CA_FP = "SHA256:7xwAmo1r0BBrYM0GODSDUt0vkTjJU+ksYagni1tC5qk";
const cas = await verify.loadPinnedCAs([
  { cluster: "example.beams.run", fingerprint: FIXTURE_CA_FP, line: text("teleport-user-ca.txt") },
]);
ok("fixture CA matches its recorded fingerprint", cas[0].fingerprint === FIXTURE_CA_FP, cas[0].fingerprint);
await expectFail(
  "a CA blob that does not match its recorded fingerprint is refused",
  () => verify.loadPinnedCAs([
    { cluster: "example.beams.run", fingerprint: "SHA256:nope", line: text("teleport-user-ca.txt") },
  ]),
  "does not match its recorded"
);

console.log("\nSSHSIG envelope parsing");
const sigText = text("sig-from-cert.sig");
const parsed = sshsig.parse(sigText);
ok("version is 1", parsed.version === 1);
ok("namespace is git", parsed.namespace === "git", parsed.namespace);
ok("hash algorithm is sha512", parsed.hashAlgorithm === "sha512", parsed.hashAlgorithm);
ok("carries a certificate", parsed.isCertificate === true);
ok(
  "publickey type is an ecdsa cert",
  parsed.publickeyType() === "ecdsa-sha2-nistp256-cert-v01@openssh.com",
  parsed.publickeyType()
);

console.log("\ncertificate parsing");
const cert = sshcert.parse(parsed.publickey);
ok("key id is the owner, not the beam", cert.keyId === "owner@example.com", cert.keyId);
ok(
  "bot-name extension names the beam",
  wire.TD.decode(cert.extensions.get("bot-name@goteleport.com")) ===
    `beam-${EXPECTED_BEAM_ID}`
);
ok("serial is 0", cert.serial === 0, String(cert.serial));
ok("cert type is user", cert.certType === 1);
ok(
  "principals are the generic logins",
  cert.validPrincipals.join(",") === "root,beams,-teleport-internal-join",
  cert.validPrincipals.join(",")
);
ok("has disallow-reissue", cert.extensions.has("disallow-reissue"));

console.log("\npositive verification");
const att = await verify.verifySSHSig(sigText, bytes("msg.txt"), cas, {
  namespace: "git",
  claimedTime: INSIDE_WINDOW,
  claimedTimeSource: "test",
});
ok("verifies", att.ok === true);
ok("beam id", att.beamId === EXPECTED_BEAM_ID, att.beamId);
ok(
  "bot instance id",
  att.botInstanceId === "7d2a9c41-0e8b-4f63-b5d7-2a1c6e9f3b80",
  att.botInstanceId
);
ok(
  "delegation session id",
  att.delegationSessionId === "5e8b3f2d-9c47-4a1e-8d06-b3f7a2c9e514",
  att.delegationSessionId
);
ok("cluster", att.cluster === "example.beams.run", att.cluster);
ok("owner is the impersonated human", att.owner === "owner@example.com", att.owner);
ok(
  "roles",
  att.roles.join(",") === "editor,access,auditor,beam-user",
  att.roles.join(",")
);
ok("login ip", att.loginIp === "203.0.113.17", att.loginIp);
ok(
  "signing key fingerprint",
  att.signingKeyFp === "SHA256:9n9fPnjmPFQFPxzlp/bHtK3SFmNB1NkGAaxUdz0w/GQ",
  att.signingKeyFp
);
ok("sig algorithm", att.sigAlgorithm === "ecdsa-sha2-nistp256", att.sigAlgorithm);
ok("two standing caveats are attached", att.caveats.length === 2);
ok(
  "no spurious warnings",
  att.warnings.length === 0,
  JSON.stringify(att.warnings)
);
console.log(
  `       window ${verify.iso(att.validAfter)} .. ${verify.iso(att.validBefore)}`
);

console.log("\nnegative cases");
await expectFail(
  "bare key signature has no identity",
  () =>
    verify.verifySSHSig(text("sig-from-key.sig"), bytes("msg.txt"), cas, {
      namespace: "git",
      claimedTime: INSIDE_WINDOW,
    }),
  "bare public key"
);

await expectFail(
  "tampered payload",
  () =>
    verify.verifySSHSig(sigText, wire.TE.encode("not the signed payload"), cas, {
      namespace: "git",
      claimedTime: INSIDE_WINDOW,
    }),
  "does not match the payload"
);

await expectFail(
  "namespace mismatch is rejected (no cross-context replay)",
  () =>
    verify.verifySSHSig(sigText, bytes("msg.txt"), cas, {
      namespace: "beamsig.artifact.v1",
      claimedTime: INSIDE_WINDOW,
    }),
  "namespace mismatch"
);

await expectFail(
  "claimed time after the certificate window",
  () =>
    verify.verifySSHSig(sigText, bytes("msg.txt"), cas, {
      namespace: "git",
      claimedTime: att.validBefore + 1,
    }),
  "outside the certificate"
);

await expectFail(
  "claimed time before the certificate window",
  () =>
    verify.verifySSHSig(sigText, bytes("msg.txt"), cas, {
      namespace: "git",
      claimedTime: att.validAfter - 1,
    }),
  "outside the certificate"
);

await expectFail(
  "certificate from an untrusted CA",
  () =>
    verify.verifySSHSig(sigText, bytes("msg.txt"), cas.map((c) => ({
      ...c,
      // flip a byte in the pinned CA key
      blob: (() => {
        const b = c.blob.slice();
        b[b.length - 1] ^= 0xff;
        return b;
      })(),
    })), {
      namespace: "git",
      claimedTime: INSIDE_WINDOW,
    }),
  "not signed by any pinned"
);

await expectFail(
  "beam id mismatch",
  () =>
    verify.verifySSHSig(sigText, bytes("msg.txt"), cas, {
      namespace: "git",
      claimedTime: INSIDE_WINDOW,
      expectBeamId: "00000000-0000-0000-0000-000000000000",
    }),
  "beam id mismatch"
);

for (const [name, sig, want] of [
  ["an ordinary user certificate is not a beam", "sig-user-cert.sig", "not a beam identity"],
  ["a Machine ID bot that is not a beam", "sig-other-bot.sig", "not of the form beam-"],
]) {
  await expectFail(
    name,
    () => verify.verifySSHSig(text(sig), bytes("msg.txt"), cas, { namespace: "git", claimedTime: INSIDE_WINDOW }),
    want
  );
}

console.log("\ncurrent Beams: beam-id, delegation chain, bot Key ID");
{
  const DELEGATED = "6f1c8a52-3d4e-4b7a-9c21-0e5d7b8a9f34";
  const d = await verify.verifySSHSig(text("sig-delegated.sig"), bytes("msg.txt"), cas, {
    namespace: "git",
    claimedTime: 1796058000,
  });
  ok("verifies", d.ok && d.beamId === DELEGATED, d.beamId);
  ok("alias comes from the signed chain", d.beamAlias === "brisk-otter", d.beamAlias);
  ok("owner comes from the chain, not the Key ID", d.owner === "owner@example.com", d.owner);
  ok("Key ID is the bot", d.keyId === `bot-beam-${DELEGATED}`, d.keyId);
  ok(
    "chain is cluster -> owner -> beam",
    verify.chainLines(d).join(" | ") ===
      "cluster (example.beams.run) | └── user (owner@example.com) |     └── beam (brisk-otter)",
    verify.chainLines(d).join(" | ")
  );
  ok("chain came from the delegation extension", d.delegationSource === "delegation@goteleport.com");
  ok("no delegation session on current Beams", d.delegationSessionId === "");
  ok("no warnings, though the certificate lacks disallow-reissue", d.warnings.length === 0, JSON.stringify(d.warnings));
  ok("earlier Beams have no attested alias", att.beamAlias === "");
  ok(
    "earlier Beams: chain from the Key ID",
    att.delegationSource === "key id" &&
      verify.chainLines(att).join(" | ") ===
        `cluster (example.beams.run) | └── user (owner@example.com) |     └── beam (${EXPECTED_BEAM_ID})`,
    verify.chainLines(att).join(" | ")
  );
  ok("earlier Beams: owner is the Key ID", att.owner === att.keyId);
  {
    // Python accepts a padded value too; so must the port.
    const padded = verify.parseDelegation(wire.TE.encode("CgUKAwoBYQ=="));
    ok("a padded delegation value is accepted", padded.length === 1 && padded[0].name === "a", JSON.stringify(padded));
    const r = new wire.Reader(new Uint8Array([255, 255, 255, 255, 255, 255, 255, 255]));
    ok("a never-expiring certificate time reads as Infinity", r.u64() === Infinity);
    ok("...and is shown as forever", verify.iso(Infinity) === "forever");
  }
  let bad = false;
  try {
    verify.parseDelegation(wire.TE.encode("CgQKAgo"));
  } catch (e) {
    bad = true;
  }
  ok("a truncated chain is refused", bad);
}

console.log("\nknown break: backdating");
// Note the namespace: this fixture is an artifact signature, not a commit, so
// it carries beamsig.artifact.v1. Namespaces are per-use and enforced above.
const back = await verify.verifySSHSig(
  text("backdated.sig"),
  bytes("backdated.txt"),
  cas,
  {
    namespace: "beamsig.artifact.v1",
    claimedTime: 1791211047,
    claimedTimeSource: "test",
  }
);
ok(
  "a deliberately backdated signature still verifies — this is expected",
  back.ok === true && back.beamId === EXPECTED_BEAM_ID
);
console.log(
  `       attested window ${verify.iso(back.validAfter)} .. ${verify.iso(
    back.validBefore
  )} (chosen by the signer)`
);

console.log("\nmissing claimed time downgrades to a warning, not a pass");
const noTime = await verify.verifySSHSig(sigText, bytes("msg.txt"), cas, {
  namespace: "git",
});
ok(
  "warns that no claimed time was supplied",
  noTime.warnings.some((w) => w.includes("no claimed time")),
  JSON.stringify(noTime.warnings)
);

// ---- github.js: URL routing and committer-date extraction -------------------
// These need a `location` to resolve relative URLs against, but no DOM and no
// extension APIs (getSettings falls back to defaults when `chrome` is absent).
globalThis.location = { origin: "https://github.com", href: "https://github.com/" };
// eslint-disable-next-line no-eval
eval(readFileSync(join(here, "..", "src", "github.js"), "utf8"));
const { github } = globalThis.Beamsig;

console.log("\ngithub.js URL routing");
const SHA = "1cca822b4f8e0e1e8b9c0a7d6f5e4c3b2a190817";

const c1 = github.parseCommitUrl(`https://github.com/gravitational/teleport-toys/commit/${SHA}`);
ok("commit page", c1 && c1.owner === "gravitational" && c1.repo === "teleport-toys" && c1.sha === SHA);

const c2 = github.parseCommitUrl(
  `https://github.com/gravitational/teleport-toys/pull/7/commits/${SHA}`
);
ok("PR commit page", c2 && c2.kind === "pr-commit" && c2.sha === SHA);

const c3 = github.parseCommitUrl(`https://github.com/o/r/commit/${SHA}?diff=split#foo`);
ok("query string and fragment are ignored", c3 && c3.sha === SHA);

const c4 = github.parseCommitUrl("https://github.com/o/r/commit/abc1234");
ok("abbreviated sha accepted", c4 && c4.sha === "abc1234");

ok("tree page is not a commit", github.parseCommitUrl("https://github.com/o/r/tree/main") === null);
ok("repo root is not a commit", github.parseCommitUrl("https://github.com/o/r") === null);
ok(
  "a non-github host is rejected",
  github.parseCommitUrl(`https://evil.example/gravitational/teleport-toys/commit/${SHA}`) === null
);
ok(
  "a non-hex sha is rejected",
  github.parseCommitUrl("https://github.com/o/r/commit/not-a-sha-zzzz") === null
);

const l1 = github.parseListUrl("https://github.com/gravitational/teleport-toys/commits/main");
ok("commit list page", l1 && l1.kind === "commits" && l1.repo === "teleport-toys");
const l2 = github.parseListUrl("https://github.com/o/r/pull/7/commits");
ok("PR commits tab", l2 && l2.kind === "pr-commits");

console.log("\ngithub.js committer date");
// The shape GitHub returns in verification.payload.
const payload =
  "tree 9f1a2b3c4d5e6f708192a3b4c5d6e7f809112233\n" +
  "parent 00112233445566778899aabbccddeeff00112233\n" +
  "author beam-3c9e1f7a <owner@example.com> 1791215600 +0000\n" +
  "committer beam-3c9e1f7a-5b2d-4e8c-a61f-9d04b7e2c58a <owner@example.com> 1791215633 +0000\n" +
  "\n" +
  "a beam did this\n";
const ct = github.committerTime(payload);
ok("committer timestamp", ct && ct.timestamp === 1791215633, ct && String(ct.timestamp));
ok("committer timezone", ct && ct.tz === "+0000", ct && ct.tz);
ok(
  "committer identity keeps its spaces",
  ct && ct.identity === "beam-3c9e1f7a-5b2d-4e8c-a61f-9d04b7e2c58a <owner@example.com>",
  ct && ct.identity
);
ok(
  "a committer line in the message body is not picked up",
  github.committerTime("tree abc\n\ncommitter fake <x@y> 1 +0000\n") === null
);
ok("unsigned payload yields no time", github.committerTime("") === null);

console.log("\ngithub.js signature shape");
ok("SSHSIG is recognised", github.looksLikeSSHSig(sigText) === true);
ok(
  "a PGP signature is not mistaken for SSHSIG",
  github.looksLikeSSHSig("-----BEGIN PGP SIGNATURE-----\nabc\n-----END PGP SIGNATURE-----") === false
);
ok("a null signature is handled", github.looksLikeSSHSig(null) === false);

console.log("\navatar (vs the frozen golden snapshot)");
{
  const { avatar } = globalThis.Beamsig;
  const golden = JSON.parse(readFileSync(join(here, "avatar-golden.json"), "utf8"));
  ok("version matches the snapshot", avatar.VERSION === golden.version, avatar.VERSION);
  const bad = golden.cases.filter((c) => avatar.avatar(c.seed, 24) !== c.svg);
  ok(
    `${golden.cases.length} seeds render byte-identical SVG`,
    bad.length === 0,
    bad.length ? `first mismatch: ${JSON.stringify(bad[0].seed)}` : ""
  );
  const sha = avatar.sha256(new TextEncoder().encode("abc"));
  ok(
    "sync sha256 known-answer",
    Buffer.from(sha).toString("hex") ===
      "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
  );
  ok(
    "seed is trimmed and case-folded",
    avatar.avatar("  JEFF@Example.com ") === avatar.avatar("jeff@example.com")
  );
}

console.log("\ndiscover: which clusters may be asked for a CA");
{
  const { discover } = globalThis.Beamsig;
  const D = discover.DEFAULT_ALLOW;
  ok("default allowlist is every Beams tenant", D.join() === "*.beams.run,*.beams.sh", D.join());
  const yes = (h, d = D) => ok(`allowed: ${h}`, discover.allowed(h, d) === true);
  const no = (h, d = D) => ok(`refused: ${JSON.stringify(h)}`, discover.allowed(h, d) === false);
  yes("brisk-otter.beams.run");
  yes("example.beams.run");
  yes("a.b.beams.run");
  yes("brisk-otter.beams.run", ["brisk-*.beams.run"]);
  yes("brisk-otter.beams.run", ["brisk-otter.beams.run"]);
  yes("brisk-otter.beams.run", ["  *.BEAMS.run "]);
  no("beams.run"); // the apex is not a tenant
  no("evilbeams.run");
  no("beams.run.evil.com");
  no("evil.com");
  no("brisk-otter.beams.run:8443");
  no("user@brisk-otter.beams.run");
  no("brisk-otter.beams.run/x");
  no("https://brisk-otter.beams.run");
  no("Brisk-Otter.beams.run"); // must already be lowercase
  no("brisk-otter.beams.run.");
  no("a..beams.run");
  no("-x.beams.run");
  no("127.0.0.1");
  no("");
  no(undefined);
  no("brisk-otter.beams.run", []); // empty allowlist = discovery off
  no("brisk-otter.beams.run", [""]);
  no("brisk-otter.beams.run", ["example.com"]);
  no("brisk-otter.beams.run", ["*.corp.example"]);
  // Staging tenants are in the default, and only there.
  const E = discover.effectiveAllow;
  yes("brisk-otter.beams.sh", E(null));
  yes("brisk-otter.beams.sh", E(undefined));
  yes("brisk-otter.beams.run", E(null));
  no("brisk-otter.beams.sh", E(["*.beams.run"]));
  no("brisk-otter.beams.sh", E(["*.corp.example"]));
  no("brisk-otter.beams.sh", E([]));
  no("evilbeams.sh", E(null));

  const line = text("teleport-user-ca.txt").trim();
  const ents = discover.parseExport(line + "\n", "example.beams.run");
  ok("export line parsed and marked discovered", ents.length === 1 && ents[0].discovered === true && ents[0].cluster === "example.beams.run", JSON.stringify(ents));
  ok("a line naming another cluster is dropped", discover.parseExport(line, "other.beams.run").length === 0);
  ok("junk yields no CAs", discover.parseExport("<html>nope</html>", "example.beams.run").length === 0);
  ok(
    "export URL is https and on the asked host",
    discover.exportUrl("brisk-otter.beams.run") === "https://brisk-otter.beams.run/webapi/auth/export?type=user"
  );
}

console.log("\ndiscovered CA, and which cluster is authoritative");
{
  const { discover } = globalThis.Beamsig;
  const ents = discover.parseExport(text("teleport-user-ca.txt"), "example.beams.run");
  const good = await verify.loadPinnedCAs(ents);
  const att = await verify.verifySSHSig(text("sig-from-cert.sig"), bytes("msg.txt"), good, {
    namespace: "git", claimedTime: INSIDE_WINDOW,
  });
  ok("verifies against a discovered CA", att.ok && att.caDiscovered === true);
  ok("flagged as discovered, not chosen", att.warnings.some((w) => w.includes("discovered, not chosen")));
  // Authoritative cluster = the one bound to the verifying CA, not the claim.
  ok("cluster comes from the CA's label", att.cluster === "example.beams.run" && att.clusterPinned && att.clusterClaimed === "example.beams.run");
  const other = await verify.loadPinnedCAs(
    discover.parseExport(text("teleport-user-ca.txt"), "example.beams.run").map((e) => ({ ...e, cluster: "other.beams.run", discovered: false }))
  );
  const att2 = await verify.verifySSHSig(text("sig-from-cert.sig"), bytes("msg.txt"), other, {
    namespace: "git", claimedTime: INSIDE_WINDOW,
  });
  ok("a disagreeing claim is not authoritative", att2.cluster === "other.beams.run" && att2.clusterClaimed === "example.beams.run");
  ok("...and is surfaced as a warning, not a failure", att2.ok && att2.warnings.some((w) => w.includes("treating")));
  ok("an operator-pinned CA is not flagged as discovered", att2.caDiscovered === false);
  try {
    await verify.verifySSHSig(text("sig-from-cert.sig"), bytes("msg.txt"), other.map((c) => ({ ...c, discovered: true })), {});
    ok("a CA discovered for another cluster does not vouch for this one", false, "it verified");
  } catch (e) {
    ok("a CA discovered for another cluster does not vouch for this one", e.code === "untrusted-ca", e.message);
  }
  // An untrusted-CA failure carries the (unauthenticated) cluster hint.
  try {
    await verify.verifySSHSig(text("sig-from-cert.sig"), bytes("msg.txt"), [{ ...cas[0], blob: new Uint8Array(cas[0].blob).reverse() }], {});
    ok("untrusted CA throws", false);
  } catch (e) {
    ok("untrusted-ca error carries clusterHint", e.code === "untrusted-ca" && e.clusterHint === "example.beams.run", `${e.code} ${e.clusterHint}`);
  }
}

console.log(`\n${pass} passed, ${fail} failed\n`);
process.exit(fail ? 1 : 0);
