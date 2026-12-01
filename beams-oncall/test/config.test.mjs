import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, statSync, rmSync, existsSync, writeFileSync, readdirSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { spawn } from "node:child_process";
import { once } from "node:events";
import test from "node:test";
import { parse } from "yaml";
import { loadConfig, parseConfig, resolveSettings, saveConfig } from "../cli/config.ts";
import { setup } from "../cli/setup.ts";
import { applySettings, normalizeProxy } from "../shared/profile.ts";
import { profileStateDir } from "../shared/settings.ts";
import { run } from "../shared/teleport.ts";

function fixture(t) {
  const dir = mkdtempSync(join(tmpdir(), "oncall-config-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  return { dir, path: join(dir, ".oncallrc") };
}

test("wizard saves only chosen settings, with private permissions and no tenant defaults", async (t) => {
  const f = fixture(t);
  const answers = ["Teleport.Example.com", "tenant-write", "tenant-read,tenant-beams", "", "", "", ""];
  const settings = await setup({}, [], { path: f.path, emit: () => {}, ask: async () => answers.shift() });
  assert.equal(answers.length, 0);
  assert.equal(settings.proxy, "teleport.example.com:443");
  const doc = loadConfig(f.path);
  assert.deepEqual(doc.proxies[settings.proxy], { approval_role: "tenant-write", beam_roles: ["tenant-read", "tenant-beams"] });
  assert.equal(statSync(f.path).mode & 0o777, 0o600);
  assert.equal(doc.active_proxy, settings.proxy);
  assert.equal(Object.keys(doc.proxies).length, 1);
  assert.deepEqual(readdirSync(f.dir), [".oncallrc"]);
});

test("wizard reprompts invalid values, allows optional fields to be cleared, and requires values only when needed", async (t) => {
  const f = fixture(t);
  const answers = ["", "", "tenant-write", "-", "-", "invalid-model", "anthropic/tenant-model", "-", "invalid-service", "observability/alerts:9093"];
  const messages = [];
  const settings = await setup({ proxy: "teleport.example.com:443", beam_roles: ["old-read"], kube_cluster: "old-cluster", beam_phase: "old-phase" }, ["approval_role", "model"], {
    path: f.path, emit: (message) => messages.push(message), ask: async () => answers.shift(),
  });
  assert.equal(answers.length, 0);
  assert.equal(settings.beam_roles, undefined);
  assert.equal(settings.kube_cluster, undefined);
  assert.equal(settings.beam_phase, undefined);
  assert.equal(settings.model, "anthropic/tenant-model");
  assert.equal(settings.alertmanager_service, "observability/alerts:9093");
  assert.ok(messages.some((message) => message.includes("required")));
});

for (const mode of ["full", "missing", "first"]) test(`cancelled ${mode} setup leaves an existing file unchanged`, async (t) => {
  const f = fixture(t);
  saveConfig("teleport.example.com", { approval_role: "tenant-write" }, f.path);
  const before = readFileSync(f.path, "utf8");
  const discover = { clusters: async () => ({ values: [] }), alertmanagers: async () => ({ values: [] }), models: async () => ({ values: [] }) };
  await assert.rejects(setup({ proxy: "teleport.example.com:443" }, ["model"], { mode, discover, path: f.path, emit: () => {}, ask: async () => { throw new Error("cancelled"); } }), /cancelled/);
  assert.equal(readFileSync(f.path, "utf8"), before);
});

test("first run reuses the proxy and automatically selects the only verified options", async (t) => {
  const f = fixture(t), calls = [], messages = [];
  const discover = {
    clusters: async (proxy) => { calls.push(['clusters', proxy]); return { values: ['registered'] }; },
    alertmanagers: async (proxy, cluster) => { calls.push(['alerts', proxy, cluster]); return { values: ['observability/alertmanager:9093'] }; },
    models: async (proxy) => { calls.push(['models', proxy]); return { values: ['anthropic/tenant-model'] }; },
  };
  const settings = await setup({ proxy: 'teleport.example.com:443' }, [], { mode: 'first', discover, path: f.path, emit: (line) => messages.push(line), ask: async () => assert.fail('no answer needed') });
  assert.deepEqual(settings, { proxy: 'teleport.example.com:443', kube_cluster: 'registered', alertmanager_service: 'observability/alertmanager:9093', model: 'anthropic/tenant-model' });
  assert.deepEqual(calls, [['clusters', settings.proxy], ['alerts', settings.proxy, 'registered'], ['models', settings.proxy]]);
  assert.match(messages.join('\n'), /Using Teleport proxy.*Using Kubernetes cluster.*Using Alertmanager service.*Using Investigation model/s);
  assert.deepEqual(resolveSettings(loadConfig(f.path), {}), settings);
  assert.equal(statSync(f.path).mode & 0o777, 0o600);
});

test("cancelling during discovery never saves automatically selected values", async (t) => {
  const f = fixture(t), abort = new AbortController();
  saveConfig('teleport.example.com', { model: 'anthropic/original' }, f.path);
  const before = readFileSync(f.path, 'utf8');
  const discover = {
    clusters: async () => { abort.abort(); return { values: ['registered'] }; },
    alertmanagers: async () => assert.fail('cancelled'),
    models: async () => assert.fail('cancelled'),
  };
  await assert.rejects(setup({ proxy: 'teleport.example.com' }, [], { mode: 'first', discover, signal: abort.signal, path: f.path, emit: () => {}, ask: async () => assert.fail('cancelled') }));
  assert.equal(readFileSync(f.path, 'utf8'), before);
});

test("first run asks for choices when multiple clusters, alert services or models are available", async (t) => {
  const f = fixture(t), prompts = [], answers = ['2', '1', '2'];
  const discover = {
    clusters: async () => ({ values: ['cluster-a', 'cluster-b'] }),
    alertmanagers: async (_proxy, cluster) => { assert.equal(cluster, 'cluster-b'); return { values: ['ops/a:9093', 'ops/b:9093'] }; },
    models: async () => ({ values: ['anthropic/first', 'openai/second'] }),
  };
  const settings = await setup({ proxy: 'teleport.example.com' }, [], { mode: 'first', discover, path: f.path, emit: () => {}, ask: async (prompt) => { prompts.push(prompt); return answers.shift(); } });
  assert.deepEqual({ cluster: settings.kube_cluster, service: settings.alertmanager_service, model: settings.model }, { cluster: 'cluster-b', service: 'ops/a:9093', model: 'openai/second' });
  assert.equal(prompts.length, 3);
  assert.ok(prompts.every((prompt) => !/proxy|role|phase/i.test(prompt)));
});

test("first run does not auto-select a service when discovery was incomplete", async (t) => {
  const f = fixture(t), prompts = [];
  const discover = {
    clusters: async () => ({ values: ['registered'] }),
    alertmanagers: async () => ({ values: ['ops/alerts:9093'], partial: true }),
    models: async () => ({ values: ['anthropic/chosen'] }),
  };
  const settings = await setup({ proxy: 'teleport.example.com' }, [], { mode: 'first', discover, path: f.path, emit: () => {}, ask: async (prompt) => { prompts.push(prompt); return ''; } });
  assert.equal(prompts.length, 1);
  assert.match(prompts[0], /Alertmanager service/);
  assert.equal(settings.alertmanager_service, undefined);
});

test("first run supports manual entry and keeps optional discovery failures clear", async (t) => {
  const f = fixture(t), messages = [], answers = ['manual-cluster', 'wrong-service', 'ops/alerts:9093', 'anthropic/chosen'];
  const discover = {
    clusters: async () => ({ values: [], error: 'cluster listing denied' }),
    alertmanagers: async () => ({ values: [], error: 'service listing denied' }),
    models: async () => ({ values: [], error: 'model listing denied' }),
  };
  const settings = await setup({ proxy: 'teleport.example.com' }, [], { mode: 'first', discover, path: f.path, emit: (line) => messages.push(line), ask: async () => answers.shift() });
  assert.equal(settings.kube_cluster, 'manual-cluster');
  assert.equal(settings.alertmanager_service, 'ops/alerts:9093');
  assert.equal(settings.model, 'anthropic/chosen');
  assert.match(messages.join('\n'), /cluster listing denied.*service listing denied.*Invalid alertmanager service.*model listing denied/s);
});

test("reconnecting selects a new cluster without reusing the old Alertmanager", async (t) => {
  const f = fixture(t), proxy = 'teleport.example.com:443';
  const previous = { kube_cluster: 'old-cluster', alertmanager_service: 'old/alerts:9093', approval_role: 'tenant-write', model: 'anthropic/tenant-model' };
  saveConfig(proxy, previous, f.path);
  const discover = {
    clusters: async () => ({ values: ['old-cluster', 'new-cluster'] }),
    alertmanagers: async (_proxy, cluster) => { assert.equal(cluster, 'new-cluster'); return { values: ['new/alerts:9093'] }; },
    models: async () => assert.fail('existing model is retained'),
  };
  const prompts = [];
  const settings = await setup({ ...previous, proxy }, [], { mode: 'connect', discover, path: f.path, emit: () => {}, ask: async (prompt) => { prompts.push(prompt); return '2'; } });
  assert.equal(settings.kube_cluster, 'new-cluster');
  assert.equal(settings.alertmanager_service, 'new/alerts:9093');
  assert.equal(settings.approval_role, 'tenant-write');
  assert.equal(settings.model, 'anthropic/tenant-model');
  assert.equal(prompts.length, 1);
  assert.deepEqual(resolveSettings(loadConfig(f.path), {}), settings);
});

test("reconnecting keeps existing settings when discovery is unavailable and can be cancelled safely", async (t) => {
  const f = fixture(t), proxy = 'teleport.example.com:443';
  const previous = { kube_cluster: 'existing', alertmanager_service: 'ops/alerts:9093', model: 'anthropic/tenant-model' };
  saveConfig(proxy, previous, f.path);
  const before = readFileSync(f.path, 'utf8');
  const discover = {
    clusters: async () => ({ values: [], error: 'listing denied' }),
    alertmanagers: async () => ({ values: [], error: 'listing denied' }),
    models: async () => assert.fail('existing model is retained'),
  };
  await assert.rejects(setup({ ...previous, proxy }, [], { mode: 'connect', discover, path: f.path, emit: () => {}, ask: async () => { throw new Error('cancelled'); } }), /cancelled/);
  assert.equal(readFileSync(f.path, 'utf8'), before);
  const settings = await setup({ ...previous, proxy }, [], { mode: 'connect', discover, path: f.path, emit: () => {}, ask: async () => '' });
  assert.deepEqual(settings, { ...previous, proxy });
});

test("investigation setup reuses the connected proxy and asks only for the missing model", async (t) => {
  const f = fixture(t);
  const proxy = "teleport.example.com:443";
  const profile = { kube_cluster: "registered", alertmanager_service: "observability/alerts:9093", beam_roles: ["tenant-read"], beam_phase: "tenant-tools" };
  saveConfig(proxy, profile, f.path);
  const prompts = [];
  const settings = await setup({ ...profile, proxy }, ["model", "kube_cluster"], {
    mode: "missing", path: f.path, emit: () => {}, ask: async (prompt) => { prompts.push(prompt); return "anthropic/tenant-model"; },
  });
  assert.equal(prompts.length, 1);
  assert.match(prompts[0], /^Investigation model/);
  assert.deepEqual(settings, { ...profile, proxy, model: "anthropic/tenant-model" });
  assert.deepEqual(loadConfig(f.path).proxies[proxy], { ...profile, model: "anthropic/tenant-model" });
});

test("missing-setting setup picks up settings saved after startup without prompting or rewriting", async (t) => {
  const f = fixture(t);
  const proxy = "teleport.example.com:443";
  saveConfig(proxy, { model: "anthropic/just-saved-model" }, f.path);
  const contents = readFileSync(f.path, "utf8");
  const settings = await setup({ proxy, kube_cluster: "active-cluster" }, ["model", "kube_cluster"], {
    mode: "missing", path: f.path, emit: () => {}, ask: async () => { assert.fail("already configured"); },
  });
  assert.equal(settings.model, "anthropic/just-saved-model");
  assert.equal(settings.kube_cluster, "active-cluster");
  assert.equal(readFileSync(f.path, "utf8"), contents);
  saveConfig("other.example.com", { model: "anthropic/other-tenant" }, f.path);
  await assert.rejects(setup({ proxy }, ["model"], { mode: "missing", path: f.path, ask: async () => { assert.fail("wrong tenant"); } }), /Saved settings belong/);
});

test("submission setup rejects a standing role without reopening unrelated settings", async (t) => {
  const f = fixture(t);
  const proxy = "teleport.example.com:443";
  saveConfig(proxy, { beam_roles: ["tenant-read"] }, f.path);
  const answers = ["tenant-read", "tenant-write"];
  const prompts = [], messages = [];
  const settings = await setup({ proxy }, ["approval_role"], {
    mode: "missing", path: f.path, emit: (message) => messages.push(message),
    ask: async (prompt) => { prompts.push(prompt); return answers.shift(); },
  });
  assert.equal(prompts.length, 2);
  assert.ok(prompts.every((prompt) => prompt.startsWith("Write role to request")));
  assert.ok(messages.some((message) => message.includes("standing beam role")));
  assert.deepEqual(settings.beam_roles, ["tenant-read"]);
  assert.equal(settings.approval_role, "tenant-write");
});

test("proxy selection and state isolation cannot reuse another tenant's settings", async (t) => {
  const f = fixture(t);
  const doc = saveConfig("first.example.com", { beam_roles: ["first-read"], approval_role: "first-write" }, f.path);
  assert.throws(() => resolveSettings(doc, { CR_PROXY: "second.example.com" }), /Saved settings belong/);
  assert.notEqual(profileStateDir("first.example.com", f.dir), profileStateDir("second.example.com", f.dir));
  assert.equal(profileStateDir("https://FIRST.example.com:443/", f.dir), profileStateDir("first.example.com", f.dir));
  const answers = ["second.example.com", "", "", "", "", "", ""];
  await setup({ ...doc.proxies[doc.active_proxy], proxy: doc.active_proxy }, [], { path: f.path, emit: () => {}, ask: async () => answers.shift() });
  assert.deepEqual(loadConfig(f.path).proxies, { "second.example.com:443": {} });
  assert.throws(() => parseConfig({ version: 1, active_proxy: "first.example.com", proxies: { "first.example.com": {}, "second.example.com": {} } }), /only one proxy/);
});

test("environment overrides are validated and optional fields can be cleared", () => {
  const doc = parseConfig({ version: 1, active_proxy: "teleport.example.com", proxies: { "teleport.example.com": { approval_role: "saved-write", beam_roles: ["saved-read"], beam_phase: "saved-phase" } } });
  const settings = resolveSettings(doc, { CR_APPROVAL_ROLE: "env-write", CR_BEAM_ROLES: "", CR_BEAM_PHASE: "" });
  assert.equal(settings.approval_role, "env-write");
  const env = { CR_BEAM_ROLES: "stale-role", CR_BEAM_PHASE: "stale-phase" };
  applySettings(settings, env);
  assert.equal(env.CR_PROXY, "teleport.example.com:443");
  assert.equal(env.CR_BEAM_ROLES, undefined);
  assert.equal(env.CR_BEAM_PHASE, undefined);
  assert.throws(() => resolveSettings(doc, { CR_APPROVAL_ROLE: "same", CR_BEAM_ROLES: "same" }), /standing beam role/);
});

test("development enrollment settings stay out of runtime profiles without breaking saved configurations", (t) => {
  const f = fixture(t);
  const proxy = "teleport.example.com:443";
  const profile = { kube_cluster: "registered", kube_labels: { team: "local-testing" } };
  const contents = JSON.stringify({ version: 1, active_proxy: proxy, proxies: { [proxy]: profile } });
  writeFileSync(f.path, contents);
  for (const doc of [loadConfig(f.path), parseConfig({ proxy, ...profile })]) {
    assert.deepEqual(doc.proxies[proxy], { kube_cluster: "registered" });
    // A development script variable must not be parsed or affect normal startup.
    assert.deepEqual(resolveSettings(doc, { CR_KUBE_LABELS: "not-app-configuration" }), { proxy, kube_cluster: "registered" });
  }
  assert.equal(readFileSync(f.path, "utf8"), contents);
});

test("configuration migrates flat files and fails clearly on malformed or unknown settings", async (t) => {
  const f = fixture(t);
  assert.deepEqual(resolveSettings(parseConfig({ proxy: "teleport.example.com", kube_cluster: "registered" }), {}), { proxy: "teleport.example.com:443", kube_cluster: "registered" });
  assert.throws(() => normalizeProxy("https://example.com/path"), /HTTPS host/);
  assert.throws(() => normalizeProxy("https://user:password@example.com"), /HTTPS host/);
  writeFileSync(f.path, "version: 1\nproxies: []\n");
  assert.throws(() => loadConfig(f.path), /Invalid configuration/);
  assert.throws(() => parseConfig({ version: 1, proxies: { "example.com": { approval_roles: ["typo"] } }, active_proxy: "example.com" }), /Unrecognized key/);
  assert.doesNotThrow(() => parseConfig(parse(readFileSync(".oncallrc.example", "utf8"))));
});

test("legacy reviewer-only and empty files reach setup without rewriting or assigning unscoped settings", (t) => {
  const f = fixture(t);
  for (const contents of [
    "reviewer: reviewer@example.com\nreviewer_home: ~/.tsh-reviewer\nreviewer_auth: local\n",
    "# An empty legacy configuration\n",
    "{}\n",
    "kube_cluster: legacy-cluster\nbeam_roles: [legacy-read]\nreviewer_auth: local\n",
  ]) {
    writeFileSync(f.path, contents);
    assert.deepEqual(loadConfig(f.path), { version: 1, proxies: {} });
    assert.equal(readFileSync(f.path, "utf8"), contents);
  }
  assert.throws(() => parseConfig({ proxy_typo: "example.com" }), /Unrecognized key/);
  assert.throws(() => parseConfig({ proxies: {} }), /expected 1/);
});

test("CLI configuration errors show one concise diagnostic", async (t) => {
  const f = fixture(t);
  writeFileSync(f.path, "version: 1\nproxies: []\n");
  const result = await run([process.execPath, "--import", "tsx", "cli/oncall.ts"], {
    env: { ...process.env, ONCALLRC: f.path, CR_DEBUG: "" }, echo: false,
  });
  assert.equal(result.code, 1);
  assert.match(result.stderr, /Invalid configuration .*proxies: Invalid input: expected record, received array/);
  assert.equal(result.stderr.trim().split("\n").length, 1);
  assert.doesNotMatch(result.stderr, /cause:|invalid_type/);
});

test("CLI explains missing setup without prompting or creating files in noninteractive use", async (t) => {
  const f = fixture(t);
  const env = { ...process.env, ONCALLRC: f.path, HOME: f.dir };
  for (const key of Object.keys(env)) if (key.startsWith("CR_") || key.startsWith("TELEPORT_")) delete env[key];
  const result = await run([process.execPath, "--import", "tsx", "cli/oncall.ts", "status", "00000000-0000-4000-8000-000000000003"], { env, echo: false });
  assert.equal(result.code, 1);
  assert.match(result.stderr, /Missing settings: proxy.*npm run oncall -- setup/);
  assert.equal(existsSync(f.path), false);
  const submission = await run([process.execPath, "--import", "tsx", "cli/oncall.ts", "submit", "examples/change-request.yaml", "--cluster", "registered"], {
    env: { ...env, CR_PROXY: "teleport.example.com" }, echo: false,
  });
  assert.equal(submission.code, 1);
  assert.match(submission.stderr, /Missing settings: approval_role/);
  assert.equal(existsSync(f.path), false);
});

test("interactive commands reuse the active tsh profile without asking for a proxy", async (t) => {
  const f = fixture(t);
  const preload = join(f.dir, "terminal.mjs");
  writeFileSync(preload, "Object.defineProperty(process.stdin,'isTTY',{value:true}); Object.defineProperty(process.stderr,'isTTY',{value:true});");
  writeFileSync(join(f.dir, "tsh"), `#!${process.execPath}
const a=process.argv.slice(2);
if(a.includes('status')) console.log(JSON.stringify({active:{profile_url:'https://current.example.com:443'}}));
else if(a[a.indexOf('--proxy')+1]!=='current.example.com:443') process.exit(90);
else console.log(JSON.stringify([{metadata:{name:'00000000-0000-4000-8000-000000000003'},spec:{user:'requester',roles:['tenant-write'],state:'PENDING'}}]));
`, { mode: 0o755 });
  const env = { ...process.env, HOME: f.dir, ONCALLRC: f.path, PATH: `${f.dir}:${process.env.PATH}` };
  for (const key of Object.keys(env)) if (key.startsWith("CR_") || key.startsWith("TELEPORT_")) delete env[key];
  const result = await run([process.execPath, "--import", preload, "--import", "tsx", "cli/oncall.ts", "status", "00000000-0000-4000-8000-000000000003"], { env, echo: false });
  assert.equal(result.code, 0, result.stderr);
  assert.match(result.stdout, /request 00000000-0000-4000-8000-000000000003/);
  assert.doesNotMatch(result.stderr, /Teleport proxy|Oncall setup|Complete the settings/);
});

test("first TUI run discovers a live cluster and alert source from the current login", async (t) => {
  const f = fixture(t);
  const preload = join(f.dir, 'terminal.mjs');
  writeFileSync(preload, "for (const stream of [process.stdin, process.stdout, process.stderr]) Object.defineProperty(stream, 'isTTY', {value: true}); Object.defineProperty(process.stdout, 'columns', {value: 120}); Object.defineProperty(process.stdout, 'rows', {value: 30});\n");
  writeFileSync(join(f.dir, 'tsh'), `#!${process.execPath}
const a=process.argv.slice(2);
if(a.includes('status')) console.log(JSON.stringify({active:{profile_url:'https://current.example.com:443'}}));
else if(a[2]==='kube' && a.includes('ls')) console.log(JSON.stringify([{kube_cluster_name:'registered'}]));
else if(a[2]==='apps') console.log(JSON.stringify([{sub_kind:'llm',spec:{inference:{format:'anthropic',models:[{name:'first'},{name:'second'}]}}}]));
else if(a.includes('--exec-arg=services')) console.log(JSON.stringify({items:[{metadata:{name:'alertmanager',namespace:'ops'},spec:{ports:[{name:'http-web',port:9093}]}}]}));
else if(a.includes('--exec-arg=--raw') || a.includes('request')) console.log('[]');
else process.exit(99);
`, { mode: 0o755 });
  const env = { ...process.env, HOME: f.dir, ONCALLRC: f.path, PATH: `${f.dir}:${process.env.PATH}` };
  for (const key of Object.keys(env)) if (key.startsWith('CR_') || key.startsWith('TELEPORT_')) delete env[key];
  const child = spawn(process.execPath, ['--import', preload, '--import', 'tsx', 'cli/oncall.ts'], { env, stdio: ['pipe', 'pipe', 'pipe'] });
  let output = '', errors = '', answered = false, quit = false;
  child.stdout.on('data', (data) => { output += data; if (!quit && output.includes('refreshed')) { quit = true; child.stdin.write('q'); } });
  child.stderr.on('data', (data) => { errors += data; if (!answered && errors.includes('Investigation model (number')) { answered = true; child.stdin.write('2\n'); } });
  const timer = setTimeout(() => child.kill('SIGKILL'), 15_000);
  t.after(() => { clearTimeout(timer); if (child.exitCode === null) child.kill('SIGKILL'); });
  const [code] = await once(child, 'exit');
  clearTimeout(timer);
  assert.equal(code, 0, errors);
  assert.equal(answered, true);
  assert.doesNotMatch(errors, /(?:^|\n)Teleport proxy.*:/);
  assert.deepEqual(resolveSettings(loadConfig(f.path), {}), { proxy: 'current.example.com:443', kube_cluster: 'registered', alertmanager_service: 'ops/alertmanager:9093', model: 'anthropic/second' });
});

for (const legacy of [false, true]) test(legacy ? "bare CLI opens setup for an existing reviewer-only configuration" : "first interactive command runs the wizard, saves its profile, and resumes the command", async (t) => {
  const f = fixture(t);
  if (legacy) writeFileSync(f.path, "reviewer: reviewer@example.com\nreviewer_home: ~/.tsh-reviewer\nreviewer_auth: local\n");
  const preload = join(f.dir, "terminal.mjs");
  writeFileSync(preload, "for (const stream of [process.stdin, process.stdout, process.stderr]) Object.defineProperty(stream, 'isTTY', {value: true}); Object.defineProperty(process.stdout, 'columns', {value: 120}); Object.defineProperty(process.stdout, 'rows', {value: 30});\n");
  writeFileSync(join(f.dir, "tsh"), `#!${process.execPath}
const a = process.argv.slice(2);
console.log(JSON.stringify(a.includes('ls') ? [{metadata:{name:'00000000-0000-4000-8000-000000000003'},spec:{user:'requester',roles:['tenant-write'],state:'PENDING'}}] : {}));
`, { mode: 0o755 });
  const env = { ...process.env, HOME: f.dir, ONCALLRC: f.path, PATH: `${f.dir}:${process.env.PATH}` };
  for (const key of Object.keys(env)) if (key.startsWith("CR_") || key.startsWith("TELEPORT_")) delete env[key];
  const child = spawn(process.execPath, ["--import", preload, "--import", "tsx", "cli/oncall.ts", ...(legacy ? [] : ["status", "00000000-0000-4000-8000-000000000003"])], { env, stdio: ["pipe", "pipe", "pipe"] });
  const prompts = legacy ? ["Teleport proxy", "Kubernetes cluster (", "Investigation model ("] : ["Teleport proxy"];
  const answers = legacy ? ["teleport.example.com", "", ""] : ["teleport.example.com"];
  let output = "", errors = "", cursor = 0, quit = false;
  child.stdout.on("data", (data) => {
    output += data;
    if (legacy && !quit && output.includes("refreshed")) { quit = true; child.stdin.write("q"); }
  });
  child.stderr.on("data", (data) => {
    errors += data;
    if (cursor < prompts.length && errors.includes(prompts[cursor])) child.stdin.write(answers[cursor++] + "\n");
  });
  const timer = setTimeout(() => child.kill("SIGKILL"), 10_000);
  t.after(() => { clearTimeout(timer); if (child.exitCode === null) child.kill("SIGKILL"); });
  const [code] = await once(child, "exit");
  clearTimeout(timer);
  assert.equal(code, 0, errors);
  assert.equal(cursor, prompts.length);
  assert.match(output, legacy ? /Alerts.*Investigations.*Change Requests/ : /request 00000000-0000-4000-8000-000000000003/);
  assert.equal(loadConfig(f.path).proxies["teleport.example.com:443"].approval_role, undefined);
});
