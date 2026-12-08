import assert from "node:assert/strict";
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { ApprovalGate } from "../plan-runner/approval.ts";
import { execCommand } from "../plan-runner/exec.ts";
import { serializeCR } from "../shared/cr.ts";

const plan = {
  kind: "change-request",
  summary: "scale workload",
  risk: "low",
  steps: [{ name: "scale", run: "kubectl -n workload scale deploy/api --replicas=2" }],
  executor: {
    username: "bot-beam-executor",
    beam: "executor",
    uuid: "00000000-0000-4000-8000-000000000001",
    owner: "human@example.com",
    caller: "bot-beam-investigator",
    parent: "investigator",
  },
};

function nativeFixture(t) {
  const dir = mkdtempSync(join(tmpdir(), "oncall-native-"));
  const keys = ["PATH", "ONCALL_TEST_NATIVE", "TELEPORT_LOGIN_AGENT_DIR", "TELEPORT_IDENTITY_FILE"];
  const previousEnv = new Map(keys.map((key) => [key, process.env[key]]));
  t.after(() => {
    for (const [key, value] of previousEnv) {
      if (value === undefined) delete process.env[key];
      else process.env[key] = value;
    }
    rmSync(dir, { recursive: true, force: true });
  });
  Object.assign(process.env, {
    PATH: `${dir}:${process.env.PATH}`,
    ONCALL_TEST_NATIVE: dir,
    TELEPORT_LOGIN_AGENT_DIR: "/native/signer",
    TELEPORT_IDENTITY_FILE: "/stale/identity",
  });

  const planFile = join(dir, "cr.yaml");
  writeFileSync(planFile, serializeCR(plan));
  const request = {
    metadata: {
      name: "request-id",
      expires: new Date(Date.now() + 3_600_000).toISOString(),
    },
    spec: {
      user: plan.executor.username,
      roles: ["oncall-change"],
      state: "PENDING",
      request_reason: serializeCR(plan),
      access_expiry: new Date(Date.now() + 1_800_000).toISOString(),
    },
  };
  const saveRequest = () => writeFileSync(join(dir, "requests.json"), JSON.stringify([request]));
  saveRequest();

  writeFileSync(join(dir, "tsh"), `#!${process.execPath}
const fs = require('node:fs');
const path = require('node:path');
const dir = process.env.ONCALL_TEST_NATIVE;
const args = process.argv.slice(2);
if (process.env.TELEPORT_LOGIN_AGENT_DIR !== '/native/signer' || process.env.TELEPORT_IDENTITY_FILE) {
  process.exit(90);
}
fs.appendFileSync(path.join(dir, 'calls'), JSON.stringify(args) + '\\n');
const active = fs.existsSync(path.join(dir, 'active')) ? JSON.parse(fs.readFileSync(path.join(dir, 'active'), 'utf8')) : undefined;
if (args.includes('ls')) {
  // Like Teleport: a bot that has assumed a request may not look requests up.
  if (active) { console.error('ERROR: bot should not have active requests'); process.exit(1); }
  console.log(fs.readFileSync(path.join(dir, 'requests.json'), 'utf8'));
} else if (args.includes('status')) {
  console.log(JSON.stringify({ active: active ?? { valid_until: new Date(Date.now() + 3_600_000).toISOString() } }));
} else if (args.includes('login')) {
  if (!args.includes('--request-id=request-id')) process.exit(91);
  fs.writeFileSync(path.join(dir, 'active'), JSON.stringify({ active_requests: ['request-id'], valid_until: new Date(Date.now() + 1_800_000).toISOString() }));
} else if (args.includes('kube')) {
  console.log(JSON.stringify({ args, stdin: fs.readFileSync(0, 'utf8') }));
} else {
  process.exit(92);
}
`, { mode: 0o755 });

  const createGate = () => new ApprovalGate({
    requestId: "request-id",
    crFile: planFile,
    proxy: "teleport.example.com:443",
    approvalRole: "oncall-change",
    allowedExecutables: ["kubectl"],
  });
  const readCalls = () => {
    try {
      return readFileSync(join(dir, "calls"), "utf8").trim().split("\n").map(JSON.parse);
    } catch {
      return [];
    }
  };
  const callsFor = (command) => readCalls().filter((args) => args.includes(command));
  return { dir, request, saveRequest, createGate, readCalls, callsFor };
}

