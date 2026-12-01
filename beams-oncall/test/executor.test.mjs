import assert from "node:assert/strict";
import { spawn, spawnSync } from "node:child_process";
import { once } from "node:events";
import { mkdtempSync, rmSync, readFileSync, writeFileSync, existsSync, mkdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { randomUUID } from "node:crypto";
import { run } from "../shared/teleport.ts";
import { profileStateDir } from "../shared/settings.ts";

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

test("CLI native beam transport runs the durable fixture using its bound UUID", async (t) => {
  const { dir, status } = await executor(t);
  const fakeHome = join(dir, "home");
  const cache = profileStateDir("teleport.example.com:443", join(fakeHome, ".oncall"));
  mkdirSync(cache, { recursive: true });
  const uuid = "00000000-0000-4000-8000-000000000001";
  writeFileSync(join(cache, "native-test.json"), JSON.stringify({requestId:"native-test",target:"kube",beam:"test-beam",beamUuid:uuid}));
  const project = process.cwd();
  writeFileSync(join(dir, "tsh"), `#!${process.execPath}
const { spawnSync } = require('node:child_process');
const args = process.argv.slice(2);
if (args[2] !== 'beams' || args[3] !== 'exec' || args[4] !== ${JSON.stringify(uuid)}) process.exit(90);
const remote = args.slice(args.indexOf('--') + 1);
if (remote[0] !== 'bash' || remote[1] !== '/home/beams/plan-runner/invoke.sh') process.exit(91);
const result = spawnSync(process.execPath, ['--import','tsx',${JSON.stringify(join(project, "plan-runner/runner.ts"))}, ...remote.slice(2), '--insecure-cr-file', ${JSON.stringify(join(project, "test/fixtures/plan-ok.yaml"))}, '--state-dir', ${JSON.stringify(dir)}, '--allow','true,false,echo'], {encoding:'utf8'});
process.stdout.write(result.stdout || ''); process.stderr.write(result.stderr || ''); process.exit(result.status ?? 92);
`, { mode: 0o755 });
  const env = {...localEnv(), HOME:fakeHome, PATH:`${dir}:${process.env.PATH}`, CR_PROXY:"teleport.example.com:443"};
  const cli = (operation) => run([process.execPath,"--import","tsx","cli/oncall.ts",operation,"native-test"], {env,echo:false,timeoutMs:15000});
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
  assert.doesNotMatch(help.stdout, /kind-up/);
  const noCommand = spawnSync(process.execPath, args, { env: localEnv(), encoding: "utf8" });
  assert.equal(noCommand.status, 0, noCommand.stderr);
  assert.match(noCommand.stdout, /usage:/);
  const live = spawnSync(process.execPath, [...args, "status", "example-request"], { env: localEnv(), encoding: "utf8" });
  assert.equal(live.status, 1);
  assert.match(live.stderr, /Missing settings: proxy/);
});

test("native login agent stays available and reviewer credentials are isolated", async () => {
  const { ambientEnv } = await import("../cli/beamops.ts");
  const { isolatedEnv } = await import("../shared/native.ts");
  const keys = ["TELEPORT_LOGIN_AGENT_DIR", "TELEPORT_IDENTITY_FILE", "TELEPORT_KEY_AGENT_DIR"];
  const saved = keys.map((k) => process.env[k]);
  try {
    process.env.TELEPORT_LOGIN_AGENT_DIR = "/native/login-agent";
    process.env.TELEPORT_IDENTITY_FILE = "/legacy/identity";
    process.env.TELEPORT_KEY_AGENT_DIR = "/legacy/key-agent";
    for (const env of [ambientEnv()]) {
      assert.equal(env.TELEPORT_LOGIN_AGENT_DIR, "/native/login-agent");
      assert.equal(env.TELEPORT_IDENTITY_FILE, undefined);
      assert.equal(env.TELEPORT_KEY_AGENT_DIR, undefined);
    }
    for (const k of keys) assert.equal(isolatedEnv()[k], undefined);
  } finally {
    keys.forEach((k, i) => saved[i] === undefined ? delete process.env[k] : process.env[k] = saved[i]);
  }
});

test("Phase selection is passed to beam creation", async (t) => {
  const { writeFileSync } = await import("node:fs");
  const dir = mkdtempSync(join(tmpdir(), "oncall-phase-test-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  writeFileSync(join(dir, "tsh"), `#!${process.execPath}\nconst a=process.argv.slice(2); if(a.includes('add')) { if(!a.includes('--roles') || a[a.indexOf('--roles')+1]!=='custom-read,custom-beams') process.exit(3); if(!a.includes('--phase') || a[a.indexOf('--phase')+1]!=='oncall-tools') process.exit(2); console.log(JSON.stringify({id:'test-beam',uuid:'test-uuid'})); }\n`, { mode: 0o755 });
  const result = spawnSync(process.execPath, ["--import", "tsx", "--input-type=module", "-e", 'import { createBeam } from "./cli/beamops.ts"; console.log((await createBeam()).id);'], {
    env: { ...localEnv(), PATH: `${dir}:${process.env.PATH}`, CR_PROXY: "teleport.example.com:443", CR_BEAM_PHASE: "oncall-tools", CR_BEAM_ROLES: "custom-read,custom-beams" }, encoding: "utf8",
  });
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /test-beam/);
});

test("unset beam roles use native delegation defaults without injecting project roles", async (t) => {
  const dir = mkdtempSync(join(tmpdir(), "oncall-delegation-defaults-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  writeFileSync(join(dir, "tsh"), `#!${process.execPath}\nconst a=process.argv.slice(2); if(a.includes('--roles')) process.exit(99); if(a.includes('add')) console.log(JSON.stringify({id:'test-beam',uuid:'test-uuid'}));\n`, { mode: 0o755 });
  const env = { ...localEnv(), PATH: `${dir}:${process.env.PATH}`, CR_PROXY: "teleport.example.com:443" };
  delete env.CR_BEAM_ROLES;
  const result = await run([process.execPath, "--import", "tsx", "--input-type=module", "-e", 'import {createBeam} from "./cli/beamops.ts"; await createBeam();'], { env, echo: false });
  assert.equal(result.code, 0, result.stderr);
});
