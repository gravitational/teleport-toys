import assert from "node:assert/strict";
import { existsSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { serializeCR } from "../shared/cr.ts";
import { run } from "../shared/teleport.ts";
import { stateDir } from "../cli/beamops.ts";
import { callOperation, listCRs, loadState, reviewCR, runCR, saveState, teardown } from "../cli/ops.ts";

const id = "00000000-0000-4000-8000-000000000003";
const forgedId = "00000000-0000-4000-8000-000000000005";
const uuid = "00000000-0000-4000-8000-000000000004";
const plan = {
  kind: "change-request", summary: "Restore web replicas", risk: "low",
  steps: [{ name: "restore", run: "kubectl scale deploy/web --replicas=2", rollback: "kubectl scale deploy/web --replicas=0" }],
  executor: { username: "native-executor", beam: "executor", uuid, owner: "operator@example.com" },
};
const resource = (requestId = id, cr = plan, user = cr.executor.username) => ({
  metadata: { name: requestId }, spec: { user, roles: ["write"], state: "PENDING", request_reason: serializeCR(cr) },
});

function fixture(t, overrides = {}) {
  const dir = mkdtempSync(join(tmpdir(), "oncall-ops-"));
  const changes = { HOME: dir, PATH: `${dir}:${process.env.PATH}`, CR_PROXY: "teleport.example.com:443", TELEPORT_LOGIN_AGENT_DIR: "/native/signer", TELEPORT_IDENTITY_FILE: "/stale/identity", TELEPORT_KEY_AGENT_DIR: "/stale/key-agent", ONCALLRC: join(dir, "absent-config") };
  const previous = Object.fromEntries(Object.keys(changes).map(key => [key, process.env[key]]));
  Object.assign(process.env, changes);
  t.after(() => {
    for (const [key, value] of Object.entries(previous)) value === undefined ? delete process.env[key] : process.env[key] = value;
    rmSync(dir, { recursive: true, force: true });
  });
  const data = {
    requests: [resource()], beams: [{ id: "executor", uuid, owner: "operator@example.com" }], deployed: { request: id, plan: serializeCR(plan), owners: "operator@example.com\n", nativeOwnership: true },
    status: { phase: "COMPLETE", approved: true, request: id, executor: "native-executor", summary: plan.summary, steps: [], available: ["rollback"], next_execute: null, next_rollback: "restore" },
    output: "pod output\x1b[1A\x1b[2K\x1b]52;c;c2VjcmV0\x07", ...overrides,
  };
  const save = () => writeFileSync(join(dir, "data.json"), JSON.stringify(data));
  save();
  writeFileSync(join(dir, "tsh"), `#!${process.execPath}
const fs = require('node:fs'), path = require('node:path'), a = process.argv.slice(2);
const dir = ${JSON.stringify(dir)}, data = JSON.parse(fs.readFileSync(path.join(dir,'data.json'),'utf8'));
fs.appendFileSync(path.join(dir,'calls'), JSON.stringify({args:a, signer:process.env.TELEPORT_LOGIN_AGENT_DIR,identity:process.env.TELEPORT_IDENTITY_FILE,keyAgent:process.env.TELEPORT_KEY_AGENT_DIR})+'\\n');
if(a[2] === 'status') console.log(JSON.stringify({active:{username:data.user || 'operator@example.com'}}));
else if(a[2] === 'request' && a[3] === 'ls') console.log(JSON.stringify(data.humanRequests ?? data.requests));
else if(a[2] === 'request' && a[3] === 'review') console.log('reviewed');
else if(a[2] === 'beams' && a[3] === 'ls') { if(data.beamListDenied) { console.error('access denied'); process.exit(1); } console.log(JSON.stringify(data.beams)); }
else if(a[2] === 'beams' && a[3] === 'exec') {
  const remote = a.slice(a.indexOf('--')+1);
  if(data.unreachable) { console.error('executor unavailable'); process.exit(255); }
  if(remote[0] === 'tsh' && remote.includes('status')) console.log(JSON.stringify({active:data.assumed ? {active_requests:[data.assumed],valid_until:'2030-01-01T00:00:00Z'} : {}}));
  else if(remote[0] === 'tsh' && data.assumed) { console.error('ERROR: bot should not have active requests'); process.exit(1); }
  else if(remote[0] === 'tsh') console.log(JSON.stringify(data.requests));
  else if(remote[0] === 'cat') console.log("PROXY=teleport.example.com:443\\nKUBE_CLUSTER=example\\nROLE=write");
  else if(remote[0] === 'node') {
    const decoded = require(${JSON.stringify(join(process.cwd(), "node_modules/shell-quote"))}).parse(remote.join(' '));
    const files = {
      '/home/beams/plan-runner/request-id':data.deployed.request+'\\n',
      '/home/beams/plan-runner/cr.yaml':data.deployed.plan,
      '/etc/teleport-beam/owners':data.deployed.owners,
      '/etc/teleport-beam/sshd_config':data.deployed.nativeOwnership ? 'Port 3022\\nAuthorizedPrincipalsCommand /usr/local/bin/beams-authorized-principals %u %i\\n' : 'Port 3022\\n',
    };
    const read = (name) => ({readFileSync(file) { if(!(file in files)) throw new Error('unexpected binding read '+file); return files[file]; }});
    Function('require','process',decoded[2])(read,process);
  }
  else if(remote[0] === 'bash') console.log(JSON.stringify({output:data.output,isError:false,status:data.status}));
  else if(remote[0] === 'test') { if(data.tshError) { console.error('ERROR: ssh: handshake failed: EOF'); process.exit(1); } const check = require(${JSON.stringify(join(process.cwd(), "node_modules/shell-quote"))}).parse(remote.join(' ')).join(' '); process.exit(check === 'test ! -e /home/beams/plan-runner/state/initialized' && data.journalMissing ? 0 : 1); }
  else process.exit(93);
} else if(a[2] === 'beams' && a[3] === 'scp') {
  const journal = a[4].includes('state.json');
  if(data.archiveFailure === 'both' || data.archiveFailure === (journal ? 'journal' : 'log')) process.exit(91);
  fs.writeFileSync(a[5], journal ? JSON.stringify({version:1}) : data.log ?? JSON.stringify({msg:'command executed',argv:['kubectl','scale','deploy/web','--replicas=2'],phase:'COMPLETE',code:0})+'\\n');
} else if(a[2] !== 'beams' || a[3] !== 'rm') process.exit(92);
`, { mode: 0o755 });
  const calls = () => existsSync(join(dir, "calls")) ? readFileSync(join(dir, "calls"), "utf8").trim().split("\n").map(JSON.parse) : [];
  return { dir, data, save, calls };
}

test("list and action paths reject forged request bindings, including a poisoned cache", async (t) => {
  const f = fixture(t);
  f.data.requests.push(resource(forgedId, { ...plan, executor: { ...plan.executor, username: "mallory" } }));
  f.data.requests.push(resource("00000000-0000-4000-8000-000000000006")); // copied reason, different request
  f.data.requests.push(resource("00000000-0000-4000-8000-000000000007", { ...plan, summary: "replaced plan" }));
  f.save();
  saveState({ requestId: forgedId, target: "kube", beam: "executor", beamUuid: uuid });
  assert.deepEqual((await listCRs()).filter(request => request.visibility === "owned").map(request => request.id), [id]);
  for (const action of [() => callOperation(forgedId, "execute"), () => teardown(forgedId), () => reviewCR(forgedId, "approve", "approve")]) {
    await assert.rejects(action(), /no executor known|not bound|separate submitter|does not match/);
  }
  assert.equal(f.calls().some(call => call.args.includes("review") || call.args.includes("rm") || call.args.includes("bash")), false);
  f.data.beams[0].owner = "mallory";
  f.save();
  assert.ok((await listCRs()).every(request => request.visibility === "snapshot"));
  await assert.rejects(callOperation(id, "execute"), /ownership/);
});

test("review switches to the human profile while executor transport retains its native signer", async (t) => {
  const f = fixture(t, { user: "reviewer@example.com", beams: [] });
  assert.equal((await listCRs())[0].visibility, "reviewable");
  assert.equal(await reviewCR(id, "approve", "Reviewed every step"), "reviewed\n");
  const review = f.calls().find(call => call.args.includes("review"));
  for (const key of ["signer", "identity", "keyAgent"]) assert.equal(review[key], undefined, key);
  assert.equal(f.calls().some(call => call.args.includes("exec")), false);
});

test("a reviewer can list and review requests without permission to list beams", async (t) => {
  const f = fixture(t, { user: "reviewer@example.com", beamListDenied: true });
  assert.equal((await listCRs())[0].visibility, "reviewable");
  assert.equal(await reviewCR(id, "approve", "Reviewed every step"), "reviewed\n");
  assert.equal(f.calls().some(call => call.args[3] === "exec" || call.args[3] === "rm"), false);
});

test("an unavailable beam listing never reports a cached executor as gone", async (t) => {
  fixture(t, { humanRequests: [], beamListDenied: true });
  saveState({ requestId: id, target: "kube", beam: "executor", beamUuid: uuid });
  const [request] = await listCRs();
  assert.equal(request.visibility, "snapshot");
  assert.equal(request.state, "EXECUTOR_UNAVAILABLE");
  await assert.rejects(teardown(id, () => {}), /access denied/);
});

test("an owner whose request is visible gets an error, not a partial list, when beams cannot be listed", async (t) => {
  fixture(t, { beamListDenied: true });
  await assert.rejects(listCRs(), /access denied/, "hiding the owner's request would let s file it twice");
});

test("an owner with a cached plan gets an error, not a partial list, when beams cannot be listed", async (t) => {
  fixture(t, { humanRequests: [], beamListDenied: true });
  saveState({ requestId: id, target: "kube", beam: "executor", beamUuid: uuid, plan: serializeCR(plan) });
  await assert.rejects(listCRs(), /access denied/);
});

test("a reviewer sharing the submitter's laptop cache still lists requests without beam access", async (t) => {
  fixture(t, { user: "reviewer@example.com", beamListDenied: true });
  saveState({ requestId: id, target: "kube", beam: "executor", beamUuid: uuid, plan: serializeCR(plan) });
  assert.equal((await listCRs()).find(request => request.id === id)?.visibility, "reviewable");
});

test("an executor started from a beam binds to every owner Beams listed, and none of them may review it", async (t) => {
  const owners = ["bot-beam-investigator", "bot-beam-thread", "operator@example.com"];
  const chained = { ...plan, executor: { ...plan.executor, owner: "bot-beam-thread", caller: "bot-beam-investigator", parent: "investigator", owners } };
  const f = fixture(t, { user: "bot-beam-thread", requests: [resource(id, chained)], beams: [{ id: "executor", uuid, owner: "bot-beam-investigator" }],
    deployed: { request: id, plan: serializeCR(chained), owners: owners.join("\n") + "\n", nativeOwnership: true } });
  assert.equal((await listCRs())[0].visibility, "owned");
  await callOperation(id, "execute", () => {});
  f.data.deployed.owners = "bot-beam-thread\nbot-beam-investigator\n"; f.save();
  await assert.rejects(callOperation(id, "execute", () => {}), /owners \[bot-beam-investigator, bot-beam-thread\] do not match the reviewed binding \[bot-beam-investigator, bot-beam-thread, operator@example.com\]/);
  f.data.user = "operator@example.com"; f.data.deployed.owners = owners.join("\n") + "\n"; f.save();
  await assert.rejects(reviewCR(id, "approve", "Reviewed every step"), /separate submitter/, "an owner up the chain can open a shell in the executor");
  assert.notEqual((await listCRs()).find((request) => request.id === id)?.visibility, "reviewable");
});

test("nested executors bind to the human SSH owner even after the parent investigator is removed", async (t) => {
  const nested = { ...plan, executor: { ...plan.executor, caller: "native-investigator", parent: "investigator" } };
  const f = fixture(t, { requests: [resource(id, nested)], beams: [{ id: "executor", uuid, owner: "native-investigator" }],
    deployed: { request: id, plan: serializeCR(nested), owners: "operator@example.com\nnative-investigator\n", nativeOwnership: true } });
  assert.deepEqual((await listCRs()).map(request => request.id), [id]);
  f.data.deployed.owners += "mallory\n"; f.save();
  assert.equal((await listCRs())[0].visibility, "snapshot", "a changed owner chain cannot authorize actions");
  f.data.deployed.owners = "operator@example.com\nnative-investigator\n"; f.data.deployed.nativeOwnership = false; f.save();
  assert.equal((await listCRs())[0].visibility, "snapshot", "legacy beams without native ownership enforcement are not actionable");
});

for (const failure of ["log", "journal", "both", undefined]) test(`teardown archives both records before removal: ${failure ?? "success"}`, async (t) => {
  const f = fixture(t, { archiveFailure: failure });
  if (failure) {
    await assert.rejects(teardown(id, () => {}), /Executor retained; retry teardown/);
    assert.notEqual(loadState(id)?.phase, "TORN_DOWN");
    assert.equal(f.calls().some(call => call.args[3] === "rm"), false);
  } else {
    const lines = [];
    await teardown(id, (line) => lines.push(line));
    assert.ok(lines.includes(readFileSync(join(stateDir(), `${id}.summary.md`), "utf8").trimEnd()), "the summary itself is printed, not only its path");
    assert.equal(loadState(id).phase, "TORN_DOWN");
    assert.deepEqual(f.calls().filter(call => call.args[3] === "rm").map(call => call.args[4]), [uuid]);
    for (const suffix of ["exec.log", "exec-state.json", "summary.md"]) {
      assert.equal(statSync(join(stateDir(), `${id}.${suffix}`)).mode & 0o777, 0o600);
    }
  }
  assert.equal(f.calls().filter(call => call.args[3] === "scp").length, 2);
  if (failure) {
    f.data.archiveFailure = undefined; f.save();
    await teardown(id, () => {});
    assert.equal(loadState(id).phase, "TORN_DOWN", "retry can safely archive and remove the same executor");
  }
});

test("teardown's summary lists approval checks that refused to run", async (t) => {
  fixture(t, { log: JSON.stringify({ ts: "2026-12-04T22:00:00Z", msg: "approval check failed", op: "execute", step: "restore", kind: "run", error: "access request is PENDING, not APPROVED" }) + "\n" });
  await teardown(id, () => {});
  const summary = readFileSync(join(stateDir(), `${id}.summary.md`), "utf8");
  assert.match(summary, /## Refused before running: 1\n- 2026-12-04T22:00:00Z  access request is PENDING, not APPROVED/);
});

// The TUI submits from inside the investigator, so the laptop may have no record of the failed setup.
for (const record of ["laptop", "none"]) test(`teardown removes an executor whose setup failed before it wrote a journal or log: ${record} record`, async (t) => {
  const f = fixture(t, { archiveFailure: "both", journalMissing: true });
  if (record === "laptop") saveState({ requestId: id, target: "kube", beam: "executor", beamUuid: uuid, plan: serializeCR(plan), phase: "BOOTSTRAP_FAILED" });
  const lines = [];
  await teardown(id, (line) => lines.push(line));
  assert.equal(loadState(id).phase, "TORN_DOWN");
  assert.deepEqual(f.calls().filter(call => call.args[3] === "rm").map(call => call.args[4]), [uuid]);
  assert.match(lines.join("\n"), /setup had failed, removing the executor anyway: .*log\/summary not saved.*journal not saved/s);
});

test("teardown keeps the executor when tsh fails while checking whether setup ran", async (t) => {
  const f = fixture(t, { archiveFailure: "both", tshError: true });
  await assert.rejects(teardown(id, () => {}), /Executor retained; retry teardown/);
  assert.equal(f.calls().some(call => call.args[3] === "rm"), false);
});

test("run stops with a clear message when approval takes too long, and runs nothing", async (t) => {
  const f = fixture(t);
  Object.assign(f.data.status, { phase: "READY", approved: false, approvalNote: "access request is PENDING, not APPROVED", available: [] }); f.save();
  saveState({ requestId: id, target: "kube", beam: "executor", beamUuid: uuid, plan: serializeCR(plan) });
  const original = globalThis.setTimeout;
  let waits = 0;
  t.mock.method(globalThis, "setTimeout", (fn, ms, ...rest) => { if (ms === 10_000) { waits++; ms = 0; } return original(fn, ms, ...rest); });
  await assert.rejects(runCR(id, () => {}), new RegExp(`^Error: stopped waiting for approval of request ${id} after 15 minutes \\(access request is PENDING, not APPROVED\\)\\. After a reviewer approves it, run npm run oncall -- run ${id} again\\.$`));
  assert.equal(waits, 90);
  assert.equal(f.calls().some(call => call.args.includes("--invocation")), false);
});

for (const note of ["access request is DENIED, not APPROVED", "access request expired at 2026-01-01T00:00:00Z", "request differs from the immutable deployed plan"]) test(`run stops at once on a request that can never be approved: ${note}`, async (t) => {
  const f = fixture(t);
  Object.assign(f.data.status, { phase: "READY", approved: false, approvalNote: note, available: [] }); f.save();
  saveState({ requestId: id, target: "kube", beam: "executor", beamUuid: uuid, plan: serializeCR(plan) });
  let waits = 0;
  const original = globalThis.setTimeout;
  t.mock.method(globalThis, "setTimeout", (fn, ms, ...rest) => { if (ms === 10_000) { waits++; ms = 0; } return original(fn, ms, ...rest); });
  await assert.rejects(runCR(id, () => {}), { message: `request ${id} cannot run (${note}). File a new change request.` });
  assert.equal(waits, 0);
  assert.equal(f.calls().some(call => call.args.includes("--invocation")), false);
});

test("a terminal run returns even when its request is no longer approved", async (t) => {
  const f = fixture(t);
  f.data.status.phase = "ROLLED_BACK"; f.data.status.approved = false; f.data.status.available = []; f.save();
  const original = globalThis.setTimeout;
  t.mock.method(globalThis, "setTimeout", (fn, ms, ...rest) => {
    assert.notEqual(ms, 10_000, "a terminal phase must never enter the approval wait loop");
    return original(fn, ms, ...rest);
  });
  assert.equal(await runCR(id, () => {}), "ROLLED_BACK");
});

test("CLI request reasons and executor output cannot send terminal instructions", async (t) => {
  const f = fixture(t);
  let output = "";
  await callOperation(id, "rollback", text => { output += text; });
  assert.match(output, /pod output/);
  assert.doesNotMatch(output, /\x1b|\x9b/);
  f.data.requests[0].spec.request_reason = "steps:\n- reviewed command\x1b[1A\x1b[2K\x1b]52;c;c2VjcmV0\x07";
  f.save();
  const result = await run([process.execPath, "--import", "tsx", "cli/oncall.ts", "status", id], { echo: false });
  assert.equal(result.code, 0, result.stderr);
  assert.match(result.stdout, /steps:\\n- reviewed command/);
  assert.match(result.stdout, /Approving grants native-executor write directly/);
  assert.match(result.stdout, /--- executor ---\n\{\n  "phase": "COMPLETE"/, "status includes the live executor steps");
  assert.doesNotMatch(result.stdout, /\x1b|\x9b/);
  f.data.unreachable = true; f.save();
  const offline = await run([process.execPath, "--import", "tsx", "cli/oncall.ts", "status", id], { echo: false });
  assert.equal(offline.code, 0, offline.stderr);
  assert.match(offline.stdout, /executor unavailable: .*\n--- executor \(saved record\) ---/s, "an unreachable executor still shows the request and the saved record");
});

test("status finds the executor through Teleport when this computer has no record of it", async (t) => {
  fixture(t);
  const result = await run([process.execPath, "--import", "tsx", "cli/oncall.ts", "status", id], { echo: false });
  assert.equal(result.code, 0, result.stderr);
  assert.match(result.stdout, /--- executor ---\n\{\n  "phase": "COMPLETE"/);
});

test("an executor that has assumed its request still lists it and shows it in status", async (t) => {
  const f = fixture(t, { humanRequests: [], assumed: id });
  saveState({ requestId: id, target: "kube", beam: "executor", beamUuid: uuid });
  const [request] = await listCRs();
  assert.equal(request.visibility, "owned");
  assert.equal(request.state, "APPROVED");
  assert.equal(request.accessExpiry, "2030-01-01T00:00:00Z");
  assert.deepEqual(request.roles, ["write"]);
  const result = await run([process.execPath, "--import", "tsx", "cli/oncall.ts", "status", id], { echo: false });
  assert.equal(result.code, 0, result.stderr);
  assert.match(result.stdout, new RegExp(`request ${id}\\n.*roles:   write\\n.*state:   APPROVED`, "s"));
  f.data.assumed = "00000000-0000-4000-8000-000000000009"; f.save();
  assert.equal((await listCRs())[0].visibility, "snapshot", "a different assumed request proves nothing about this one");
});

test("cache paths require complete UUIDs", () => {
  for (const requestId of ["../../../.claude/settings", "../plan", "00000000-0000-4000-8000-000000000003/../../settings"]) {
    assert.throws(() => saveState({ requestId, target: "kube", beamUuid: uuid }), /invalid.*UUID/);
    assert.throws(() => loadState(requestId), /invalid.*UUID/);
  }
});


test("operator recovers an executor whose request is invisible to the human", async (t) => {
  const f = fixture(t, { humanRequests: [] });
  saveState({ requestId: id, target: "kube", beam: "executor", beamUuid: uuid, plan: serializeCR(plan) });
  const listed = await listCRs();
  assert.deepEqual(listed.map(r => [r.id, r.visibility]), [[id, "owned"]]);
  await callOperation(id, "rollback", () => {});
  assert.ok(f.calls().some(c => c.args.includes("--my-requests")));
});

test("missing or unreachable executor remains visible and teardown never removes an unverified beam", async (t) => {
  const f = fixture(t, { humanRequests: [], unreachable: true });
  saveState({ requestId: id, target: "kube", beam: "executor", beamUuid: uuid, plan: serializeCR(plan) });
  assert.equal((await listCRs())[0].state, "EXECUTOR_UNAVAILABLE");
  await assert.rejects(teardown(id, () => {}), error => {
    assert.match(error.message, /executor unavailable/);
    assert.doesNotMatch(error.message, /readFileSync|node -e/);
    return true;
  });
  assert.equal(f.calls().some(c => c.args[3] === "rm"), false);
  f.data.beams = []; f.save();
  assert.equal((await listCRs())[0].state, "BEAM_GONE");
  let output = "";
  await teardown(id, line => { output += line; });
  assert.match(output, /already gone/);
  assert.equal(loadState(id).phase, "TORN_DOWN");
  assert.equal(f.calls().some(c => c.args[3] === "rm"), false);
});

test("binding fields and deployed plan are checked independently of the request reason", async (t) => {
  const f = fixture(t);
  for (const mutate of [
    d => { d.requests[0].spec.user = "wrong"; },
    d => { const altered = { ...plan, executor: { ...plan.executor, beam: "different-beam" } }; d.requests[0].spec.request_reason = d.deployed.plan = serializeCR(altered); },
    d => { d.requests[0].spec.request_reason = serializeCR({ ...plan, executor: { ...plan.executor, owner: "other" } }); },
    d => { d.requests[0].spec.request_reason = serializeCR({ ...plan, executor: { ...plan.executor, uuid: "00000000-0000-4000-8000-000000000009" } }); },
    d => { d.deployed.plan = serializeCR({ ...plan, summary: "different" }); },
    d => { d.deployed.request = forgedId; },
  ]) {
    const before = structuredClone(f.data); mutate(f.data); f.save();
    assert.equal((await listCRs()).some(r => r.visibility === "owned"), false);
    Object.assign(f.data, before); f.save();
  }
});


test("legacy cached runs remain visible when their executor is gone", async (t) => {
  fixture(t, { humanRequests: [], beams: [] });
  saveState({ requestId: id, target: "kube", beam: "executor", beamUuid: uuid });
  const [request] = await listCRs();
  assert.equal(request.state, "BEAM_GONE");
  assert.equal(request.planUnavailable, true);
  assert.match(request.reason, /no cached plan/);
  await teardown(id, () => {});
  assert.equal(loadState(id).phase, "TORN_DOWN");
});