test("native requests fail closed until approval and assume exactly their own grant", async (t) => {
  const fixture = nativeFixture(t);
  const gate = fixture.createGate();
  await assert.rejects(gate.require(), /PENDING/);
  fixture.request.spec.state = "DENIED";
  fixture.saveRequest();
  await assert.rejects(gate.require(), /DENIED/);
  assert.equal(fixture.callsFor("login").length, 0);

  fixture.request.spec.state = "APPROVED";
  fixture.saveRequest();
  await gate.require();
  assert.equal(fixture.callsFor("login").length, 1);
  await gate.require();
  assert.equal((await gate.status()).approved, true, "the assumed grant is read from the certificate");
  assert.equal(fixture.callsFor("login").length, 1, "reuse the active native grant");
  assert.equal(fixture.callsFor("ls").length, 3, "no request lookups once the request is assumed");
  assert.ok(fixture.callsFor("ls").every((args) => args.includes("--my-requests")));

  writeFileSync(join(fixture.dir, "active"), JSON.stringify({ active_requests: ["request-id"], valid_until: new Date(Date.now() - 1).toISOString() }));
  await assert.rejects(gate.require(), /assumed access expired/);
  writeFileSync(join(fixture.dir, "active"), JSON.stringify({ active_requests: ["other-request"], valid_until: new Date(Date.now() + 60_000).toISOString() }));
  await assert.rejects(gate.require(), /holds another access request \(other-request\)/);
  writeFileSync(join(fixture.dir, "active"), JSON.stringify({ active_requests: ["other-request", "request-id"], valid_until: new Date(Date.now() + 60_000).toISOString() }));
  await assert.rejects(gate.require(), /holds another access request \(other-request, request-id\)/, "another request's roles would apply to plan commands");
  assert.equal(fixture.callsFor("login").length, 1);
});

test("native approval rejects expiry, invalid expiry, requester, role, steps and caller substitution", async (t) => {
  const fixture = nativeFixture(t);
  fixture.request.spec.state = "APPROVED";
  const originalRequest = structuredClone(fixture.request);
  const substitutions = [
    [/expired/, (request) => {
      request.spec.access_expiry = new Date(Date.now() - 1).toISOString();
    }],
    [/expired/, (request) => {
      request.spec.access_expiry = "invalid";
    }],
    [/another identity/, (request) => {
      request.spec.user = "another-beam";
    }],
    [/does not request role/, (request) => {
      request.spec.roles = ["oncall-change", "editor"];
    }],
    [/differs from the immutable/, (request) => {
      request.spec.request_reason = serializeCR({
        ...plan,
        steps: [{ name: "scale", run: "kubectl delete namespace production" }],
      });
    }],
    [/differs from the immutable/, (request) => {
      request.spec.request_reason = serializeCR({
        ...plan,
        executor: { ...plan.executor, caller: "bot-oncall-bot" },
      });
    }],
    [/differs from the immutable/, (request) => {
      // Slack shows these comment lines; they must match the plan, not only parse to it.
      request.spec.request_reason = request.spec.request_reason.replace("# step 1/1: kubectl", "# step 1/1: kubectl --dry-run=client");
    }],
  ];
  for (const [name, substitute] of substitutions) {
    Object.assign(fixture.request, structuredClone(originalRequest));
    substitute(fixture.request);
    fixture.saveRequest();
    await assert.rejects(fixture.createGate().require(), name);
  }
  assert.equal(fixture.callsFor("login").length, 0);
});

