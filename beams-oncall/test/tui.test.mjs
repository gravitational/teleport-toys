import assert from "node:assert/strict";
import { once } from "node:events";
import { existsSync, mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { spawn } from "node:child_process";
import test from "node:test";
import { stripTerminalSequences, visibleWidth } from "@earendil-works/pi-tui";
import { parseAlerts, fetchAlerts } from "../shared/alerts.ts";
import { loadConfig, saveConfig } from "../cli/config.ts";
import { executionActions, investigationCluster, submittedDraftRequests } from "../cli/tui.ts";
import { renderFrame } from "../cli/tui-view.ts";
import { serializeCR } from "../shared/cr.ts";
import { profileStateDir } from "../shared/settings.ts";

const alert = { labels: { alertname: "PodCrash", namespace: "workload", cluster: "registered" }, annotations: { summary: "A workload is unhealthy" } };
const proxy = "teleport.example.com:443";

function fixture(t) {
  const dir = mkdtempSync(join(tmpdir(), "oncall-tui-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  return dir;
}

test("alert sources accept single alerts, API arrays, and webhook envelopes, and reject malformed inputs", () => {
  for (const input of [alert, [alert], { alerts: [alert] }]) assert.deepEqual(parseAlerts(input), [alert]);
  assert.deepEqual(parseAlerts([]), []);
  assert.throws(() => parseAlerts({ labels: {} }), /alertname/);
});

test("live TUI alerts use the configured service and native Teleport Kubernetes proxy", async (t) => {
  const dir = fixture(t);
  writeFileSync(join(dir, "tsh"), `#!${process.execPath}
import {writeFileSync} from 'node:fs';
writeFileSync(${JSON.stringify(join(dir, "argv.json"))}, JSON.stringify(process.argv.slice(2)));
console.log(JSON.stringify([${JSON.stringify({ ...alert, labels: { alertname: "PodCrash" } })}]));
`, { mode: 0o755 });
  const previous = process.env.PATH;
  t.after(() => { process.env.PATH = previous; });
  process.env.PATH = `${dir}:${previous}`;
  const result = await fetchAlerts({ proxy, cluster: "chosen-cluster", service: "custom-namespace/custom-alerts:9093" });
  assert.equal(result[0].labels.cluster, "chosen-cluster");
  assert.equal(result[0].sourceCluster, "chosen-cluster");
  assert.deepEqual(JSON.parse(readFileSync(join(dir, "argv.json"), "utf8")), [
    "--proxy", proxy, "proxy", "kube", "chosen-cluster", "--exec-cmd=kubectl", "--exec-arg=get", "--exec-arg=--raw",
    "--exec-arg=/api/v1/namespaces/custom-namespace/services/custom-alerts:9093/proxy/api/v2/alerts?active=true&silenced=false&inhibited=false",
  ]);
});

test("live alert investigations use their selected Teleport cluster rather than a mismatched alert label", () => {
  const live = { ...alert, labels: { ...alert.labels, cluster: 'external-name' }, sourceCluster: 'teleport-registered' };
  assert.equal(investigationCluster(live, undefined, 'different-default'), 'teleport-registered');
  assert.equal(investigationCluster(live, 'explicit', 'different-default'), 'explicit');
  assert.equal(investigationCluster(alert, undefined, 'different-default'), 'registered');
  assert.equal(investigationCluster({ ...alert, labels: { alertname: 'Test' } }, undefined, 'fallback'), 'fallback');
  assert.equal(parseAlerts({ ...alert, sourceCluster: 'untrusted' })[0].sourceCluster, undefined);
});

test("TUI execution actions require live approval and no in-flight command", () => {
  assert.deepEqual(executionActions(), []);
  assert.deepEqual(executionActions({ approved: false, available: ["execute"] }), []);
  assert.deepEqual(executionActions({ approved: true, inflight: {}, available: ["execute"] }), []);
  assert.deepEqual(executionActions({ approved: true, available: ["verify", "rollback"] }), ["verify", "rollback"]);
});

test("TUI frame fits the terminal, preserves detail scrolling and works without color", () => {
  const frame = {
    pane: 2, selection: 0, scroll: 0, proxy, cluster: 'workload', activity: 'refreshed 12:00', showLog: false,
    items: [{ status: 'PENDING', title: 'Restore workload' }],
    details: [{ text: 'Change request', tone: 'heading' }, { text: 'State: PENDING', tone: 'warning' },
      { text: Array.from({ length: 25 }, (_, i) => `Review line ${i + 1}`).join('\n') }],
    actions: [{ key: 'a', label: 'approve' }, { key: 'd', label: 'deny' }],
    prompt: { label: 'Type yes to confirm', value: 'yes' }, color: true,
  };
  for (const width of [60, 80, 120]) for (const height of [12, 24]) {
    const initial = renderFrame({ ...frame, width, height });
    assert.equal(initial.lines.length, height);
    assert.ok(initial.lines.every(line => visibleWidth(line) <= width), `frame overflows ${width} columns`);
    const first = stripTerminalSequences(initial.lines.join('\n'));
    assert.match(first, /PENDING/);
    assert.match(first, /Type yes to confirm/);
    assert.match(stripTerminalSequences(initial.lines.at(-1)), /S setup · q(?: quit)?$/);
    assert.match(first, /Review line 1/);
    const end = renderFrame({ ...frame, width, height, scroll: 1000 });
    assert.match(stripTerminalSequences(end.lines.join('\n')), /Review line 25/);
    assert.ok(end.scroll > 0);
  }
  const monochrome = renderFrame({ ...frame, width: 100, height: 24, color: false }).lines.join('\n');
  assert.doesNotMatch(monochrome, /\x1b\[(?:31|32|33|36|1;36)m/);
  assert.match(stripTerminalSequences(monochrome), /› \[PENDING\]/);
});

test("TUI removes terminal control sequences from external content", () => {
  const result = renderFrame({ width: 100, height: 16, pane: 0, selection: 0, scroll: 0, activity: 'ready', color: true,
    items: [{ title: '\x1b]0;unwanted title\x07Safe alert', status: 'warning' }],
    details: [{ text: 'Details: \x1b[31mexternal\x1b[0m\x9b2J\tvalue' }], actions: [], showLog: false });
  const output = result.lines.join('\n');
  assert.doesNotMatch(output, /unwanted title|\x1b\]0;|\x9b/);
  assert.match(stripTerminalSequences(output), /Safe alert/);
  assert.match(stripTerminalSequences(output), /Details: external/);
  assert.doesNotMatch(output, /\t/);
});

test("a submitted draft is recovered only for its exact parent and immutable plan", (t) => {
  const dir = fixture(t), path = join(dir, 'draft.yaml');
  const plan = { kind: 'change-request', summary: 'Restore web', risk: 'low', steps: [{ name: 'restore', run: 'kubectl scale deploy/web --replicas=2' }] };
  writeFileSync(path, serializeCR(plan));
  const executor = { username: 'bot-executor', beam: 'executor', uuid: '11111111-1111-4111-8111-111111111111', owner: 'user', caller: 'bot-parent', parent: 'parent-beam' };
  const request = (id, cr, user = executor.username) => ({ id, user, reason: serializeCR(cr), roles: [], state: 'PENDING', created: '', expires: '' });
  const expected = request('matching', { ...plan, executor });
  const requests = [expected, request('other-parent', { ...plan, executor: { ...executor, parent: 'other' } }),
    request('other-plan', { ...plan, summary: 'Different', executor }), request('other-user', { ...plan, executor }, 'different-user')];
  assert.deepEqual(submittedDraftRequests({ path, beam: 'parent-beam' }, requests).map(r => r.id), ['matching']);
});

for (const scenario of ["pending", "approved", "reviewer", "missing-model", "cancel-setup", "configured-investigation", "slow-investigation", "reconnect-alerts"]) test(`bare oncall opens the TUI: ${scenario}`, async (t) => {
  const approved = scenario === "approved";
  const dir = fixture(t);
  const config = join(dir, ".oncallrc");
  const initialProfile = scenario === "reconnect-alerts" ? { model: "anthropic/tenant-model", kube_cluster: "old-cluster", alertmanager_service: "old/alerts:9093" } : ["configured-investigation", "slow-investigation"].includes(scenario) ? { model: "anthropic/tenant-model" } : {};
  saveConfig(proxy, { beam_roles: ["tenant-read"], beam_phase: "tenant-tools", ...initialProfile }, config);
  writeFileSync(join(dir, "alerts.json"), JSON.stringify([alert]));
  const preload = join(dir, "terminal.mjs");
  writeFileSync(preload, `for (const stream of [process.stdin, process.stdout, process.stderr]) Object.defineProperty(stream, 'isTTY', {value: true});
Object.defineProperty(process.stdout, 'columns', {value: 150}); Object.defineProperty(process.stdout, 'rows', {value: 35});`);
  const uuid = "11111111-1111-4111-8111-111111111111";
  const plan = serializeCR({
    kind: "change-request", summary: "Repair the selected workload", risk: "low",
    steps: [{ name: "repair", run: "kubectl scale deployment/workload --replicas=2 -n workload" }],
    executor: { username: "native-executor", beam: "selected-beam", uuid, owner: "operator" },
  });
  const stateDir = profileStateDir(proxy, join(dir, ".oncall"));
  mkdirSync(stateDir, { recursive: true });
  writeFileSync(join(stateDir, "00000000-0000-4000-8000-000000000003.json"), JSON.stringify({ requestId: "00000000-0000-4000-8000-000000000003", target: "kube", beam: "selected-beam", beamUuid: uuid }));
  const calls = join(dir, "calls.jsonl");
  writeFileSync(join(dir, "tsh"), `#!${process.execPath}
import {appendFileSync,writeFileSync,existsSync} from 'node:fs';
const a = process.argv.slice(2);
appendFileSync(${JSON.stringify(calls)}, JSON.stringify(a) + '\\n');
if (a.includes('request') && a.includes('ls') && existsSync(${JSON.stringify(join(dir, "slow-refresh"))})) await new Promise((resolve) => setTimeout(resolve, 1000));
if (a.includes('request') && a.includes('ls')) console.log(JSON.stringify([{metadata:{name:'00000000-0000-4000-8000-000000000003'},spec:{user:'native-executor',roles:['chosen-write'],state:${JSON.stringify(approved ? "APPROVED" : "PENDING")},request_reason:${JSON.stringify(plan)}}}]));
else if (a[2] === 'beams' && a[3] === 'ls') {
  if (${JSON.stringify(scenario)} === 'reviewer') { console.error('access denied'); process.exit(1); }
  console.log(JSON.stringify([{id:'selected-beam',uuid:${JSON.stringify(uuid)},owner:'operator'}]));
}
else if (a[2] === 'request' && a[3] === 'review') console.log('reviewed');
else if (a[2] === 'kube' && a.includes('ls')) console.log(JSON.stringify([{kube_cluster_name:'registered'}]));
else if (a.includes('proxy') && a.includes('kube') && a.includes('--exec-arg=services')) console.log(JSON.stringify({items:[{metadata:{name:'alertmanager',namespace:'ops'},spec:{ports:[{name:'http-web',port:9093}]}}]}));
else if (a.includes('proxy') && a.includes('kube') && a.includes('--exec-arg=--raw')) console.log(JSON.stringify([${JSON.stringify({ ...alert, labels: { ...alert.labels, cluster: 'external-cluster-label' } })}]));
else if (a.includes('beams') && a.includes('exec') && a.includes('node')) console.log(JSON.stringify({request:'00000000-0000-4000-8000-000000000003',plan:${JSON.stringify(plan)},owners:'operator\\n',nativeOwnership:true}));
else if (a.includes('beams') && a.includes('exec')) console.log(JSON.stringify({output:a.includes('exec', a.indexOf('--')+1)?'Step finished':'',isError:false,status:{phase:'READY',approved:${approved},approvalNote:'Awaiting approval',request:'00000000-0000-4000-8000-000000000003',executor:'native-executor',summary:'Repair the selected workload',steps:[],available:${JSON.stringify(approved ? ["execute"] : [])},next_execute:'repair',next_rollback:null}}));
else if (a.includes('status')) {
  if (${JSON.stringify(scenario)} === 'slow-investigation' && existsSync(${JSON.stringify(join(stateDir, 'tui-investigations.json'))})) {
    writeFileSync(${JSON.stringify(join(dir, "status-started"))}, 'yes');
    setTimeout(() => { writeFileSync(${JSON.stringify(join(dir, "status-finished"))}, 'yes'); console.log('{}'); }, 1500);
  } else console.log(existsSync(${JSON.stringify(join(stateDir, 'tui-investigations.json'))}) ? '{}' : JSON.stringify({active:{username:${JSON.stringify(scenario)} === 'reviewer' ? 'reviewer' : 'operator'}}));
}
else process.exit(93);
`, { mode: 0o755 });
  const env = { ...process.env, HOME: dir, ONCALLRC: config, PATH: `${dir}:${process.env.PATH}` };
  for (const key of Object.keys(env)) if (key.startsWith("CR_") || key.startsWith("TELEPORT_")) delete env[key];
  const child = spawn(process.execPath, ["--import", preload, "--import", "tsx", "cli/oncall.ts", "--alerts-file", join(dir, "alerts.json")], { env, stdio: ["pipe", "pipe", "pipe"] });
  let output = "", errors = "";
  child.stdout.on("data", (data) => { output += data; });
  child.stderr.on("data", (data) => { errors += data; });
  // The quit loop below can write after the TUI has closed stdin but before it exits.
  child.stdin.on("error", (error) => { if (error.code !== "EPIPE") throw error; });
  const timer = setTimeout(() => child.kill("SIGKILL"), 15_000);
  t.after(() => { clearTimeout(timer); if (child.exitCode === null) child.kill("SIGKILL"); });
  async function waitFor(predicate) {
    for (let i = 0; i < 150; i++) {
      if (predicate()) return;
      if (child.exitCode !== null) break;
      await new Promise((resolve) => setTimeout(resolve, 30));
    }
    assert.fail(`TUI did not reach expected state:\n${stripTerminalSequences(output)}\n${errors}`);
  }
  const recorded = () => readFileSync(calls, "utf8").trim().split("\n").map(JSON.parse);
  const operations = () => recorded().filter((args) => args.includes("--invocation"));
  await waitFor(() => output.includes("refreshed") && output.includes("PodCrash"));
  assert.match(stripTerminalSequences(output), /Alerts.*Investigations.*Change Requests/);
  if (scenario === "reconnect-alerts") {
    child.stdin.write("c");
    await waitFor(() => errors.includes("Kubernetes cluster [old-cluster]"));
    child.stdin.write("1\n");
    await waitFor(() => output.includes("Alert connection updated."));
    const profile = loadConfig(config);
    assert.equal(profile.kube_cluster, "registered");
    assert.equal(profile.alertmanager_service, "ops/alertmanager:9093");
    await waitFor(() => recorded().filter(args => args.includes('--exec-arg=--raw')).length >= 2);
    assert.ok(recorded().some(args => args.includes('registered') && args.some(arg => arg.includes('ops/services/alertmanager:9093/proxy'))));
    await waitFor(() => output.includes('differs from the selected Teleport cluster'));
    child.stdin.write('i');
    await waitFor(() => output.includes('No active Teleport user'));
    const [entry] = JSON.parse(readFileSync(join(stateDir, 'tui-investigations.json'), 'utf8'));
    assert.equal(entry.cluster, 'registered', 'the beam target must match the connected cluster, not the alert label');
  } else if (["missing-model", "cancel-setup", "configured-investigation", "slow-investigation"].includes(scenario)) {
    if (scenario === "slow-investigation") {
      child.stdin.write("L");
      await waitFor(() => output.includes("Recent activity"));
    }
    const before = output.length;
    child.stdin.write("i");
    await waitFor(() => output.slice(before).includes("Investigation: running"));
    if (["missing-model", "cancel-setup"].includes(scenario)) {
      await waitFor(() => errors.includes("Investigation model (provider/model-id)"));
      assert.doesNotMatch(errors, /(?:^|\n)Teleport proxy.*:|Write role to request|Beam roles|Default registered|Tools phase/);
      child.stdin.write(scenario === "cancel-setup" ? "\x03" : "anthropic/tenant-model\n");
    }
    if (scenario === "slow-investigation") {
      await waitFor(() => existsSync(join(dir, 'status-started')));
      assert.equal(existsSync(join(dir, 'status-finished')), false, "the investigation panel must render before the slow remote check finishes");
    }
    if (scenario === "cancel-setup") {
      await waitFor(() => output.includes("Setup cancelled"));
      assert.equal(existsSync(join(stateDir, 'tui-investigations.json')), false, "cancelled setup must not record an investigation");
      assert.equal(loadConfig(config).model, undefined);
      assert.equal(recorded().some((args) => args.includes('add')), false);
    } else {
      // Stop before creating infrastructure: this stub has no logged-in owner.
      await waitFor(() => output.includes("No active Teleport user"));
      assert.equal(loadConfig(config).model, "anthropic/tenant-model");
      assert.ok(recorded().some((args) => args.includes("status")), "the investigation resumes after the one missing answer");
      if (["configured-investigation", "slow-investigation"].includes(scenario)) assert.doesNotMatch(errors, /setup|Complete the settings|Investigation model/);
    }
  } else if (scenario === "reviewer") {
    child.stdin.write("3");
    await waitFor(() => output.includes("Approving grants native-executor chosen-write directly"));
    assert.match(stripTerminalSequences(output), /cannot verify that/);
    child.stdin.write("a");
    await waitFor(() => output.includes("reason"));
    child.stdin.write("Reviewed plan\r");
    await waitFor(() => recorded().some((args) => args.includes("review") && args.includes("--approve")));
    const review = recorded().find((args) => args.includes("review"));
    assert.equal(review[review.indexOf("--reason") + 1], "Reviewed plan");
  } else {
    child.stdin.write("3");
    await waitFor(() => output.includes(approved ? "Approval: active" : "Awaiting approval"));
    if (approved) {
      // During a refresh, a prompt opens at once and its answer waits for the refresh.
      writeFileSync(join(dir, "slow-refresh"), "");
      const mark = output.length;
      child.stdin.write("R");
      await waitFor(() => output.slice(mark).includes("refreshing"));
      child.stdin.write("n");
      await waitFor(() => output.slice(mark).includes("Type yes to confirm"));
      assert.doesNotMatch(output.slice(mark), /refreshed/, "the prompt opened before the slow refresh finished");
      child.stdin.write("no\r");
      await waitFor(() => output.slice(mark).includes("Cancelled."));
      assert.equal(operations().length, 0, "an answer other than yes runs nothing");
      rmSync(join(dir, "slow-refresh"));
    }
    child.stdin.write("n");
    if (approved) {
      await waitFor(() => output.split("Cancelled.").at(-1).includes("Type yes to confirm"));
      assert.doesNotMatch(output, /Wait for refresh to finish/);
      assert.equal(operations().length, 0, "selection must not execute before confirmation");
      child.stdin.write("yes\r");
      await waitFor(() => operations().length === 1);
      assert.equal(operations().length, 1);
      const args = operations()[0];
      assert.equal(args[args.indexOf("--expect") + 1], "repair");
      assert.equal(args[args.indexOf("exec") + 1], uuid);
    } else {
      child.stdin.write("R");
      await waitFor(() => recorded().filter((args) => args.includes("/home/beams/plan-runner/invoke.sh")).length >= 2);
      assert.equal(operations().length, 0);
    }
  }
  // The last refresh may still be rendering; quit once it has completed.
  const quitTimer = setInterval(() => { if (child.exitCode === null) child.stdin.write("q"); }, 100);
  const [code] = await once(child, "exit");
  clearInterval(quitTimer);
  clearTimeout(timer);
  assert.equal(code, 0, errors);
  assert.match(output, /\x1b\[\?1049l/, "quit restores the normal terminal screen");
  assert.equal(recorded().some((args) => args.includes("add") || args.includes("configure-kube")), false, "opening the TUI provisions no resources");
});
