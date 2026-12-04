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
const OTHER_SIG = fx("sig-forged.sig"); // claims example.beams.run, rogue CA
let pass = 0, fail = 0;
const ok = (n, c, d) => { c ? pass++ : fail++; console.log(`  ${c ? "ok  " : "FAIL"} ${n}${!c && d ? " — " + d : ""}`); };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
// chrome.storage.local over `store`. Like the real API: an object argument
// returns ONLY the keys it names (with those values as defaults).
const storageOf = (store) => ({
  get: async (k) => (k === null ? { ...store } : typeof k === "string" ? { [k]: store[k] }
    : Object.fromEntries(Object.entries(k).map(([key, d]) => [key, key in store ? store[key] : d]))),
  set: async (o) => Object.assign(store, o), remove: async () => {} });

const COMMITS = {
  good: { signature: GOOD, payload: MSG, verified: false, reason: "unknown_signature_type" },
  tampered: { signature: GOOD, payload: MSG + "x", verified: false, reason: "unknown_signature_type" },
  bare: { signature: BARE, payload: MSG, verified: false, reason: "unknown_key" },
  pgp: { signature: "-----BEGIN PGP SIGNATURE-----\nabc\n-----END PGP SIGNATURE-----", payload: "x", verified: true, reason: "valid" },
  unsigned: { signature: null, payload: null, verified: false, reason: "unsigned" },
  nochain: { signature: fx("sig-no-chain.sig"), payload: MSG, verified: false, reason: "unknown_signature_type" },
};
const SHAS = { good: "a".repeat(40), tampered: "b".repeat(40), bare: "c".repeat(40), pgp: "d".repeat(40), unsigned: "e".repeat(40), nochain: "1".repeat(40) };
const bySha = Object.fromEntries(Object.entries(SHAS).map(([k, v]) => [v, k]));

const OTHER_CA = "cert-authority ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBIkK4nb+naLyVCXVigbNvs727vk63PRkkMwknE6R3xJTjRJzDg+cWgF09Ah5ivkrIkRfz7bY4xR4jA4ouI/vPK4= clustername=other.beams.run&type=user";
const FIXTURE_CA = fx("teleport-user-ca.txt").trim();
// The CA that signed sig-forged.sig (seeded_key("rogue CA") in make-fixtures.py).
const ROGUE_CA = "cert-authority ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBM5jcU426mkKpI07+WYdU8e3cBLrWxZewGOrixnPAFwdmxfQIoIrHOtquHg+fFfmfCnvMGSyxEHmddBI70rQc0E= clustername=other.beams.run&type=user";
// The same key standing in for example.beams.run's new CA after a rotation.
const NEW_CA = ROGUE_CA.replace("other.beams.run", "example.beams.run");

