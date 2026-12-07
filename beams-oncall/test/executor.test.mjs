import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import { once } from "node:events";
import { mkdtempSync, rmSync, readFileSync, writeFileSync, existsSync, mkdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";
import { randomUUID } from "node:crypto";
import { run } from "../shared/teleport.ts";
import { profileStateDir } from "../shared/settings.ts";
import { serializeCR } from "../shared/cr.ts";

function localEnv() {
  const env = { ...process.env, ONCALLRC: "/nonexistent-oncall-config" };
  for (const k of ["CR_PROXY", "TELEPORT_PROXY", "TELEPORT_IDENTITY_FILE", "TELEPORT_KEY_AGENT_DIR", "TELEPORT_LOGIN_AGENT_DIR"]) delete env[k];
  return env;
}

async function executor(t, file = "test/fixtures/plan-ok.yaml", allowed = "true,false,echo") {
  const dir = mkdtempSync(join(tmpdir(), "oncall-runner-test-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const base = [process.execPath, "--import", "tsx", "plan-runner/runner.ts"];
  const config = ["--insecure-cr-file", file, "--state-dir", dir, "--allow", allowed];
  const invoke = async (op, opts = {}) => {
    const result = await run([...base, op, ...config, ...(op === "init" || op === "status" ? [] : ["--invocation", opts.id ?? randomUUID()]), ...(opts.expect ? ["--expect", opts.expect] : [])], { env: localEnv(), echo: false, timeoutMs: 15_000 });
    return JSON.parse(result.stdout);
  };
  assert.equal((await invoke("init")).isError, false);
  return { dir, base, config, invoke, status: async () => (await invoke("status")).status };
}

test("separate runner processes preserve step order, completion, and reverse rollback", async (t) => {
  const { invoke, status } = await executor(t);
  assert.equal((await invoke("exec", { expect: "second" })).denied, true);
  assert.equal((await status()).log.length, 0);
  const id = randomUUID();
  const first = await invoke("exec", { id, expect: "first" });
  assert.equal(first.isError, false);
  assert.equal((await status()).next_execute, "second");
  assert.equal((await invoke("exec", { id, expect: "first" })).output, first.output, "same transport invocation must not repeat a write");
  assert.equal((await status()).log.length, 2);
  assert.equal((await invoke("rollback", { id })).denied, true, "invocation IDs cannot change meaning");
  assert.equal((await invoke("init")).isError, false, "reinitializing existing state preserves progress");
  assert.equal((await status()).next_execute, "second");
  await invoke("exec");
  assert.equal((await status()).phase, "COMPLETE");
  assert.equal((await invoke("exec")).denied, true);
  await invoke("verify");
  await invoke("rollback");
  await invoke("rollback");
  const end = await status();
  assert.equal(end.phase, "ROLLED_BACK");
  assert.deepEqual(end.log.filter((s) => s.kind === "rollback").map((s) => s.step), ["second", "first"]);
});

test("failed verification stops execution and permits reverse rollback across invocations", async (t) => {
  const { status, invoke } = await executor(t, "test/fixtures/plan-fail.yaml");
  await invoke("exec");
  assert.equal((await invoke("exec")).isError, true);
  assert.equal((await status()).phase, "FAILED");
  assert.equal((await invoke("exec")).denied, true);
  await invoke("rollback");
  await invoke("rollback");
  assert.equal((await status()).phase, "ROLLED_BACK");
});

test("a spawn failure before launching a command leaves earlier writes available for rollback", async (t) => {
  const temp = mkdtempSync(join(tmpdir(), "oncall-spawn-failure-"));
  t.after(() => rmSync(temp, { recursive: true, force: true }));
  const file = join(temp, "plan.json");
  writeFileSync(file, JSON.stringify({ kind: "change-request", summary: "test spawn failure", risk: "low", steps: [
    { name: "first", run: "echo changed", rollback: "echo restored" },
    { name: "missing", run: "oncall-does-not-exist" },
  ] }));
  const { invoke, status } = await executor(t, file, "echo,oncall-does-not-exist");
  await invoke("exec");
  const invocation = randomUUID();
  const failed = await invoke("exec", { id: invocation });
  assert.equal(failed.isError, true);
  assert.match(failed.output, /not started/);
  assert.equal(failed.status.phase, "FAILED");
  assert.equal(failed.status.inflight, null);
  assert.deepEqual(failed.status.available, ["rollback"]);
  assert.equal((await invoke("exec", { id: invocation })).output, failed.output);
  await invoke("rollback");
  assert.equal((await status()).phase, "ROLLED_BACK");
});

test("a transient native approval lookup between run and verify commits failure and permits rollback", async (t) => {
  const dir = mkdtempSync(join(tmpdir(), "oncall-gate-boundary-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const requestId = "00000000-0000-4000-8000-000000000003";
  const cr = {
    kind: "change-request", summary: "test approval boundary", risk: "low", steps: [{
      name: "scale", run: "kubectl scale deploy/web --replicas=0", rollback: "kubectl scale deploy/web --replicas=2", verify: "kubectl rollout status deploy/web --timeout=90s",
    }], executor: { username: "native-executor", beam: "executor", uuid: "00000000-0000-4000-8000-000000000004", owner: "operator@example.com" },
  };
  const file = join(dir, "cr.yaml");
  writeFileSync(file, serializeCR(cr));
  const request = { metadata: { name: requestId }, spec: { user: cr.executor.username, roles: ["write"], state: "APPROVED", access_expiry: new Date(Date.now() + 3600000).toISOString(), request_reason: serializeCR(cr) } };
  // Only the native provisioned files are simulated. The actual runner, gate,
  // journal and process boundaries execute unchanged, with a stub tsh.
  const preload = join(dir, "native-files.mjs");
  writeFileSync(preload, `import fs from 'node:fs'; import {syncBuiltinESMExports} from 'node:module';
const read = fs.readFileSync;
fs.readFileSync = function(path, ...options) {
  if(path === '/etc/teleport-beam/owners') return 'operator@example.com\\n';
  if(path === '/etc/teleport-beam/sshd_config') return 'AuthorizedPrincipalsCommand /usr/local/bin/beams-authorized-principals %u %i\\n';
  return read.call(this,path,...options);
}; syncBuiltinESMExports();`);
  writeFileSync(join(dir, "tsh"), `#!${process.execPath}
const fs = require('node:fs'), a = process.argv.slice(2), dir = ${JSON.stringify(dir)};
fs.appendFileSync(dir+'/calls', JSON.stringify(a)+'\\n');
const assumed = fs.existsSync(dir+'/assumed');
if(a.includes('request') && a.includes('ls')) {
  if(assumed) { console.error('ERROR: bot should not have active requests'); process.exit(1); }
  console.log(JSON.stringify([${JSON.stringify(request)}]));
} else if(a.includes('status')) {
  const count = fs.existsSync(dir+'/lookups') ? Number(fs.readFileSync(dir+'/lookups','utf8'))+1 : 1;
  fs.writeFileSync(dir+'/lookups',String(count));
  if(count === 4) { console.error('temporary transport failure'); process.exit(7); }
  console.log(JSON.stringify({active:assumed ? {active_requests:[${JSON.stringify(requestId)}],valid_until:new Date(Date.now()+3600000).toISOString()} : {}}));
} else if(a.includes('login')) fs.writeFileSync(dir+'/assumed','');
else if(a.includes('kube')) console.log('command completed');
else process.exit(99);
`, { mode: 0o755 });
  const invoke = async (op, invocation = randomUUID()) => {
    const result = await run([process.execPath, "--import", preload, "--import", "tsx", "plan-runner/runner.ts", op,
      "--cr-file", file, "--state-dir", join(dir, "state"), "--native", "--cr", requestId, "--proxy", "teleport.example.com:443",
      "--kube-cluster", "selected", "--approval-role", "write", "--audit-log", join(dir, "plan-runner.log"),
      ...(op === "init" || op === "status" ? [] : ["--invocation", invocation]),
    ], { env: { ...localEnv(), PATH: `${dir}:${process.env.PATH}`, TELEPORT_LOGIN_AGENT_DIR: "/test/native-signer" }, echo: false });
    return JSON.parse(result.stdout);
  };
  assert.equal((await invoke("init")).isError, false);
  const invocation = randomUUID();
  const failed = await invoke("exec", invocation);
  assert.equal(failed.isError, true);
  assert.match(failed.output, /Approval check failed before scale.verify/);
  assert.match(readFileSync(join(dir, "plan-runner.log"), "utf8"), /"msg":"approval check failed","cr":"[^"]+","invocation":"[^"]+","op":"execute","step":"scale","kind":"verify","error":"[^"]*temporary transport failure/);
  assert.equal(failed.status.phase, "FAILED");
  assert.equal(failed.status.inflight, null);
  assert.deepEqual(failed.status.available, ["verify", "rollback"]);
  assert.equal((await invoke("exec", invocation)).output, failed.output, "a retry retains the handled failure");
  assert.equal((await invoke("status")).status.phase, "FAILED");
  assert.equal((await invoke("rollback")).status.phase, "ROLLED_BACK");
  const calls = readFileSync(join(dir, "calls"), "utf8").trim().split("\n").map(JSON.parse);
  assert.deepEqual(calls.filter(args => args.includes("kube")).map(args => args.filter(arg => arg.startsWith("--exec-arg="))), [
    ["--exec-arg=scale", "--exec-arg=deploy/web", "--exec-arg=--replicas=0"],
    ["--exec-arg=scale", "--exec-arg=deploy/web", "--exec-arg=--replicas=2"],
  ]);
});

test("CLI native beam transport runs the durable fixture using its bound UUID", async (t) => {
  const { dir, status } = await executor(t);
  const fakeHome = join(dir, "home");
  const cache = profileStateDir("teleport.example.com:443", join(fakeHome, ".oncall"));
  mkdirSync(cache, { recursive: true });
  const uuid = "00000000-0000-4000-8000-000000000001";
  writeFileSync(join(cache, "00000000-0000-4000-8000-000000000003.json"), JSON.stringify({requestId:"00000000-0000-4000-8000-000000000003",target:"kube",beam:"test-beam",beamUuid:uuid}));
  const project = process.cwd();
  const bindingPlan = {kind:'change-request',summary:'transport binding',risk:'low',steps:[{name:'run',run:'kubectl scale deploy/web --replicas=2'}],executor:{username:'native-executor',beam:'test-beam',uuid,owner:'operator'}};
  writeFileSync(join(dir, "tsh"), `#!${process.execPath}
const { spawnSync } = require('node:child_process');
const args = process.argv.slice(2);
if(args[2] === 'status') { console.log(JSON.stringify({active:{username:'operator'}})); process.exit(0); }
if(args[2] === 'request') { console.log(JSON.stringify([{metadata:{name:'00000000-0000-4000-8000-000000000003'},spec:{user:'native-executor',request_reason:JSON.stringify(${JSON.stringify(bindingPlan)})}}])); process.exit(0); }
if(args[2] === 'beams' && args[3] === 'ls') { console.log(JSON.stringify([{id:'test-beam',uuid:${JSON.stringify(uuid)},owner:'operator'}])); process.exit(0); }
if (args[2] !== 'beams' || args[3] !== 'exec' || args[4] !== ${JSON.stringify(uuid)}) process.exit(90);
const remote = args.slice(args.indexOf('--') + 1);
if (remote[0] === 'node') { console.log(JSON.stringify({request:'00000000-0000-4000-8000-000000000003',plan:JSON.stringify(${JSON.stringify(bindingPlan)}),owners:'operator\\n',nativeOwnership:true})); process.exit(0); }
if (remote[0] !== 'bash' || remote[1] !== '/home/beams/plan-runner/invoke.sh') process.exit(91);
const result = spawnSync(process.execPath, ['--import','tsx',${JSON.stringify(join(project, "plan-runner/runner.ts"))}, ...remote.slice(2), '--insecure-cr-file', ${JSON.stringify(join(project, "test/fixtures/plan-ok.yaml"))}, '--state-dir', ${JSON.stringify(dir)}, '--allow','true,false,echo'], {encoding:'utf8'});
process.stdout.write(result.stdout || ''); process.stderr.write(result.stderr || ''); process.exit(result.status ?? 92);
`, { mode: 0o755 });
  const env = {...localEnv(), HOME:fakeHome, PATH:`${dir}:${process.env.PATH}`, CR_PROXY:"teleport.example.com:443"};
  const cli = (operation) => run([process.execPath,"--import","tsx","cli/oncall.ts",operation,"00000000-0000-4000-8000-000000000003"], {env,echo:false,timeoutMs:15000});
  const executed = await cli("run");
  assert.equal(executed.code, 0, executed.stderr);
  assert.equal((await status()).phase, "COMPLETE");
  assert.equal((await cli("rollback")).code, 0);
  assert.equal((await cli("rollback")).code, 0);
  assert.equal((await status()).phase, "ROLLED_BACK");
});

test("missing, corrupt, or differently bound state cannot silently reset the cursor", async (t) => {
  const { dir, invoke } = await executor(t);
  await invoke("exec");
  const stateFile = join(dir, "state.json");
  const snapshot = readFileSync(stateFile, "utf8");
  writeFileSync(stateFile, snapshot.replace('"binding":"', '"binding":"invalid'));
  assert.equal((await invoke("exec")).denied, true);
  writeFileSync(stateFile, "broken");
  assert.equal((await invoke("exec")).denied, true);
  rmSync(stateFile);
  assert.equal((await invoke("exec")).denied, true);
  assert.equal((await invoke("init")).denied, true, "bootstrap cannot reset a lost journal");
});

test("cross-process lock blocks concurrent writes and a killed invocation cannot replay", async (t) => {
  const temp = mkdtempSync(join(tmpdir(), "oncall-interruption-"));
  t.after(() => rmSync(temp, { recursive: true, force: true }));
  const marker = join(temp, "started");
  const script = join(temp, "slow.mjs");
  writeFileSync(script, `import fs from 'node:fs'; fs.writeFileSync(${JSON.stringify(marker)}, String(process.pid)); setTimeout(() => {}, 30000);`);
  const planFile = join(temp, "cr.yaml");
  writeFileSync(planFile, JSON.stringify({kind:"change-request",summary:"test lock",risk:"low",steps:[{name:"slow",run:process.execPath+" "+script}]}));
  const { dir, base, config, invoke, status } = await executor(t, planFile, process.execPath);
  const child = spawn(base[0], [...base.slice(1), "exec", ...config, "--invocation", randomUUID()], { env: localEnv(), stdio: "ignore" });
  t.after(() => {
    child.kill("SIGKILL");
    if (existsSync(marker)) { try { process.kill(-Number(readFileSync(marker, "utf8")), "SIGKILL"); } catch {} }
  });
  const deadline = Date.now() + 10000;
  while (!existsSync(marker) && Date.now() < deadline) await new Promise((resolve) => setTimeout(resolve, 30));
  assert.ok(existsSync(marker));
  const live = await status();
  assert.equal(live.phase, "IN_PROGRESS");
  assert.deepEqual(live.available, []);
  assert.equal(live.inflight.step, "slow");
  const concurrent = await invoke("exec");
  assert.equal(concurrent.denied, true);
  assert.match(concurrent.output, /another operation/);
  const exited = once(child, "exit");
  child.kill("SIGKILL");
  await exited;
  assert.equal((await status()).phase, "UNCERTAIN");
  assert.equal((await invoke("exec")).denied, true);
  assert.equal((await invoke("init")).denied, true, "stale locks must not be stolen");
  rmSync(join(dir, "lock"), { recursive: true }); // Even manual lock removal must not replay intent.
  const replay = await invoke("exec");
  assert.equal(replay.denied, true);
  assert.match(replay.output, /outcome uncertain/);
});

test("CLI help works without Teleport configuration; live commands explain missing setup", () => {
  const args = ["--import", "tsx", "cli/oncall.ts"];
  const help = spawnSync(process.execPath, [...args, "--help"], { env: localEnv(), encoding: "utf8" });
  assert.equal(help.status, 0, help.stderr);
  assert.match(help.stdout, /usage:/);
  assert.match(help.stdout, /open the TUI/);
  const noCommand = spawnSync(process.execPath, args, { env: localEnv(), encoding: "utf8" });
  assert.equal(noCommand.status, 0, noCommand.stderr);
  assert.match(noCommand.stdout, /usage:/);
  const live = spawnSync(process.execPath, [...args, "status", "example-request"], { env: localEnv(), encoding: "utf8" });
  assert.equal(live.status, 1);
  assert.match(live.stderr, /Missing settings: proxy/);
});

test("native login agent stays available and reviewer credentials are isolated", async () => {
  const { isolatedEnv, nativeEnv, requestEnv } = await import("../shared/native.ts");
  const keys = ["TELEPORT_LOGIN_AGENT_DIR", "TELEPORT_IDENTITY_FILE", "TELEPORT_KEY_AGENT_DIR"];
  const saved = keys.map((k) => process.env[k]);
  try {
    process.env.TELEPORT_LOGIN_AGENT_DIR = "/native/login-agent";
    process.env.TELEPORT_IDENTITY_FILE = "/legacy/identity";
    process.env.TELEPORT_KEY_AGENT_DIR = "/legacy/key-agent";
    for (const env of [nativeEnv()]) {
      assert.equal(env.TELEPORT_LOGIN_AGENT_DIR, "/native/login-agent");
      assert.equal(env.TELEPORT_IDENTITY_FILE, undefined);
      assert.equal(env.TELEPORT_KEY_AGENT_DIR, undefined);
    }
    for (const k of keys) assert.equal(isolatedEnv()[k], undefined);
    // Request lookups keep the signer only in a beam, where it is the only identity.
    const beamOwners = join(mkdtempSync(join(tmpdir(), "oncall-beam-")), "owners");
    assert.equal(requestEnv(beamOwners).TELEPORT_LOGIN_AGENT_DIR, undefined, "a laptop keeps today's isolation");
    writeFileSync(beamOwners, "operator@example.com\n");
    assert.equal(requestEnv(beamOwners).TELEPORT_LOGIN_AGENT_DIR, "/native/login-agent");
    assert.equal(requestEnv(beamOwners).TELEPORT_IDENTITY_FILE, undefined);
    rmSync(dirname(beamOwners), { recursive: true });
  } finally {
    keys.forEach((k, i) => saved[i] === undefined ? delete process.env[k] : process.env[k] = saved[i]);
  }
});

test("beam creation passes the roles and phase and never shares connected accounts", async (t) => {
  const { writeFileSync } = await import("node:fs");
  const dir = mkdtempSync(join(tmpdir(), "oncall-phase-test-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  writeFileSync(join(dir, "tsh"), `#!${process.execPath}\nconst a=process.argv.slice(2); if(a.includes('add')) { if(!a.includes('--no-share-connected-accounts')) process.exit(4); if(!a.includes('--roles') || a[a.indexOf('--roles')+1]!=='custom-read,custom-beams') process.exit(3); if(!a.includes('--phase') || a[a.indexOf('--phase')+1]!=='oncall-tools') process.exit(2); console.log(JSON.stringify({id:'test-beam',uuid:'test-uuid'})); }\n`, { mode: 0o755 });
  const result = spawnSync(process.execPath, ["--import", "tsx", "--input-type=module", "-e", 'import { createBeam } from "./cli/beamops.ts"; console.log((await createBeam()).id);'], {
    env: { ...localEnv(), PATH: `${dir}:${process.env.PATH}`, CR_PROXY: "teleport.example.com:443", CR_BEAM_PHASE: "oncall-tools", CR_BEAM_ROLES: "custom-read,custom-beams" }, encoding: "utf8",
  });
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /test-beam/);
});

for (const unset of ["CR_BEAM_ROLES", "CR_BEAM_PHASE"]) test(`beam creation refuses to start without ${unset}`, async (t) => {
  const dir = mkdtempSync(join(tmpdir(), "oncall-beam-settings-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  // Without --roles Teleport would delegate every eligible role, so no beam may start.
  writeFileSync(join(dir, "tsh"), `#!${process.execPath}\nprocess.exit(99);\n`, { mode: 0o755 });
  const env = { ...localEnv(), PATH: `${dir}:${process.env.PATH}`, CR_PROXY: "teleport.example.com:443", CR_BEAM_ROLES: "custom-read", CR_BEAM_PHASE: "oncall-tools" };
  delete env[unset];
  const result = await run([process.execPath, "--import", "tsx", "--input-type=module", "-e", 'import {createBeam} from "./cli/beamops.ts"; await createBeam();'], { env, echo: false });
  assert.equal(result.code, 1);
  assert.match(result.stderr, /Choose beam roles and the tools phase/);
});

test("approval lookup failures before a command leave the operation retryable", async (t) => {
  const dir = mkdtempSync(join(tmpdir(), "oncall-gate-retry-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const id = "00000000-0000-4000-8000-000000000003";
  const cr = { kind: "change-request", summary: "retry approval", risk: "low", steps: [
    { name: "scale", run: "kubectl scale deploy/web --replicas=0", rollback: "kubectl scale deploy/web --replicas=2" },
    { name: "check", run: "kubectl get deploy/web", verify: "kubectl rollout status deploy/web --timeout=90s" },
  ], executor: { username: "native-executor", beam: "executor", uuid: "00000000-0000-4000-8000-000000000004", owner: "operator@example.com" } };
  const file = join(dir, "cr.yaml"); writeFileSync(file, serializeCR(cr));
  const request = { metadata: { name: id }, spec: { user: cr.executor.username, roles: ["write"], state: "APPROVED", access_expiry: new Date(Date.now() + 3600000).toISOString(), request_reason: serializeCR(cr) } };
  const preload = join(dir, "native-files.mjs");
  writeFileSync(preload, `import fs from 'node:fs'; import {syncBuiltinESMExports} from 'node:module'; const read=fs.readFileSync; fs.readFileSync=function(p,...o){if(p==='/etc/teleport-beam/owners')return 'operator@example.com\\n';if(p==='/etc/teleport-beam/sshd_config')return 'AuthorizedPrincipalsCommand /usr/local/bin/beams-authorized-principals %u %i\\n';return read.call(this,p,...o)};syncBuiltinESMExports();`);
  writeFileSync(join(dir, "tsh"), `#!${process.execPath}
const fs=require('node:fs'),a=process.argv.slice(2),dir=${JSON.stringify(dir)};
const assumed=fs.existsSync(dir+'/assumed');
if(a.includes('request')&&a.includes('ls')){if(assumed){console.error('ERROR: bot should not have active requests');process.exit(1)}console.log(JSON.stringify([${JSON.stringify(request)}]));}
else if(a.includes('status')){let n=fs.existsSync(dir+'/count')?+fs.readFileSync(dir+'/count','utf8')+1:1;fs.writeFileSync(dir+'/count',String(n));if(fs.existsSync(dir+'/fail')&&n===+fs.readFileSync(dir+'/fail','utf8')){console.error('temporary failure');process.exit(7)}console.log(JSON.stringify({active:assumed?{active_requests:[${JSON.stringify(id)}],valid_until:new Date(Date.now()+3600000).toISOString()}:{}}));}
else if(a.includes('login'))fs.writeFileSync(dir+'/assumed','');
else if(a.includes('kube')){fs.appendFileSync(dir+'/commands',JSON.stringify(a)+'\\n');console.log('ok')}else process.exit(99);
`, { mode: 0o755 });
  const invoke = async op => JSON.parse((await run([process.execPath, "--import", preload, "--import", "tsx", "plan-runner/runner.ts", op,
    "--cr-file", file, "--state-dir", join(dir, "state"), "--native", "--cr", id, "--proxy", "teleport.example.com:443", "--kube-cluster", "selected", "--approval-role", "write",
    ...(op === "init" || op === "status" ? [] : ["--invocation", randomUUID()])],
    { env: { ...localEnv(), PATH: `${dir}:${process.env.PATH}`, TELEPORT_LOGIN_AGENT_DIR: "/test/native-signer" }, echo: false })).stdout);
  const failNextCommand = () => writeFileSync(join(dir, "fail"), String((existsSync(join(dir, "count")) ? Number(readFileSync(join(dir, "count"), "utf8")) : 0) + 3));
  await invoke("init");
  failNextCommand(); assert.equal((await invoke("exec")).status.phase, "IN_PROGRESS");
  assert.equal(existsSync(join(dir, "commands")), false);
  assert.equal((await invoke("exec")).status.phase, "IN_PROGRESS");
  failNextCommand(); assert.equal((await invoke("exec")).status.phase, "IN_PROGRESS");
  assert.equal((await invoke("exec")).status.phase, "COMPLETE");
  failNextCommand(); assert.equal((await invoke("verify")).status.phase, "COMPLETE");
  failNextCommand(); assert.equal((await invoke("rollback")).status.phase, "COMPLETE");
  assert.equal((await invoke("rollback")).status.phase, "ROLLED_BACK");
});

test("an error after spawn preserves uncertain intent and cannot be retried", async (t) => {
  const { dir, config, invoke, status } = await executor(t);
  const preload = join(dir, "spawn-error.mjs");
  writeFileSync(preload, `import cp from 'node:child_process'; import {syncBuiltinESMExports} from 'node:module'; import {EventEmitter} from 'node:events'; import {PassThrough} from 'node:stream';
const original=cp.spawn; cp.spawn=function(command,...args){if(command!=='echo')return original.call(this,command,...args); const child=new EventEmitter();child.stdout=new PassThrough();child.stderr=new PassThrough();process.nextTick(()=>{child.emit('spawn');child.emit('error',new Error('transport lost after launch'));});return child;};syncBuiltinESMExports();`);
  const result = await run([process.execPath, "--import", preload, "--import", "tsx", "plan-runner/runner.ts", "exec", ...config, "--invocation", randomUUID()], { env: localEnv(), echo: false });
  assert.match(JSON.parse(result.stdout).output, /transport lost after launch/);
  assert.equal((await status()).phase, "UNCERTAIN");
  const retry = await invoke("exec");
  assert.equal(retry.denied, true);
  assert.match(retry.output, /outcome uncertain/);
});