test("native Kubernetes execution uses tsh proxy, keeps argv and stdin, and rejects credential overrides", async (t) => {
  nativeFixture(t);
  const config = {
    native: true,
    kubeCluster: "local-kind",
    proxy: "teleport.example.com:443",
    allowedExecutables: ["kubectl"],
  };
  const result = await execCommand("kubectl -n workload apply -f /dev/stdin", config, "apiVersion: v1\n");
  assert.equal(result.code, 0, result.stderr);
  const observed = JSON.parse(result.stdout);
  assert.equal(observed.stdin, "apiVersion: v1\n");
  assert.deepEqual(observed.args, [
    "--proxy", "teleport.example.com:443", "proxy", "kube", "local-kind",
    "--exec-cmd=kubectl", "--exec-arg=-n", "--exec-arg=workload", "--exec-arg=apply",
    "--exec-arg=-f", "--exec-arg=/dev/stdin",
  ]);
  await assert.rejects(
    execCommand("kubectl --kubeconfig=/tmp/admin scale deploy/api --replicas=2", config),
    /overrides/,
  );
  for (const flags of ["-s URL", "-Rs URL", "-As URL", "-fs URL", "-ps URL", "--as_group=system:masters", "--client_certificate=/tmp/cert"]) {
    await assert.rejects(execCommand(`kubectl get pods ${flags}`, config), /overrides|combined/, flags);
  }
  await assert.rejects(execCommand("node -e 'process.exit(0)'", config), /executable node is not allowed/);
});

test("beam SSH transport preserves scripts and literal arguments through the remote shell", async (t) => {
  const { beamExecOk } = await import("../cli/beamops.ts");
  const fixture = nativeFixture(t);
  const previousProxy = process.env.CR_PROXY;
  process.env.CR_PROXY = "teleport.example.com:443";
  t.after(() => {
    if (previousProxy === undefined) delete process.env.CR_PROXY;
    else process.env.CR_PROXY = previousProxy;
  });
  // Model tsh's actual SSH behavior: join argv and send it to the remote shell.
  writeFileSync(join(fixture.dir, "tsh"), `#!${process.execPath}
const { spawnSync } = require('node:child_process');
const args = process.argv.slice(2);
const result = spawnSync('/bin/sh', ['-c', args.slice(args.indexOf('--') + 1).join(' ')], {encoding:'utf8'});
process.stdout.write(result.stdout || ''); process.stderr.write(result.stderr || ''); process.exit(result.status ?? 99);
`, { mode: 0o755 });
  const marker = join(fixture.dir, "must-not-run");
  const literals = ["", "two words", "a'b\"c", "line\nbreak", "--format=json", "user@example.com", "!", "value != 'quoted'", `$(touch ${marker})`, `; touch ${marker}`, "*", "\\"];
  const script = "if (process.argv[1] !== '') throw new Error('empty argument lost'); process.stdout.write(JSON.stringify(process.argv.slice(1)));";
  const output = await beamExecOk("test-beam", [process.execPath, "-e", script, "--", ...literals], { echo: false });
  assert.deepEqual(JSON.parse(output), literals);
  assert.equal(existsSync(marker), false);
});

test("native SSH owners must match the exact human and delegated investigator", async () => {
  const { verifyNativeOwners } = await import("../plan-runner/native-access.ts");
  const owners = [plan.executor.owner, plan.executor.caller].join("\n") + "\n";
  assert.doesNotThrow(() => verifyNativeOwners(plan.executor, owners));
  for (const invalid of ["", `${plan.executor.owner}\n`, `${owners}unrelated@example.com\n`, `${owners}${plan.executor.caller}\n`]) {
    assert.throws(() => verifyNativeOwners(plan.executor, invalid), /owners \[.*\] do not match the reviewed binding/);
  }
  assert.throws(() => verifyNativeOwners(plan.executor, `${owners}unrelated@example.com\n`),
    { message: "native SSH owners [bot-beam-investigator, human@example.com, unrelated@example.com] do not match the reviewed binding [bot-beam-investigator, human@example.com]" },
    "the refusal shows both lists");
  const recorded = { ...plan.executor, owners: ["bot-beam-investigator", "bot-beam-thread", "human@example.com"] };
  assert.doesNotThrow(() => verifyNativeOwners(recorded, "human@example.com\nbot-beam-thread\nbot-beam-investigator\n"));
  assert.throws(() => verifyNativeOwners(recorded, owners), /do not match/, "a recorded list replaces the owner and investigator pair");
  const direct = { ...plan.executor, caller: undefined, parent: undefined };
  assert.doesNotThrow(() => verifyNativeOwners(direct, `${direct.owner}\n`));
  assert.throws(() => verifyNativeOwners(direct, owners), /owners \[.*\] do not match the reviewed binding/);
});

