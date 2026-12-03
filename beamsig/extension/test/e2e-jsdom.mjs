// End-to-end test of the content script in jsdom, with a mocked GitHub API and
// chrome.storage. Loads the scripts in manifest order, like Chrome does.
//   cd extension && npm install && npm run test:e2e
import { readFileSync } from "node:fs";
import { createRequire } from "node:module";
import { fileURLToPath } from "node:url";
import { dirname, join } from "node:path";
const require = createRequire(process.env.JSDOM_DIR ? process.env.JSDOM_DIR + "/" : import.meta.url);
const { JSDOM } = require("jsdom");

const here = dirname(fileURLToPath(import.meta.url));
const ext = join(here, "..");
const repo = join(ext, "..");
const manifest = JSON.parse(readFileSync(join(ext, "manifest.json"), "utf8"));
const scripts = manifest.content_scripts[0].js;
const fx = (p) => readFileSync(join(repo, "fixtures", p), "utf8");

const GOOD = fx("sig-from-cert.sig"), MSG = fx("msg.txt"), BARE = fx("sig-from-key.sig");
const DELEGATED = fx("sig-delegated.sig"); // a beam on current Beams
const OTHER_SIG = fx("sig-forged.sig"); // claims example.beams.run, rogue CA
let pass = 0, fail = 0;
const ok = (n, c, d) => { c ? pass++ : fail++; console.log(`  ${c ? "ok  " : "FAIL"} ${n}${!c && d ? " — " + d : ""}`); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

const COMMITS = {
  good: { signature: GOOD, payload: MSG, verified: false, reason: "unknown_signature_type" },
  tampered: { signature: GOOD, payload: MSG + "x", verified: false, reason: "unknown_signature_type" },
  bare: { signature: BARE, payload: MSG, verified: false, reason: "unknown_key" },
  pgp: { signature: "-----BEGIN PGP SIGNATURE-----\nabc\n-----END PGP SIGNATURE-----", payload: "x", verified: true, reason: "valid" },
  unsigned: { signature: null, payload: null, verified: false, reason: "unsigned" },
  delegated: { signature: DELEGATED, payload: MSG, verified: false, reason: "unknown_signature_type" },
};
const SHAS = { good: "a".repeat(40), tampered: "b".repeat(40), bare: "c".repeat(40), pgp: "d".repeat(40), unsigned: "e".repeat(40), delegated: "0".repeat(40) };
const bySha = Object.fromEntries(Object.entries(SHAS).map(([k, v]) => [v, k]));

const OTHER_CA = "cert-authority ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBIkK4nb+naLyVCXVigbNvs727vk63PRkkMwknE6R3xJTjRJzDg+cWgF09Ah5ivkrIkRfz7bY4xR4jA4ouI/vPK4= clustername=other.beams.run&type=user";
const FIXTURE_CA = fx("teleport-user-ca.txt").trim();
// The CA that signed sig-forged.sig (seeded_key("rogue CA") in make-fixtures.py).
const ROGUE_CA = "cert-authority ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBM5jcU426mkKpI07+WYdU8e3cBLrWxZewGOrixnPAFwdmxfQIoIrHOtquHg+fFfmfCnvMGSyxEHmddBI70rQc0E= clustername=other.beams.run&type=user";

// The extension ships no CA. Each page pins the synthetic fixture CA as if it
// were shipped, or with `pinOther` an unrelated CA, so only an on-demand fetch
// can verify.
// `exportFor(cluster)`: what the background worker would return for it.
// `refs`: branch name -> sha, resolved as the API does.
async function page(url, html, { status, store = {}, slow = [], pinOther = false, pinNone = false, exportFor, refs = {} } = {}) {
  const dom = new JSDOM(`<!doctype html><body>${html}</body>`, { url, runScripts: "outside-only", pretendToBeVisual: true });
  const w = dom.window;
  Object.defineProperty(w, "crypto", { value: globalThis.crypto });
  w.TextEncoder = TextEncoder; w.TextDecoder = TextDecoder;
  const calls = [];
  w.fetch = async (u) => {
    calls.push(u);
    const m = /commits\/([0-9a-f]+)$/.exec(u);
    const sha = refs[m[1]] || m[1];
    if (slow.includes(bySha[sha])) await sleep(900);
    if (status) return { status, ok: status < 400, headers: { get: (h) => (h === "x-ratelimit-remaining" ? "0" : null) }, json: async () => ({}) };
    const c = COMMITS[bySha[sha]];
    if (!c) return { status: 404, ok: false, headers: { get: () => null }, json: async () => ({}) };
    return { status: 200, ok: true, headers: { get: () => null }, json: async () => ({ sha, commit: { verification: c }, committer: { login: "x" }, html_url: "u" }) };
  };
  w.chrome = { storage: { local: {
    // Like the real API: an object argument returns ONLY the keys it names (with
    // those values as defaults). Returning the whole store here hid a bug where
    // getSettings() silently dropped extraCAs.
    get: async (k) => (k === null ? { ...store } : typeof k === "string" ? { [k]: store[k] }
      : Object.fromEntries(Object.entries(k).map(([key, d]) => [key, key in store ? store[key] : d]))),
    set: async (o) => Object.assign(store, o), remove: async () => {} } } };
  const asked = [];
  w.chrome.runtime = {
    lastError: null,
    sendMessage: (msg, cb) => {
      asked.push(msg.cluster);
      const text = exportFor ? exportFor(msg.cluster) : null;
      setTimeout(() => cb(text === null ? { ok: false, error: "unreachable" } : { ok: true, text }), 5);
    },
  };
  for (const s of scripts) {
    w.eval(readFileSync(join(ext, s), "utf8"));
    if (s.endsWith("/ca.js") && !pinNone) {
      w.Beamsig.ca.PINNED_CAS.push(
        pinOther ? { cluster: "other.beams.run", line: OTHER_CA } : { cluster: "example.beams.run", line: FIXTURE_CA }
      );
    }
  }
  await sleep(700);
  return { w, d: w.document, calls, store, asked };
}

const HEADER = `<div class="d-flex flex-column"><div class="CommitAttribution-module__c__h">by me
  <button class="SignedCommitBadge-module__x__abc">Unverified</button></div></div>`;
const T = (p) => p.d.getElementById("beamsig-panel")?.textContent || "";

console.log("\nverified beam commit");
let p = await page(`https://github.com/o/r/commit/${SHAS.good}`, HEADER);
ok("panel mounted", !!p.d.getElementById("beamsig-panel"));
ok("anchored after CommitAttribution", p.d.querySelector('[class*="CommitAttribution"]').nextElementSibling?.id === "beamsig-panel");
ok("shows beam id", T(p).includes("3c9e1f7a-5b2d-4e8c-a61f-9d04b7e2c58a"));
ok("owner labelled not the signer", T(p).includes("NOT the signer"));
ok("alias unavailable", T(p).includes("unavailable"));
ok("sandbox caveat shown", T(p).includes("SANDBOX"));
ok("GitHub badge untouched", p.d.querySelector('[class*="SignedCommitBadge"]').textContent === "Unverified");
ok("cache populated", Object.keys(p.store).some((k) => k.startsWith("sig:")));
const p2 = await page(`https://github.com/o/r/commit/${SHAS.good}`, HEADER, { store: p.store });
ok("2nd view served from cache, no fetch", p2.calls.length === 0 && T(p2).includes("cached"));

console.log("\ncurrent Beams: alias in the certificate");
p = await page(`https://github.com/o/r/commit/${SHAS.delegated}`, HEADER);
ok("the panel leads with the cluster", p.d.querySelector(".beamsig-head-title")?.textContent === "example.beams.run", T(p).slice(0, 80));
ok("...then the beam, by its attested alias", p.d.querySelector(".beamsig-head-beam")?.textContent === "Signed by beam brisk-otter (6f1c8a52…)");
ok("...and draws no checkmark", !T(p).includes("✓"));
ok("alias row is attested, not 'unavailable'", T(p).includes("from the signed delegation chain") && !T(p).includes("unavailable"));
{
  const lines = [...p.d.querySelectorAll(".beamsig-chain-link")].map((e) => e.textContent);
  ok("delegation chain shown, cluster first", lines.join(" | ") === "cluster (example.beams.run) | └── user (owner@example.com) |     └── beam (brisk-otter)", lines.join(" | "));
}
ok("owner still labelled not the signer", T(p).includes("NOT the signer"));

console.log("\nnegative / other states");
p = await page(`https://github.com/o/r/commit/${SHAS.tampered}`, HEADER);
ok("tampered => 'did NOT verify'", T(p).includes("did NOT verify") && p.d.querySelector(".beamsig-bad"));
p = await page(`https://github.com/o/r/commit/${SHAS.bare}`, HEADER);
ok("bare key => not a beam signature (info)", T(p).includes("Not a beam signature") && p.d.querySelector(".beamsig-info"), T(p));
p = await page(`https://github.com/o/r/commit/${SHAS.pgp}`, HEADER);
ok("PGP => not an SSH signature", T(p).includes("Not an SSH signature"));
p = await page(`https://github.com/o/r/commit/${SHAS.unsigned}`, HEADER);
ok("unsigned => no panel", !p.d.getElementById("beamsig-panel"));
p = await page(`https://github.com/o/r/commit/${SHAS.good}`, HEADER, { status: 403 });
ok("rate limit => info panel mentioning token", T(p).includes("rate limit") && T(p).includes("token"), T(p));
p = await page(`https://github.com/o/r/commit/${SHAS.good}`, HEADER, { status: 404 });
ok("404 => private repo hint", T(p).includes("private"), T(p));
p = await page(`https://github.com/o/r/commit/${"f".repeat(40)}`, HEADER);
ok("unknown sha => error panel", T(p).includes("beamsig error"), T(p));

console.log("\na hex-looking branch name in a commit URL");
{
  const store = {};
  p = await page("https://github.com/o/r/commit/cafe1234", HEADER, { store, refs: { cafe1234: SHAS.good } });
  ok("verified while the branch points at the signed commit", T(p).includes("Signed by beam"), T(p).slice(0, 80));
  p = await page("https://github.com/o/r/commit/cafe1234", HEADER, { store, refs: { cafe1234: SHAS.unsigned } });
  ok("...and after it moves to an unsigned one, no cached panel", p.calls.length === 1 && !p.d.getElementById("beamsig-panel"), T(p).slice(0, 80));
  // aaaaaaa is both a prefix of the signed commit's sha and a branch name.
  const store2 = {};
  p = await page("https://github.com/o/r/commit/aaaaaaa", HEADER, { store: store2, refs: { aaaaaaa: SHAS.good } });
  ok("a short sha that prefixes the signed commit verifies", T(p).includes("Signed by beam"), T(p).slice(0, 80));
  p = await page("https://github.com/o/r/commit/aaaaaaa", HEADER, { store: store2, refs: { aaaaaaa: SHAS.unsigned } });
  ok("...and is not cached, so a branch of that name on an unsigned commit shows no panel", p.calls.length === 1 && !p.d.getElementById("beamsig-panel"), T(p).slice(0, 80));
}

console.log("\nanchoring fallback");
p = await page(`https://github.com/o/r/commit/${SHAS.good}`, `<div>nothing</div>`);
ok("floating panel when no anchor", p.d.getElementById("beamsig-panel")?.classList.contains("beamsig-floating"));

console.log("\nnon-commit pages");
p = await page(`https://github.com/o/r`, HEADER);
ok("repo root: nothing", !p.d.getElementById("beamsig-panel") && p.calls.length === 0);

console.log("\ncommit list");
const rows = Object.entries(SHAS).filter(([k]) => k !== "delegated").map(([, s]) => s).map((s) => `<li><a href="/o/r/commit/${s}">msg ${s.slice(0,7)}</a></li>`).join("");
p = await page(`https://github.com/o/r/commits/main`, `<ul>${rows}</ul>`);
const badges = [...p.d.querySelectorAll(".beamsig-badge")];
ok("the list badge leads with the cluster, with no checkmark", [...p.d.querySelectorAll(".beamsig-badge-ok")].every((b) => b.textContent.startsWith("example.beams.run › beam") && !b.textContent.includes("✓")),
  [...p.d.querySelectorAll(".beamsig-badge-ok")].map((b) => b.textContent).join(" | "));
ok("one ok badge + one fail badge", p.d.querySelectorAll(".beamsig-badge-ok").length === 1 && p.d.querySelectorAll(".beamsig-badge-bad").length === 1, `${badges.length}`);
ok("each commit fetched once", p.calls.length === 5, `${p.calls.length}`);
p = await page(`https://github.com/o/r/commits/main`, `<ul>${rows}</ul>`, { store: { listBudget: 2 } });
ok("list budget respected", p.calls.length === 2, `${p.calls.length}`);
p = await page(`https://github.com/o/r/commits/main`, `<ul>${rows}</ul>`, { store: { annotateLists: false } });
ok("annotateLists=false => no calls", p.calls.length === 0);

console.log("\nSPA navigation");
p = await page(`https://github.com/o/r`, HEADER);
p.w.history.pushState({}, "", `/o/r/commit/${SHAS.good}`);
p.d.body.insertAdjacentHTML("beforeend", HEADER); // Turbo swaps the DOM
await sleep(700);
ok("pushState to commit page => panel", !!p.d.getElementById("beamsig-panel"));
p.w.history.pushState({}, "", `/o/r`);
p.d.body.insertAdjacentHTML("beforeend", "<p>x</p>");
await sleep(700);
ok("navigating away removes panel", !p.d.getElementById("beamsig-panel"));

console.log("\ndiscovery (on for *.beams.run by default, allowlisted, pinned on first use)");
const ALLOW = {}; // defaults: *.beams.run
const GOODURL = `https://github.com/o/r/commit/${SHAS.good}`;
const serve = (c) => (c === "example.beams.run" ? FIXTURE_CA : null);

p = await page(GOODURL, HEADER, { pinOther: true, exportFor: serve });
ok("ON by default for *.beams.run, no setup", p.asked.join() === "example.beams.run" && T(p).includes("Signed by beam"), `${p.asked} ${T(p).slice(0, 80)}`);
p = await page(GOODURL, HEADER, { pinNone: true, exportFor: serve });
ok("as shipped, with no CA at all, discovery verifies it", p.asked.join() === "example.beams.run" && T(p).includes("Signed by beam"), `${p.asked} ${T(p).slice(0, 80)}`);
p = await page(GOODURL, HEADER, { pinOther: true, exportFor: serve, store: { discoverAllow: [] } });
ok("an empty allowlist turns it off: nothing is fetched", p.asked.length === 0);
ok("...and the panel says discovery is turned off", T(p).includes("Not a beam signature") && T(p).includes("turned off"), T(p));

p = await page(GOODURL, HEADER, { pinOther: true, exportFor: serve, store: { ...ALLOW } });
ok("asked the cluster named in the cert", p.asked.join() === "example.beams.run", p.asked.join());
ok("verifies against the discovered CA", T(p).includes("Signed by beam"), T(p).slice(0, 120));
ok("reports it as DISCOVERED, not operator-pinned", T(p).includes("discovered from example.beams.run") && T(p).includes("NOT operator-pinned"));
ok("pinned on first use (persisted)", Object.keys(p.store).includes("pin:example.beams.run"));
const pinned = { ...p.store };
p = await page(GOODURL, HEADER, { pinOther: true, exportFor: () => null, store: { ...pinned, discoverAllow: [] } });
ok("next view uses the stored pin, with discovery turned off", p.asked.length === 0 && T(p).includes("Signed by beam") && T(p).includes("discovered from"), T(p).slice(0, 100));

p = await page(GOODURL, HEADER, { pinOther: true, exportFor: () => FIXTURE_CA, store: { ...ALLOW, "pin:example.beams.run": { text: OTHER_CA.replace("other", "example"), fetchedAt: 1 } } });
ok("an existing pin that does not verify is NEVER overwritten", p.asked.length === 0 && p.store["pin:example.beams.run"].fetchedAt === 1, `${p.asked}`);
ok("...and it is a failure that points at rotation, not 'not a beam signature'", T(p).includes("did NOT verify") && T(p).includes("rotated its CA"), T(p));

p = await page(GOODURL, HEADER, { pinOther: true, exportFor: () => null, store: { ...ALLOW } });
ok("unreachable cluster => info panel, says discovery failed", T(p).includes("Not a beam signature") && T(p).includes("discovery failed"), T(p));
ok("...and nothing is pinned", !Object.keys(p.store).some((k) => k.startsWith("pin:")));
p = await page(GOODURL, HEADER, { pinOther: true, exportFor: () => OTHER_CA.replace("other", "example"), store: { ...ALLOW } });
ok("cluster serves a different CA => FAILED (false claim)", T(p).includes("did NOT verify") && T(p).includes("claims cluster"), T(p));
p = await page(GOODURL, HEADER, { pinOther: true, exportFor: serve, store: { discoverAllow: ["*.example.com"] } });
ok("cluster outside the allowlist is never contacted", p.asked.length === 0 && T(p).includes("not covered by the discovery allowlist"), `${p.asked}`);
p = await page(GOODURL, HEADER);
ok("a matching shipped pin is preferred: no discovery", p.asked.length === 0 && !T(p).includes("discovered"));

console.log("\na forgery claiming a cluster whose CA we already hold");
{
  // The real CA is pinned (as after a first discovery); a certificate from a
  // rogue CA claims the same cluster. Before the fix this showed a grey
  // "Not a beam signature" and no list badge.
  const pin = { "pin:example.beams.run": { text: FIXTURE_CA, fetchedAt: 1 } };
  const forged = { signature: OTHER_SIG, payload: MSG, verified: false, reason: "unknown_signature_type" };
  COMMITS.forged = forged;
  SHAS.forged = "9".repeat(40);
  bySha[SHAS.forged] = "forged";
  p = await page(`https://github.com/o/r/commit/${SHAS.forged}`, HEADER, { pinNone: true, exportFor: () => FIXTURE_CA, store: { ...pin } });
  ok("is a red failure", T(p).includes("did NOT verify") && p.d.querySelector(".beamsig-bad"), T(p));
  ok("...and nothing was fetched", p.asked.length === 0, p.asked.join());
  const row = `<ul><li><a href="/o/r/commit/${SHAS.forged}">forged</a></li></ul>`;
  p = await page(`https://github.com/o/r/commits/main`, row, { pinNone: true, store: { ...pin } });
  ok("...and gets a fail badge in commit lists", p.d.querySelectorAll(".beamsig-badge-bad").length === 1);

  // Two tabs share storage: this tab loaded its CAs, then another tab pinned.
  const shared = {};
  p = await page(`https://github.com/o/r/commit/${SHAS.bare}`, HEADER, { pinNone: true, exportFor: () => FIXTURE_CA, store: shared });
  Object.assign(shared, pin);
  const go = async (sha) => {
    p.w.history.pushState({}, "", `/o/r/commit/${sha}`);
    p.d.body.insertAdjacentHTML("beforeend", HEADER);
    await sleep(700);
  };
  await go(SHAS.forged);
  ok("pinned by another tab after this one loaded: still a red failure, with the pin's fingerprint and hint", T(p).includes("did NOT verify") && T(p).includes("rotated its CA") && p.d.querySelector(".beamsig-bad") && p.asked.length === 0, T(p));
  await go(SHAS.good);
  ok("...and the real commit verifies against that pin", T(p).includes("Signed by beam") && T(p).includes("discovered from"), T(p).slice(0, 120));
}

console.log("\na forgery claiming our cluster, signed by another tenant's CA");
{
  // sig-forged.sig claims example.beams.run; ROGUE_CA, known as other.beams.run, signed it.
  // As verify.py: a discovered CA vouches only for its own cluster, a pinned one for any.
  const rogue = { "pin:other.beams.run": { text: ROGUE_CA + "\n", fetchedAt: 1 } };
  const ours = { "pin:example.beams.run": { text: FIXTURE_CA + "\n", fetchedAt: 1 } };
  const forgedUrl = `https://github.com/o/r/commit/${SHAS.forged}`;
  const row = `<ul><li><a href="/o/r/commit/${SHAS.forged}">forged</a></li></ul>`;
  for (const [name, opts] of [["ours shipped, theirs discovered", { store: { ...rogue } }],
    ["ours discovered, theirs discovered", { pinNone: true, store: { ...ours, ...rogue } }]]) {
    p = await page(forgedUrl, HEADER, { ...opts, store: { ...opts.store } });
    ok(`${name}: a red failure, nothing fetched`, T(p).includes("did NOT verify") && p.d.querySelector(".beamsig-bad") && p.asked.length === 0, T(p).slice(0, 120));
    p = await page(`https://github.com/o/r/commits/main`, row, { ...opts, store: { ...opts.store } });
    ok(`${name}: a fail badge in commit lists`, p.d.querySelectorAll(".beamsig-badge-bad").length === 1, p.d.querySelector(".beamsig-badge")?.textContent);
  }
  p = await page(forgedUrl, HEADER, { pinNone: true, store: { ...ours, extraCAs: [{ cluster: "other.beams.run", line: ROGUE_CA }] } });
  ok("ours discovered, theirs added in options: theirs, with the claim not authoritative",
    p.d.querySelector(".beamsig-head-title")?.textContent === "other.beams.run" && T(p).includes("NOT authoritative"), T(p).slice(0, 120));

  // sig-forged.sig with the claim spelled EXAMPLE.beams.run, or example.beams.run.
  // (make-fixtures.py with that CLUSTER).
  for (const [spelling, file, sha] of [["in upper case", "sig-forged-upper.sig", "8"], ["with a trailing dot", "sig-forged-dot.sig", "7"]]) {
    COMMITS[file] = { signature: readFileSync(join(here, file), "utf8"), payload: MSG, verified: false, reason: "unknown_signature_type" };
    SHAS[file] = sha.repeat(40);
    bySha[SHAS[file]] = file;
    for (const [name, opts] of [["shipped", {}], ["discovered", { pinNone: true, store: { ...ours } }]]) {
      p = await page(`https://github.com/o/r/commit/${SHAS[file]}`, HEADER, { ...opts, store: { ...opts.store, ...rogue } });
      ok(`claim ${spelling}, ours ${name}, theirs discovered: a red failure, nothing fetched`, T(p).includes("did NOT verify") && p.d.querySelector(".beamsig-bad") && p.asked.length === 0, T(p).slice(0, 160));
      p = await page(`https://github.com/o/r/commits/main`, `<ul><li><a href="/o/r/commit/${SHAS[file]}">forged</a></li></ul>`, { ...opts, store: { ...opts.store, ...rogue } });
      ok(`claim ${spelling}, ours ${name}, theirs discovered: a fail badge in commit lists`, p.d.querySelectorAll(".beamsig-badge-bad").length === 1, p.d.querySelector(".beamsig-badge")?.textContent);
    }
  }
}

console.log("\nuser-added CAs from the options page");
p = await page(`https://github.com/o/r/commit/${SHAS.good}`, HEADER, {
  pinOther: true, exportFor: () => null,
  store: { extraCAs: [{ cluster: "example.beams.run", line: FIXTURE_CA }] },
});
ok("extraCAs saved in options are used", T(p).includes("Signed by beam"), T(p).slice(0, 120));
ok("and flagged as a user-added trust anchor", T(p).includes("added in the extension's options"));

console.log("\nnavigating between commits");
p = await page(`https://github.com/o/r/commit/${SHAS.good}`, HEADER);
ok("panel on the signed commit", T(p).includes("Signed by beam"));
p.w.history.pushState({}, "", `/o/r/commit/${SHAS.unsigned}`);
p.d.body.insertAdjacentHTML("beforeend", "<p>x</p>");
await sleep(700);
ok("the unsigned commit does not keep the previous panel", !p.d.getElementById("beamsig-panel"));

console.log("\na commit mentioned in another row");
{
  const rows = `<ul><li><a href="/o/r/commit/${SHAS.unsigned}">Revert <a href="/o/r/commit/${SHAS.good}">aaaaaaa</a></a></li>` +
    `<li><a href="/o/r/commit/${SHAS.good}">a beam did this</a></li></ul>`;
  p = await page(`https://github.com/o/r/commits/main`, rows);
  const lis = p.d.querySelectorAll("li");
  ok("the badge lands in the signed commit's own row", lis[0].querySelectorAll(".beamsig-badge").length === 0 && lis[1].querySelectorAll(".beamsig-badge-ok").length === 1,
    [...lis].map((l) => l.innerHTML).join(" | "));
  // The title starts with the mention, so the row's first link is not its own.
  p = await page(`https://github.com/o/r/commits/main`, `<ul><li><a href="/o/r/commit/${SHAS.good}">aaaaaaa</a><a href="/o/r/commit/${SHAS.unsigned}"> broke CI</a></li>` +
    `<li><a href="/o/r/commit/${SHAS.good}">a beam did this</a></li></ul>`);
  const lis2 = p.d.querySelectorAll("li");
  ok("...also when the title starts with the mentioned sha", lis2[0].querySelectorAll(".beamsig-badge").length === 0 && lis2[1].querySelectorAll(".beamsig-badge-ok").length === 1,
    [...lis2].map((l) => l.innerHTML).join(" | "));
}

console.log("\nrobot avatars");
{
  p = await page(`https://github.com/o/r/commit/${SHAS.good}`, HEADER);
  const ours = p.d.querySelector(".beamsig-avatar")?.innerHTML;
  // Another tenant's CA, added in the options, certifies a beam with our beam's UUID.
  p = await page(`https://github.com/o/r/commit/${SHAS.forged}`, HEADER, { pinNone: true, store: { extraCAs: [{ cluster: "other.beams.run", line: ROGUE_CA }] } });
  ok("another tenant's beam with our beam's UUID draws another robot",
    p.d.querySelector(".beamsig-head-title")?.textContent === "other.beams.run" && T(p).includes("3c9e1f7a") && ours && p.d.querySelector(".beamsig-avatar")?.innerHTML !== ours, T(p).slice(0, 80));
}

console.log("\nstale result after navigation");
p = await page(`https://github.com/o/r`, HEADER, { slow: ["good"] });
p.w.history.pushState({}, "", `/o/r/commit/${SHAS.good}`);
p.d.body.insertAdjacentHTML("beforeend", HEADER);
await sleep(400); // verification now in flight
p.w.history.pushState({}, "", `/o/r`);
p.d.body.insertAdjacentHTML("beforeend", "<p>x</p>");
await sleep(1500);
ok("late result for a page we left paints nothing", !p.d.getElementById("beamsig-panel"));

console.log(`\n${pass} passed, ${fail} failed`);
process.exit(fail ? 1 : 0);