// The extension ships no CA. Each page adds the synthetic fixture CA as an
// extraCAs entry, as if pasted in the options, or with `pinOther` an unrelated
// CA, so only an on-demand fetch can verify. A store that already has extraCAs
// keeps them.
// `exportFor(cluster)`: what the background worker would return for it.
// `refs`: branch name -> sha, resolved as the API does.
async function page(url, html, { status, store = {}, slow = [], pinOther = false, pinNone = false, exportFor, refs = {} } = {}) {
  if (!pinNone && !store.extraCAs) {
    store.extraCAs = [pinOther ? { cluster: "other.beams.run", line: OTHER_CA } : { cluster: "example.beams.run", line: FIXTURE_CA }];
  }
  const dom = new JSDOM(`<!doctype html><body>${html}</body>`, { url, runScripts: "outside-only", pretendToBeVisual: true });
  const w = dom.window;
  Object.defineProperty(w, "crypto", { value: globalThis.crypto });
  w.TextEncoder = TextEncoder; w.TextDecoder = TextDecoder;
  const calls = [], logs = [];
  w.console.debug = (...a) => logs.push(a.join(" "));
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
  w.chrome = { storage: { local: storageOf(store) } };
  const asked = [];
  w.chrome.runtime = {
    lastError: null,
    sendMessage: (msg, cb) => {
      asked.push(msg.cluster);
      const text = exportFor ? exportFor(msg.cluster) : null;
      setTimeout(() => cb(text === null ? { ok: false, error: "unreachable" } : { ok: true, text }), 5);
    },
  };
  for (const s of scripts) w.eval(readFileSync(join(ext, s), "utf8"));
  await sleep(700);
  return { w, d: w.document, calls, store, asked, logs };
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
ok("the panel leads with the cluster", p.d.querySelector(".beamsig-head-title")?.textContent === "example.beams.run", T(p).slice(0, 80));
ok("...then the beam, by its attested alias", p.d.querySelector(".beamsig-head-beam")?.textContent === "Signed by beam copper-kite (3c9e1f7a…)");
ok("...and draws no checkmark", !T(p).includes("✓"));
ok("alias row is attested, not 'unavailable'", T(p).includes("from the signed delegation chain") && !T(p).includes("unavailable"));
{
  const lines = [...p.d.querySelectorAll(".beamsig-chain-link")].map((e) => e.textContent);
  ok("delegation chain shown, cluster first", lines.join(" | ") === "cluster (example.beams.run) | └── user (owner@example.com) |     └── beam (copper-kite)", lines.join(" | "));
}
ok("sandbox caveat shown", T(p).includes("SANDBOX"));
ok("GitHub badge untouched", p.d.querySelector('[class*="SignedCommitBadge"]').textContent === "Unverified");
ok("cache populated", Object.keys(p.store).some((k) => k.startsWith("sig:")));
const p2 = await page(`https://github.com/o/r/commit/${SHAS.good}`, HEADER, { store: p.store });
ok("2nd view served from cache, no fetch", p2.calls.length === 0 && T(p2).includes("cached"));

console.log("\na beam certificate with no delegation chain");
p = await page(`https://github.com/o/r/commit/${SHAS.nochain}`, HEADER);
ok("verifies, and says the alias is unavailable", T(p).includes("Signed by beam") && T(p).includes("unavailable"), T(p).slice(0, 120));
ok("...and shows no owner, not even the Key ID", !p.d.querySelector(".beamsig-owner") && !T(p).includes("owner@example.com"), T(p));

console.log("\nnegative / other states");
p = await page(`https://github.com/o/r/commit/${SHAS.tampered}`, HEADER);
ok("tampered => 'did NOT verify'", T(p).includes("did NOT verify") && p.d.querySelector(".beamsig-bad"));
p = await page(`https://github.com/o/r/commit/${SHAS.bare}`, HEADER);
ok("bare key => not a beam signature (info)", T(p).includes("Not a beam signature") && p.d.querySelector(".beamsig-info"), T(p));
p = await page(`https://github.com/o/r/commit/${SHAS.pgp}`, HEADER);
ok("PGP => not an SSH signature", T(p).includes("Not an SSH signature"));
p = await page(`https://github.com/o/r/commit/${SHAS.unsigned}`, HEADER);
ok("unsigned => no panel", !p.d.getElementById("beamsig-panel"));
ok("...but the console says the page was checked (README Troubleshooting)", p.logs.includes(`[beamsig] checking commit o/r@${SHAS.unsigned}`), p.logs.join(" | "));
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
ok("...and the panel says the cluster is untrusted, and discovery is turned off", p.d.querySelector(".beamsig-head-title")?.textContent === "Untrusted cluster" && T(p).includes("turned off") && T(p).includes("add its CA to the Additional CAs box in the extension options"), T(p));

p = await page(GOODURL, HEADER, { pinOther: true, exportFor: serve, store: { ...ALLOW } });
ok("asked the cluster named in the cert", p.asked.join() === "example.beams.run", p.asked.join());
ok("verifies against the discovered CA", T(p).includes("Signed by beam"), T(p).slice(0, 120));
ok("reports it as DISCOVERED, not pinned by you", T(p).includes("discovered from example.beams.run") && T(p).includes("NOT pinned by you"));
ok("pinned on first use (persisted)", Object.keys(p.store).includes("pin:example.beams.run"));
const pinned = { ...p.store };
p = await page(GOODURL, HEADER, { pinOther: true, exportFor: () => null, store: { ...pinned, discoverAllow: [] } });
ok("next view uses the stored pin, with discovery turned off", p.asked.length === 0 && T(p).includes("Signed by beam") && T(p).includes("discovered from"), T(p).slice(0, 100));

p = await page(GOODURL, HEADER, { pinOther: true, exportFor: () => FIXTURE_CA, store: { ...ALLOW, "pin:example.beams.run": { text: OTHER_CA.replace("other", "example"), fetchedAt: 1 } } });
ok("an existing pin that does not verify is NEVER overwritten", p.asked.length === 0 && p.store["pin:example.beams.run"].fetchedAt === 1, `${p.asked}`);
ok("...and it is a failure that points at rotation, not 'not a beam signature'", T(p).includes("did NOT verify") && T(p).includes("rotated its CA") && T(p).includes("add the new CA from https://example.beams.run/webapi/auth/export?type=user to the Additional CAs box") && !T(p).includes("forget"), T(p));
p = await page(GOODURL, HEADER, { exportFor: () => FIXTURE_CA, store: { extraCAs: [{ cluster: "example.beams.run", line: OTHER_CA.replace("other", "example") }] } });
ok("an added CA that does not verify: add the new CA next to it, not replace it", p.asked.length === 0 && T(p).includes("did NOT verify") && T(p).includes("add the new CA from https://example.beams.run/webapi/auth/export?type=user to the Additional CAs box") && !T(p).includes("replace"), T(p));

p = await page(GOODURL, HEADER, { pinOther: true, exportFor: () => null, store: { ...ALLOW } });
ok("unreachable cluster => info panel, says the cluster is untrusted and discovery failed", p.d.querySelector(".beamsig-head-title")?.textContent === "Untrusted cluster" && T(p).includes("discovery failed") && p.d.querySelector(".beamsig-info"), T(p));
ok("...and nothing is pinned", !Object.keys(p.store).some((k) => k.startsWith("pin:")));
p = await page(GOODURL, HEADER, { pinOther: true, exportFor: () => OTHER_CA.replace("other", "example"), store: { ...ALLOW } });
ok("cluster serves a different CA => FAILED (false claim)", T(p).includes("did NOT verify") && T(p).includes("claims cluster"), T(p));
p = await page(GOODURL, HEADER, { pinOther: true, exportFor: serve, store: { discoverAllow: ["*.corp.example"] } });
ok("a custom allowlist from an older build means the default list", p.asked.join() === "example.beams.run" && T(p).includes("Signed by beam"), `${p.asked} ${T(p).slice(0, 80)}`);
p = await page(GOODURL, HEADER);
ok("a matching user-added CA is preferred: no discovery", p.asked.length === 0 && !T(p).includes("discovered"));

console.log("\na forgery claiming a cluster whose CA we already hold");
{
  // The real CA is pinned (as after a first discovery); a certificate from a
  // rogue CA claims the same cluster.
  const pin = { "pin:example.beams.run": { text: FIXTURE_CA, fetchedAt: 1 } };
  const forged = { signature: OTHER_SIG, payload: MSG, verified: false, reason: "unknown_signature_type" };
  COMMITS.forged = forged;
  SHAS.forged = "9".repeat(40);
  bySha[SHAS.forged] = "forged";
  p = await page(`https://github.com/o/r/commit/${SHAS.forged}`, HEADER, { pinNone: true, exportFor: () => FIXTURE_CA, store: { ...pin } });
  ok("is a red failure", T(p).includes("did NOT verify") && p.d.querySelector(".beamsig-bad"), T(p));
  ok("...and nothing was fetched", p.asked.length === 0, p.asked.join());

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
  for (const [name, opts] of [["ours user-added, theirs discovered", { store: { ...rogue } }],
    ["ours discovered, theirs discovered", { pinNone: true, store: { ...ours, ...rogue } }]]) {
    p = await page(forgedUrl, HEADER, { ...opts, store: { ...opts.store } });
    ok(`${name}: a red failure, nothing fetched`, T(p).includes("did NOT verify") && p.d.querySelector(".beamsig-bad") && p.asked.length === 0, T(p).slice(0, 120));
  }
  p = await page(forgedUrl, HEADER, { pinNone: true, store: { ...ours, extraCAs: [{ cluster: "other.beams.run", line: ROGUE_CA }] } });
  ok("ours discovered, theirs added in options: theirs, with the claim not authoritative",
    p.d.querySelector(".beamsig-head-title")?.textContent === "other.beams.run" && T(p).includes("NOT authoritative"), T(p).slice(0, 120));

  // sig-forged.sig with the claim spelled EXAMPLE.beams.run, or example.beams.run.
  for (const [spelling, file, sha] of [["in upper case", "sig-forged-upper.sig", "8"], ["with a trailing dot", "sig-forged-dot.sig", "7"]]) {
    COMMITS[file] = { signature: fx(file), payload: MSG, verified: false, reason: "unknown_signature_type" };
    SHAS[file] = sha.repeat(40);
    bySha[SHAS[file]] = file;
    for (const [name, opts] of [["user-added", {}], ["discovered", { pinNone: true, store: { ...ours } }]]) {
      p = await page(`https://github.com/o/r/commit/${SHAS[file]}`, HEADER, { ...opts, store: { ...opts.store, ...rogue } });
      ok(`claim ${spelling}, ours ${name}, theirs discovered: a red failure, nothing fetched`, T(p).includes("did NOT verify") && p.d.querySelector(".beamsig-bad") && p.asked.length === 0, T(p).slice(0, 160));
    }
  }
}

console.log("\na rotated CA added next to the old one");
for (const [name, store] of [
  ["both in the CA box", { extraCAs: [{ cluster: "example.beams.run", line: FIXTURE_CA }, { cluster: "example.beams.run", line: NEW_CA }] }],
  ["the old one discovered, the new one in the CA box", { "pin:example.beams.run": { text: FIXTURE_CA + "\n", fetchedAt: 1 }, extraCAs: [{ cluster: "example.beams.run", line: NEW_CA }] }],
]) {
  for (const [which, sha] of [["an older commit", SHAS.good], ["a newer commit", SHAS.forged]]) {
    p = await page(`https://github.com/o/r/commit/${sha}`, HEADER, { exportFor: () => null, store: structuredClone(store) });
    ok(`${name}: ${which} verifies, nothing fetched`, T(p).includes("Signed by beam") && p.asked.length === 0, T(p).slice(0, 120));
  }
}

console.log("\nuser-added CAs from the options page");
p = await page(`https://github.com/o/r/commit/${SHAS.good}`, HEADER, {
  pinOther: true, exportFor: () => null,
  store: { extraCAs: [{ cluster: "example.beams.run", line: FIXTURE_CA }] },
});
ok("extraCAs saved in options are used", T(p).includes("Signed by beam"), T(p).slice(0, 120));
ok("...and the heading says it was added in the options, with no extra warning", T(p).includes("(added in the extension's options)") && !T(p).includes("not shipped"), T(p));

console.log("\nnavigating between commits");
p = await page(`https://github.com/o/r/commit/${SHAS.good}`, HEADER);
ok("panel on the signed commit", T(p).includes("Signed by beam"));
p.w.history.pushState({}, "", `/o/r/commit/${SHAS.unsigned}`);
p.d.body.insertAdjacentHTML("beforeend", "<p>x</p>");
await sleep(700);
ok("the unsigned commit does not keep the previous panel", !p.d.getElementById("beamsig-panel"));

console.log("\nstale result after navigation");
p = await page(`https://github.com/o/r`, HEADER, { slow: ["good"] });
p.w.history.pushState({}, "", `/o/r/commit/${SHAS.good}`);
p.d.body.insertAdjacentHTML("beforeend", HEADER);
await sleep(400); // verification now in flight
p.w.history.pushState({}, "", `/o/r`);
p.d.body.insertAdjacentHTML("beforeend", "<p>x</p>");
await sleep(1500);
ok("late result for a page we left paints nothing", !p.d.getElementById("beamsig-panel"));

console.log("\noptions page");
{
  const store = { discoverAllow: [] };
  const dom = new JSDOM(readFileSync(join(ext, "src", "options.html"), "utf8"), { url: "https://ext.invalid/src/options.html", runScripts: "outside-only" });
  const w = dom.window, d = w.document;
  Object.defineProperty(w, "crypto", { value: globalThis.crypto });
  w.TextEncoder = TextEncoder; w.TextDecoder = TextDecoder;
  w.chrome = { storage: { local: storageOf(store) } };
  for (const s of [...d.querySelectorAll("script[src]")].map((e) => e.getAttribute("src"))) w.eval(readFileSync(join(ext, "src", s), "utf8"));
  await sleep(50);
  ok("discovery saved as off => the box is unchecked", d.getElementById("discoverAllow").checked === false);
  d.getElementById("discoverAllow").checked = true;
  d.getElementById("extraCAs").value = fx("teleport-user-ca.txt"); // what `beamsig trust` writes to trusted/<cluster>.ca
  d.getElementById("save").click();
  await sleep(50);
  ok("checked and saved => null (the default list) is stored", store.discoverAllow === null, JSON.stringify(store.discoverAllow));
  ok("...and a pasted trusted/<cluster>.ca file is saved as that cluster's CA", JSON.stringify(store.extraCAs) === JSON.stringify([{ cluster: "example.beams.run", line: FIXTURE_CA }]), JSON.stringify(store.extraCAs));
  d.getElementById("extraCAs").value = `${FIXTURE_CA}\n${NEW_CA}\n`;
  d.getElementById("save").click();
  await sleep(50);
  ok("...and a new CA pasted below the old one keeps both", JSON.stringify(store.extraCAs) === JSON.stringify([{ cluster: "example.beams.run", line: FIXTURE_CA }, { cluster: "example.beams.run", line: NEW_CA }]), JSON.stringify(store.extraCAs));
  d.getElementById("discoverAllow").checked = false;
  d.getElementById("save").click();
  await sleep(50);
  ok("unchecked and saved => [] (off) is stored", JSON.stringify(store.discoverAllow) === "[]", JSON.stringify(store.discoverAllow));
}

console.log("\nbackground worker");
{
  const w = new JSDOM("", { runScripts: "outside-only" }).window;
  const fetched = [];
  w.fetch = async (u) => { fetched.push(u); throw new Error("must not fetch"); };
  let listener;
  w.chrome = { runtime: { id: "me", onMessage: { addListener: (f) => (listener = f) } }, storage: { local: storageOf({}) } };
  for (const s of manifest.background.scripts) w.eval(readFileSync(join(ext, s), "utf8"));
  const res = await new Promise((r) => listener({ type: "beamsig:fetch-ca", cluster: "evil.com" }, { id: "me", tab: { url: "https://github.com/o/r" } }, r));
  ok("a cluster outside the allowlist gets ok: false, and nothing is fetched", res.ok === false && fetched.length === 0, `${JSON.stringify(res)} ${fetched}`);
}

console.log(`\n${pass} passed, ${fail} failed`);
process.exit(fail ? 1 : 0);