test("execution timeout stops the proxy command and its child process", async (t) => {
  const dir = mkdtempSync(join(tmpdir(), "oncall-timeout-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const marker = join(dir, "should-not-run");
  const childScript = join(dir, "child.mjs");
  const parentScript = join(dir, "parent.mjs");
  writeFileSync(childScript, `
import fs from 'node:fs';
setTimeout(() => fs.writeFileSync(${JSON.stringify(marker)}, 'unexpected'), 500);
`);
  writeFileSync(parentScript, `
import { spawn } from 'node:child_process';
spawn(process.execPath, [${JSON.stringify(childScript)}], { stdio: 'inherit' });
setTimeout(() => {}, 10000);
`);
  const result = await execCommand(`${process.execPath} ${parentScript}`, {
    allowedExecutables: [process.execPath],
    timeoutMs: 150,
  });
  assert.notEqual(result.code, 0);
  await new Promise((resolve) => setTimeout(resolve, 650));
  assert.equal(existsSync(marker), false, "kubectl/proxy children must stop with their parent");
});

test("teardown retries native deletion conflicts and only targets the selected beam UUID", async (t) => {
  const { removeBeam } = await import("../cli/beamops.ts");
  const fixture = nativeFixture(t);
  const previousProxy = process.env.CR_PROXY;
  process.env.CR_PROXY = "teleport.example.com:443";
  t.after(() => {
    if (previousProxy === undefined) delete process.env.CR_PROXY;
    else process.env.CR_PROXY = previousProxy;
  });
  const beamId = "00000000-0000-4000-8000-000000000001";
  const expectedArgs = ["--proxy", "teleport.example.com:443", "beams", "rm", beamId];
  writeFileSync(join(fixture.dir, "tsh"), `#!${process.execPath}
const fs = require('node:fs');
const path = require('node:path');
const args = process.argv.slice(2);
const callsFile = path.join(process.env.ONCALL_TEST_NATIVE, 'calls');
const expectedArgs = ${JSON.stringify(expectedArgs)};
if (args.length !== expectedArgs.length || args.some((arg, index) => arg !== expectedArgs[index])) {
  process.exit(99);
}
const retrying = fs.existsSync(callsFile);
fs.appendFileSync(callsFile, JSON.stringify(args) + '\\n');
if (!retrying) {
  process.stderr.write('condition failed, concurrently modified');
  process.exit(1);
}
`, { mode: 0o755 });
  await removeBeam(beamId);
  assert.equal(fixture.readCalls().length, 2);
  assert.ok(fixture.readCalls().every((args) => args.at(-1) === beamId && args.includes("rm")));
});

test("teardown treats a beam that no longer exists as removed", async (t) => {
  const { removeBeam } = await import("../cli/beamops.ts");
  const fixture = nativeFixture(t);
  const beamId = "00000000-0000-4000-8000-000000000002";
  // tsh 18.11 wording, seen live on 2026-12-07.
  writeFileSync(join(fixture.dir, "tsh"), `#!${process.execPath}
require('node:fs').appendFileSync(require('node:path').join(process.env.ONCALL_TEST_NATIVE, 'calls'), JSON.stringify(process.argv.slice(2)) + '\\n');
process.stderr.write('ERROR: "beam" "${beamId}" does not exist');
process.exit(1);
`, { mode: 0o755 });
  await removeBeam(beamId);
  assert.equal(fixture.readCalls().length, 1);
});
