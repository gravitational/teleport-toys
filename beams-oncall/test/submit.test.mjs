import assert from "node:assert/strict";
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, readdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";
import { parse } from "shell-quote";
import { run } from "../shared/teleport.ts";
import { parseCR } from "../shared/cr.ts";
import { profileStateDir } from "../shared/settings.ts";

function fixture(t) {
  const dir = mkdtempSync(join(tmpdir(), "oncall-submit-test-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const home = join(dir, "home");
  mkdirSync(home);
  const env = { ...process.env, HOME: home, PATH: `${dir}:${process.env.PATH}`, ONCALLRC: "/nonexistent-oncall-config", CR_PROXY: "teleport.example.com:443", CR_APPROVAL_ROLE: "custom-write-role" };
  delete env.CR_KUBE_CLUSTER;
  return { dir, home, env, calls: () => readFileSync(join(dir, "calls"), "utf8").trim().split("\n").map(JSON.parse) };
}

test("parent submission needs no default cluster and delegates deployment to the investigator", async (t) => {
  const f = fixture(t);
  const binding = { requestId: "00000000-0000-4000-8000-000000000003", target: "kube", beam: "executor-beam", beamUuid: "00000000-0000-4000-8000-000000000004" };
  writeFileSync(join(f.dir, "tsh"), `#!${process.execPath}
const fs = require('node:fs'), a = process.argv.slice(2);
fs.appendFileSync(${JSON.stringify(join(f.dir, "calls"))}, JSON.stringify(a)+'\\n');
if(a[2]==='status') console.log(JSON.stringify({active:{username:'operator@example.com'}}));
else if(a[3]==='exec' && a.includes('status')) console.log(JSON.stringify({active:{username:'native-investigator',roles:['tenant-read']}}));
else if(a[3]==='exec' && a.includes('bash')) console.log(JSON.stringify(${JSON.stringify(binding)}));
else if(a[3]!=='exec' && a[3]!=='scp') process.exit(99);
`, { mode: 0o755 });
  const result = await run([process.execPath, "--import", "tsx", "cli/oncall.ts", "submit", "examples/change-request.yaml", "--parent", "investigator-beam"], { env: f.env, echo: false });
  assert.equal(result.code, 0, result.stderr);
  assert.match(result.stdout, new RegExp(binding.requestId));
  const submitted = f.calls().find((argv) => argv.includes("bash"));
  const remote = parse(submitted.slice(submitted.indexOf("--") + 1).join(" "));
  assert.deepEqual(remote.slice(0, 2), ["bash", "/home/beams/investigate/submit-cr.sh"]);
  assert.deepEqual(remote.slice(3), ["investigator-beam", "operator@example.com", "custom-write-role"], "cluster comes from the deployed investigator, not laptop defaults");
  assert.equal(f.calls().some((argv) => argv.includes("add")), false);
  const json = await run([process.execPath, "--import", "tsx", "cli/oncall.ts", "submit", "examples/change-request.yaml", "--parent", "investigator-beam", "--json"], { env: f.env, echo: false });
  assert.equal(json.code, 0, json.stderr);
  assert.deepEqual(JSON.parse(json.stdout.trim().split("\n").at(-1)), { requestId: binding.requestId, executor: binding.beamUuid });
});

test("deployed submission uses its recorded cluster despite a conflicting ambient default", async (t) => {
  const f = fixture(t);
  const parentUuid = "00000000-0000-4000-8000-000000000002";
  const executorUuid = "00000000-0000-4000-8000-000000000004";
  const requestId = "00000000-0000-4000-8000-000000000003";
  const project = join(f.dir, "project");
  mkdirSync(project);
  writeFileSync(join(project, "self.json"), JSON.stringify({ alias: "investigator-beam", uuid: parentUuid, owner: "operator@example.com", kubeCluster: "investigated-cluster", approvalRole: "custom-write-role", proxy: "teleport.example.com:443", beamRoles: "tenant-read", phase: "tenant-tools" }));
  for (const file of ["dist/plan-runner.mjs", "plan-runner/bootstrap.sh", "plan-runner/invoke.sh"]) {
    mkdirSync(dirname(join(project, file)), { recursive: true });
    writeFileSync(join(project, file), "fixture\n");
  }
  writeFileSync(join(f.dir, "tsh"), `#!${process.execPath}
const fs = require('node:fs'), a = process.argv.slice(2);
fs.appendFileSync(${JSON.stringify(join(f.dir, "calls"))}, JSON.stringify(a)+'\\n');
if(a[2]==='status') console.log(JSON.stringify({active:{username:'native-investigator'}}));
else if(a[3]==='add') console.log(JSON.stringify({id:'executor-beam',uuid:${JSON.stringify(executorUuid)}}));
else if(a[3]==='exec') {
 const cmd=a.slice(a.indexOf('--')+1);
 if(cmd[0]==='tsh') console.log(JSON.stringify({active:{username:'native-executor',roles:['tenant-read']}}));
 else if(cmd[0]==='cat') console.log(cmd[1]==='/etc/teleport-beam/owners' ? 'operator@example.com\\nnative-investigator' : ${JSON.stringify(requestId)});
 else if(!['true','tar','rm','bash'].includes(cmd[0])) process.exit(98);
}
else if(a[3]!=='scp') process.exit(99);
`, { mode: 0o755 });
  const result = await run([process.execPath, "--import", "tsx", "cli/submit-beam.ts", "examples/change-request.yaml", parentUuid, "operator@example.com"], {
    env: { ...f.env, ONCALL_PROJECT_DIR: project, ONCALL_PACKAGED: "1", CR_KUBE_CLUSTER: "wrong-default-cluster", TELEPORT_LOGIN_AGENT_DIR: "/test/native-signer" }, echo: false,
  });
  assert.equal(result.code, 0, result.stderr);
  assert.equal(JSON.parse(result.stdout).requestId, requestId);
  const add = f.calls().find((argv) => argv[3] === "add");
  assert.deepEqual(add.slice(add.indexOf("--roles")), ["--roles", "tenant-read", "--phase", "tenant-tools"], "the executor gets the investigator's recorded roles and phase");
  assert.ok(add.includes("--no-share-connected-accounts"));
  const boot = f.calls().find((argv) => argv.includes("/home/beams/plan-runner/bootstrap.sh"));
  assert.equal(boot[boot.indexOf("/home/beams/plan-runner/bootstrap.sh") + 2], "investigated-cluster");
  const stateDir = profileStateDir("teleport.example.com:443", join(f.home, ".oncall"));
  const planFile = readdirSync(stateDir).find((name) => name.startsWith("cr-") && name.endsWith(".yaml"));
  const plan = parseCR(readFileSync(join(stateDir, planFile), "utf8"));
  assert.equal(plan.executor.parent, "investigator-beam");
  assert.equal(plan.executor.caller, "native-investigator");
  assert.equal(plan.executor.owner, "operator@example.com");
  assert.deepEqual(plan.executor.owners, ["native-investigator", "operator@example.com"], "the reviewed plan names every SSH owner, sorted");
});

test("submission rejects a write role inherited as standing access before deploying", async (t) => {
  const f = fixture(t);
  writeFileSync(join(f.dir, "tsh"), `#!${process.execPath}
const fs = require('node:fs'), a = process.argv.slice(2);
fs.appendFileSync(${JSON.stringify(join(f.dir, "calls"))}, JSON.stringify(a)+'\\n');
if(a[2]==='status') console.log(JSON.stringify({active:{username:'operator@example.com'}}));
else if(a[3]==='exec' && a.includes('status')) console.log(JSON.stringify({active:{username:'investigator',roles:['custom-write-role']}}));
else process.exit(99);
`, { mode: 0o755 });
  const result = await run([process.execPath, "--import", "tsx", "cli/oncall.ts", "submit", "examples/change-request.yaml", "--parent", "investigator-beam"], { env: f.env, echo: false });
  assert.notEqual(result.code, 0);
  assert.match(result.stderr, /already a standing role/);
  assert.equal(f.calls().some(args => args.includes('scp') || args.includes('add')), false);
});

test("parent submission rejects an invalid request ID before writing any cache file", async (t) => {
  const f = fixture(t);
  writeFileSync(join(f.dir, "tsh"), `#!${process.execPath}
const a = process.argv.slice(2);
if(a[2] === 'status') console.log(JSON.stringify({active:{username:'operator@example.com'}}));
else if(a[3] === 'exec' && a.includes('status')) console.log(JSON.stringify({active:{username:'native-investigator',roles:['read']}}));
else if(a[3] === 'exec' && a.includes('bash')) console.log(JSON.stringify({requestId:'../../../.claude/settings',target:'kube',beam:'executor',beamUuid:'00000000-0000-4000-8000-000000000004'}));
else if(!['exec','scp'].includes(a[3])) process.exit(99);
`, { mode: 0o755 });
  const result = await run([process.execPath, "--import", "tsx", "cli/oncall.ts", "submit", "examples/change-request.yaml", "--parent", "investigator-beam"], { env: f.env, echo: false });
  assert.equal(result.code, 1);
  assert.match(result.stderr, /Invalid UUID/);
  assert.deepEqual(readdirSync(f.home), [], "untrusted identifiers cannot escape or even initialize the cache");
});

/** Run the investigator's submit entry point; `exec` handles every beam command except tsh status. */
async function deployedSubmit(t, exec) {
  const f = fixture(t);
  const project = join(f.dir, "project");
  mkdirSync(project);
  writeFileSync(join(project, "self.json"), JSON.stringify({ alias: "investigator-beam", uuid: "00000000-0000-4000-8000-000000000002", owner: "operator@example.com", kubeCluster: "investigated-cluster", approvalRole: "custom-write-role", proxy: "teleport.example.com:443", beamRoles: "tenant-read", phase: "tenant-tools" }));
  for (const file of ["dist/plan-runner.mjs", "plan-runner/bootstrap.sh", "plan-runner/invoke.sh"]) {
    mkdirSync(dirname(join(project, file)), { recursive: true });
    writeFileSync(join(project, file), "fixture\n");
  }
  writeFileSync(join(f.dir, "tsh"), `#!${process.execPath}
const fs = require('node:fs'), a = process.argv.slice(2);
fs.appendFileSync(${JSON.stringify(join(f.dir, "calls"))}, JSON.stringify(a)+'\\n');
if(a[2]==='status') console.log(JSON.stringify({active:{username:'native-investigator'}}));
else if(a[3]==='add') console.log(JSON.stringify({id:'executor-beam',uuid:'00000000-0000-4000-8000-000000000004'}));
else if(a[3]==='exec') {
 const cmd=a.slice(a.indexOf('--')+1), owners=cmd.join(' ')==='cat /etc/teleport-beam/owners';
 if(cmd[0]==='tsh') console.log(JSON.stringify({active:{username:'native-executor',roles:['tenant-read']}}));
 else { ${exec} }
}
else if(!['scp','rm'].includes(a[3])) process.exit(99);
`, { mode: 0o755 });
  const result = await run([process.execPath, "--import", "tsx", "cli/submit-beam.ts", "examples/change-request.yaml", "investigator-beam", "operator@example.com"], {
    env: { ...f.env, ONCALL_PROJECT_DIR: project, ONCALL_PACKAGED: "1", TELEPORT_LOGIN_AGENT_DIR: "/test/native-signer" }, echo: false,
  });
  return { ...f, result };
}

for (const [owners, refusal] of [["console.log('')", /lists no SSH owners/], ["{ console.error('cat: Permission denied'); process.exit(1); }", /Permission denied/]]) {
  test(`submission removes an executor whose owners file is ${refusal.source.includes("no") ? "empty" : "unreadable"}`, async (t) => {
    const f = await deployedSubmit(t, `if(owners) ${owners}
 else if(cmd[0]==='cat') { console.error('No such file'); process.exit(1); }
 else if(!['true','tar','rm','bash'].includes(cmd[0])) process.exit(98);`);
    assert.equal(f.result.code, 1);
    assert.match(f.result.stderr, refusal);
    assert.equal(f.result.stdout.trim(), "", "nothing was filed, so there is no executor to report");
    assert.deepEqual(f.calls().filter((argv) => argv[3] === "rm").map((argv) => argv[4]), ["00000000-0000-4000-8000-000000000004"]);
    assert.equal(f.calls().some((argv) => argv.includes("/home/beams/plan-runner/bootstrap.sh")), false, "no request is filed");
  });
}

test("a submission that fails after filing its request reports the executor", async (t) => {
  const requestId = "00000000-0000-4000-8000-000000000003";
  const f = await deployedSubmit(t, `if(owners) console.log('operator@example.com\\\\nnative-investigator');
 else if(cmd[0]==='cat') console.log('${requestId}');
 else if(cmd[0]==='bash') { console.error('plan-runner init failed'); process.exit(1); }
 else if(!['true','tar','rm'].includes(cmd[0])) process.exit(98);`);
  assert.equal(f.result.code, 1);
  assert.match(f.result.stderr, /plan-runner init failed/);
  const filed = JSON.parse(f.result.stdout.trim().split("\n").at(-1));
  assert.deepEqual([filed.requestId, filed.beamUuid, filed.phase], [requestId, "00000000-0000-4000-8000-000000000004", "BOOTSTRAP_FAILED"]);
  assert.equal(f.calls().some((argv) => argv[3] === "rm"), false, "the executor stays for teardown");

  // The thread's side passes it on as the submit JSON line, and prints none when nothing was filed.
  const g = fixture(t);
  writeFileSync(join(g.dir, "tsh"), `#!${process.execPath}
const a = process.argv.slice(2);
if(a[2]==='status') console.log(JSON.stringify({active:{username:'operator@example.com'}}));
else if(a[3]==='exec' && a.includes('status')) console.log(JSON.stringify({active:{username:'native-investigator',roles:['tenant-read']}}));
else if(a[3]==='exec' && a.includes('bash')) { if(process.env.FILED) console.log(process.env.FILED); console.error('plan-runner init failed'); process.exit(1); }
else if(!['exec','scp'].includes(a[3])) process.exit(99);
`, { mode: 0o755 });
  const submit = (env) => run([process.execPath, "--import", "tsx", "cli/oncall.ts", "submit", "examples/change-request.yaml", "--parent", "investigator-beam", "--json"], { env: { ...g.env, ...env }, echo: false });
  const reported = await submit({ FILED: f.result.stdout.trim() });
  assert.equal(reported.code, 1);
  const line = JSON.parse(reported.stdout.trim().split("\n").at(-1));
  assert.deepEqual({ ...line, error: undefined }, { requestId, executor: "00000000-0000-4000-8000-000000000004", error: undefined });
  assert.match(line.error, /plan-runner init failed/);
  assert.ok(readdirSync(profileStateDir("teleport.example.com:443", join(g.home, ".oncall"))).includes(`${requestId}.json`), "teardown can find the executor from this side");
  const unfiled = await submit({});
  assert.equal(unfiled.code, 1);
  assert.equal(unfiled.stdout.trim(), "");
});

test("an executor whose bootstrap returns no valid request id is removed and not reported", async (t) => {
  const f = await deployedSubmit(t, `if(owners) console.log('operator@example.com\\\\nnative-investigator');
 else if(cmd[0]==='cat') console.log('not-a-uuid');
 else if(!['true','tar','rm','bash'].includes(cmd[0])) process.exit(98);`);
  assert.equal(f.result.code, 1);
  assert.match(f.result.stderr, /did not return an Access Request id/);
  assert.equal(f.result.stdout.trim(), "", "a bad id is never reported as a filed request");
  assert.deepEqual(f.calls().filter((argv) => argv[3] === "rm").map((argv) => argv[4]), ["00000000-0000-4000-8000-000000000004"]);
});
