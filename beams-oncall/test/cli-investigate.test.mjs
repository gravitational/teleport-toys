import assert from "node:assert/strict";
import { chmodSync, existsSync, mkdtempSync, mkdirSync, writeFileSync, readFileSync, readdirSync, rmSync, statSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { run } from "../shared/teleport.ts";
import { profileStateDir } from "../shared/settings.ts";
import { saveConfig } from "../cli/config.ts";

for (const scenario of ["retain", "cleanup", "setup-failure", "missing-kubectl", "agent-failure", "spoofed-log", "fingerprint", "missing-fingerprint", "packaged", "rm-failure"]) {
  test(`investigate CLI collects artifacts and scopes cleanup: ${scenario}`, async (t) => {
    const dir = mkdtempSync(join(tmpdir(), "oncall-investigation-cli-"));
    t.after(() => rmSync(dir, { recursive: true, force: true }));
    const project = join(dir, "project");
    const home = join(dir, "home");
    mkdirSync(home);
    // Bundling has separate checks. These fixture files exercise the real archive,
    // transport orchestration, artifact collection, and CLI output without a beam.
    for (const file of ["dist/investigate.mjs", "dist/submit-beam.mjs", "dist/plan-runner.mjs", "investigator/bootstrap-investigate.sh", "investigator/run-investigate.sh", "runbooks/_default.md", "plan-runner/bootstrap.sh", "plan-runner/invoke.sh", "investigator/submit-cr.sh"]) {
      mkdirSync(dirname(join(project, file)), { recursive: true });
      writeFileSync(join(project, file), "fixture\n");
    }
    const alert = join(dir, "alert.json");
    writeFileSync(alert, JSON.stringify({ labels: { alertname: "TestAlert" } }));
    // A packaged install has prebuilt bundles and no build tools.
    writeFileSync(join(dir, "npm"), `#!/bin/sh\nexit ${scenario === "packaged" ? 1 : 0}\n`, { mode: 0o755 });
    const uuid = "00000000-0000-4000-8000-000000000002";
    writeFileSync(join(dir, "tsh"), `#!${process.execPath}
const fs = require('node:fs'), path = require('node:path');
const args = process.argv.slice(2), dir = ${JSON.stringify(dir)}, scenario = ${JSON.stringify(scenario)}, uuid = ${JSON.stringify(uuid)};
fs.appendFileSync(path.join(dir, 'calls'), JSON.stringify(args) + '\\n');
if (args[2] === 'status') { console.log(JSON.stringify({active:{username:'operator@example.com'}})); }
else if (args[2] === 'request') console.log('[]');
else if (args[2] === 'proxy') console.log(JSON.stringify([{labels:{alertname:'Other'},fingerprint:'aaaaaaaaaaaaaaaa'},{labels:{alertname:'TestAlert',cluster:'prometheus-label'},fingerprint:'0123456789abcdef'}]));
else if (args[2] !== 'beams') process.exit(90);
else if (args[3] === 'ls') console.log('[]');
else if (args[3] === 'add') console.log(JSON.stringify({id:'investigator-beam',uuid}));
else if (args[3] === 'rm') { if(args[4] !== uuid) process.exit(91); if(scenario === 'rm-failure') { console.error('permission denied'); process.exit(1); } }
else if (args[3] === 'scp') {
 if(args[4].startsWith(uuid + ':')) fs.copyFileSync(${JSON.stringify(join(process.cwd(), "examples/change-request.yaml"))}, args[5]);
}
else if (args[3] === 'exec') {
 const cmd = args.slice(args.indexOf('--') + 1);
 if(args[4] !== uuid && !(args[4] === 'investigator-beam' && cmd[0] === 'true')) process.exit(92);
 if(cmd[0] === 'tsh') console.log(JSON.stringify({active:{username:'native-investigator'}}));
 else if(cmd[0] === 'node') console.log(JSON.stringify({result:['agent-failure','spoofed-log'].includes(scenario) ? {outcome:'failed',error:'model could not finish'} : {outcome:'drafted',summary:'Scale api'},exit:null}));
 else if(cmd[0] === 'bash' && ['setup-failure','rm-failure'].includes(scenario)) { console.error('\x1b[31mERROR:\x1b[0m Kubernetes access denied'); process.exit(7); }
 else if(cmd[0] === 'bash' && scenario === 'missing-kubectl') { console.error('kubectl not found. Start beams from the tools phase built from phase.yaml.'); process.exit(1); }
 else if(cmd[0] === 'beamctl' && cmd[1] === 'logs' && scenario === 'agent-failure') process.stdout.write('the log ends mid-line');
 else if(cmd[0] === 'beamctl' && cmd[1] === 'logs') console.log('native investigation log\\x1b[1A\\x1b[2K\\nInvestigation beam: unrelated-executor (00000000-0000-4000-8000-000000000099)');
 else if(!['true','tar','rm','bash','beamctl'].includes(cmd[0])) process.exit(93);
}
else process.exit(94);
`, { mode: 0o755 });
    if (scenario === "spoofed-log") {
      const config = join(dir, ".oncallrc"), preload = join(dir, "terminal.mjs");
      saveConfig("teleport.example.com:443", { model: "anthropic/test-model", kube_cluster: "selected-cluster", beam_roles: ["tenant-read"], beam_phase: "tenant-tools" }, config);
      writeFileSync(preload, "for(const s of [process.stdin,process.stdout,process.stderr]) Object.defineProperty(s,'isTTY',{value:true}); Object.defineProperty(process.stdout,'columns',{value:150}); Object.defineProperty(process.stdout,'rows',{value:35});");
      const child = spawn(process.execPath, ["--import", preload, "--import", "tsx", "cli/oncall.ts", "--alerts-file", alert], {
        env: { ...process.env, HOME: home, PATH: `${dir}:${process.env.PATH}`, ONCALL_PROJECT_DIR: project, ONCALLRC: config, CR_PROXY: "teleport.example.com:443", CR_MODEL: "anthropic/test-model", CR_KUBE_CLUSTER: "selected-cluster", CR_BEAM_ROLES: "tenant-read", CR_BEAM_PHASE: "tenant-tools" },
        stdio: ["pipe", "pipe", "pipe"],
      });
      let output = "", errors = "";
      child.stdout.on("data", chunk => { output += chunk; });
      child.stderr.on("data", chunk => { errors += chunk; });
      // The quit loop below can write after the TUI has closed stdin but before it exits.
      child.stdin.on("error", error => { if (error.code !== "EPIPE") throw error; });
      const timer = setTimeout(() => child.kill("SIGKILL"), 15000);
      t.after(() => { clearTimeout(timer); if(child.exitCode === null) child.kill("SIGKILL"); });
      async function waitFor(check) {
        for(let i=0;i<300;i++) { if(check()) return; await new Promise(resolve => setTimeout(resolve,30)); }
        assert.fail(`TUI did not finish cleanup: ${output.slice(-5000)}\n${errors}`);
      }
      const historyPath = join(profileStateDir("teleport.example.com:443", join(home, ".oncall")), "tui-investigations.json");
      const history = () => { try { return JSON.parse(readFileSync(historyPath,"utf8")); } catch { return []; } };
      await waitFor(() => output.includes("refreshed"));
      child.stdin.write("i");
      await waitFor(() => history()[0]?.status === "failed");
      assert.equal(history()[0].uuid, uuid, "failed investigations retain the beam from the trusted creation event");
      const remove = setInterval(() => child.stdin.write("X"), 150);
      await waitFor(() => output.includes("Remove this investigator?"));
      clearInterval(remove);
      child.stdin.write("yes\r");
      await waitFor(() => history()[0]?.status === "removed");
      const quit = setInterval(() => child.stdin.write("q"), 100);
      const [code] = await once(child, "exit");
      clearInterval(quit); clearTimeout(timer);
      assert.equal(code, 0, errors);
      const calls = readFileSync(join(dir, "calls"), "utf8").trim().split("\n").map(JSON.parse);
      assert.deepEqual(calls.filter(args => args[3] === "rm").map(args => args[4]), [uuid]);
      return;
    }
    const source = scenario === "fingerprint" ? ["--fingerprint", "0123456789abcdef"] : scenario === "missing-fingerprint" ? ["--fingerprint", "ffffffffffffffff"] : [alert];
    const json = ["agent-failure", "fingerprint", "missing-fingerprint", "setup-failure", "rm-failure"].includes(scenario) ? ["--json"] : [];
    if (scenario === "packaged") { chmodSync(join(project, "dist"), 0o555); chmodSync(project, 0o555); }
    let result;
    try {
      result = await run([process.execPath, "--import", "tsx", "cli/oncall.ts", "investigate", ...source, ...json, ...(scenario === "cleanup" ? ["--cleanup"] : [])], {
        env: { ...process.env, HOME: home, PATH: `${dir}:${process.env.PATH}`, ONCALL_PROJECT_DIR: project, ...(scenario === "packaged" ? { ONCALL_PACKAGED: "1" } : {}),
          ONCALLRC: "/nonexistent-oncall-config", CR_PROXY: "teleport.example.com:443", CR_KUBE_CLUSTER: "selected-cluster", CR_MODEL: "anthropic/test-model", CR_BEAM_ROLES: "tenant-read", CR_BEAM_PHASE: "tenant-tools",
          CR_ALERTMANAGER_SERVICE: "monitoring/alertmanager-operated:9093" },
        echo: false, timeoutMs: 15_000,
      });
    } finally { chmodSync(project, 0o755); chmodSync(join(project, "dist"), 0o755); }
    const calls = readFileSync(join(dir, "calls"), "utf8").trim().split("\n").map(JSON.parse);
    const removals = calls.filter((argv) => argv[3] === "rm");
    const last = () => JSON.parse(result.stdout.trim().split("\n").at(-1));
    if (scenario === "fingerprint") {
      assert.equal(result.code, 0, result.stderr);
      const { draft, ...rest } = last();
      assert.deepEqual(rest, { outcome: "drafted", summary: "Scale api", conclusion: null, investigator: uuid, error: null });
      assert.ok(draft.endsWith("-cr.yaml") && existsSync(draft));
      const fetch = calls.find((argv) => argv[2] === "proxy");
      assert.deepEqual(fetch.slice(3, 5), ["kube", "selected-cluster"]);
      assert.ok(fetch.at(-1).includes("/api/v1/namespaces/monitoring/services/alertmanager-operated:9093/proxy/api/v2/alerts"));
      const execs = calls.filter((argv) => argv[3] === "exec").map((argv) => argv.join(" "));
      assert.ok(execs.some((argv) => argv.includes("bootstrap.sh") && argv.includes("selected-cluster")), "live alerts use the Alertmanager's cluster");
      assert.ok(execs.every((argv) => !argv.includes("prometheus-label")));
    } else if (scenario === "missing-fingerprint") {
      assert.equal(result.code, 1);
      assert.deepEqual(last(), { outcome: "failed", summary: null, draft: null, conclusion: null, investigator: null, error: "no firing alert with fingerprint ffffffffffffffff in Alertmanager monitoring/alertmanager-operated:9093 on selected-cluster" });
      assert.match(result.stderr, /^error: no firing alert/m);
      assert.equal(calls.some((argv) => argv[3] === "add"), false);
    } else if (["retain", "cleanup", "packaged"].includes(scenario)) {
      assert.equal(result.code, 0, result.stderr);
      assert.match(result.stdout, /Saved draft:/);
      assert.doesNotMatch(result.stdout, /\x1b|\x9b/, "CLI investigation logs must not control the terminal");
      const saved = profileStateDir("teleport.example.com:443", join(home, ".oncall"));
      assert.ok(readdirSync(saved).some((file) => file.startsWith("investigation-") && file.endsWith("-cr.yaml")));
      const archives = readdirSync(saved).filter((file) => file.endsWith(".tgz"));
      assert.equal(archives.length, 1);
      assert.equal(statSync(join(saved, archives[0])).mode & 0o777, 0o600, "the init archive holds self.json");
      if (scenario !== "cleanup") assert.match(result.stdout, /submit .* --parent investigator-beam/);
      else {
        assert.doesNotMatch(result.stdout, /--parent investigator-beam|Beam retained:/);
        assert.match(result.stdout, /submit .* --cluster selected-cluster/);
      }
    } else {
      assert.equal(result.code, 1);
      if (scenario === "agent-failure") {
        assert.match(result.stderr, /retained for inspection/);
        assert.deepEqual({ ...last(), error: undefined }, { outcome: "failed", summary: null, draft: null, conclusion: null, investigator: uuid, error: undefined }, "the retained beam is reported for removal, even after a log without a final newline");
      }
      else if (scenario === "rm-failure") {
        assert.match(last().error, /could not remove beam .*permission denied/s);
        assert.equal(last().investigator, uuid, "a beam that could not be removed is reported");
      }
      else if (scenario === "missing-kubectl") {
        assert.match(result.stderr, /kubectl not found\. Start beams from the tools phase/);
        assert.doesNotMatch(result.stderr, /beam_roles/, "a missing kubectl is not a role problem");
      } else {
        assert.match(result.stderr, /could not prepare read access to Kubernetes cluster selected-cluster/);
        assert.match(result.stderr, /only the roles in beam_roles \(tenant-read\).*cached login/s);
        assert.match(result.stderr, /Kubernetes access denied/);
        if (scenario === "setup-failure") {
          assert.doesNotMatch(result.stdout.trim().split("\n").at(-1), /\\u001b/, "tsh's color codes stay out of the JSON line");
          assert.match(last().error, /^Investigation could not prepare read access[\s\S]*ERROR: Kubernetes access denied/);
          assert.equal(last().investigator, null, "a beam removed before the agent started is not reported");
        }
      }
    }
    assert.equal(removals.length, ["cleanup", "setup-failure", "missing-kubectl", "rm-failure"].includes(scenario) ? 1 : 0);
    assert.ok(removals.every((argv) => argv[4] === uuid));
    assert.equal(calls.some((argv) => argv.includes("publish")), false);
    assert.equal(calls.some((argv) => argv.includes("start")), !["setup-failure", "missing-kubectl", "missing-fingerprint", "rm-failure"].includes(scenario));
  });
}
