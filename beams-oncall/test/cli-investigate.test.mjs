import assert from "node:assert/strict";
import { mkdtempSync, mkdirSync, writeFileSync, readFileSync, readdirSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";
import { run } from "../shared/teleport.ts";
import { profileStateDir } from "../shared/settings.ts";

for (const scenario of ["retain", "cleanup", "setup-failure", "agent-failure"]) {
  test(`investigate CLI collects artifacts and scopes cleanup: ${scenario}`, async (t) => {
    const dir = mkdtempSync(join(tmpdir(), "oncall-investigation-cli-"));
    t.after(() => rmSync(dir, { recursive: true, force: true }));
    const project = join(dir, "project");
    const home = join(dir, "home");
    mkdirSync(home);
    // Bundling has separate checks. These fixture files exercise the real archive,
    // transport orchestration, artifact collection, and CLI output without a beam.
    for (const file of ["dist/investigate.mjs", "dist/submit-beam.mjs", "dist/plan-runner.mjs", "investigator/bootstrap-investigate.sh", "investigator/run-investigate.sh", "investigator/prompt.md", "runbooks/_default.md", "plan-runner/bootstrap.sh", "plan-runner/invoke.sh", "investigator/submit-cr.sh"]) {
      mkdirSync(dirname(join(project, file)), { recursive: true });
      writeFileSync(join(project, file), "fixture\n");
    }
    const alert = join(dir, "alert.json");
    writeFileSync(alert, JSON.stringify({ labels: { alertname: "TestAlert" } }));
    writeFileSync(join(dir, "npm"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    const uuid = "00000000-0000-4000-8000-000000000002";
    writeFileSync(join(dir, "tsh"), `#!${process.execPath}
const fs = require('node:fs'), path = require('node:path');
const args = process.argv.slice(2), dir = ${JSON.stringify(dir)}, scenario = ${JSON.stringify(scenario)}, uuid = ${JSON.stringify(uuid)};
fs.appendFileSync(path.join(dir, 'calls'), JSON.stringify(args) + '\\n');
if (args[2] === 'status') { console.log(JSON.stringify({active:{username:'operator@example.com'}})); }
else if (args[2] !== 'beams') process.exit(90);
else if (args[3] === 'add') console.log(JSON.stringify({id:'investigator-beam',uuid}));
else if (args[3] === 'rm') { if(args[4] !== uuid) process.exit(91); }
else if (args[3] === 'scp') {
 if(args[4].startsWith(uuid + ':')) fs.copyFileSync(${JSON.stringify(join(process.cwd(), "examples/change-request.yaml"))}, args[5]);
}
else if (args[3] === 'exec') {
 const cmd = args.slice(args.indexOf('--') + 1);
 if(args[4] !== uuid && !(args[4] === 'investigator-beam' && cmd[0] === 'true')) process.exit(92);
 if(cmd[0] === 'tsh') console.log(JSON.stringify({active:{username:'native-investigator'}}));
 else if(cmd[0] === 'node') console.log(JSON.stringify({result:scenario === 'agent-failure' ? {outcome:'failed',error:'model could not finish'} : {outcome:'drafted',summary:'Scale api'},exit:null}));
 else if(cmd[0] === 'bash' && scenario === 'setup-failure') { console.error('Kubernetes access denied'); process.exit(7); }
 else if(cmd[0] === 'beamctl' && cmd[1] === 'logs') console.log('native investigation log');
 else if(!['true','tar','rm','bash','beamctl'].includes(cmd[0])) process.exit(93);
}
else process.exit(94);
`, { mode: 0o755 });
    const result = await run([process.execPath, "--import", "tsx", "cli/oncall.ts", "investigate", alert, ...(scenario === "cleanup" ? ["--cleanup"] : [])], {
      env: { ...process.env, HOME: home, PATH: `${dir}:${process.env.PATH}`, ONCALL_PROJECT_DIR: project,
        ONCALLRC: "/nonexistent-oncall-config", CR_PROXY: "teleport.example.com:443", CR_KUBE_CLUSTER: "selected-cluster", CR_MODEL: "anthropic/test-model" },
      echo: false, timeoutMs: 15_000,
    });
    const calls = readFileSync(join(dir, "calls"), "utf8").trim().split("\n").map(JSON.parse);
    const removals = calls.filter((argv) => argv[3] === "rm");
    if (["retain", "cleanup"].includes(scenario)) {
      assert.equal(result.code, 0, result.stderr);
      assert.match(result.stdout, /Saved draft:/);
      assert.ok(readdirSync(profileStateDir("teleport.example.com:443", join(home, ".oncall"))).some((file) => file.startsWith("investigation-") && file.endsWith("-cr.yaml")));
      if (scenario === "retain") assert.match(result.stdout, /submit .* --parent investigator-beam/);
      else {
        assert.doesNotMatch(result.stdout, /--parent investigator-beam|Beam retained:/);
        assert.match(result.stdout, /submit .* --cluster selected-cluster/);
      }
    } else {
      assert.equal(result.code, 1);
      if (scenario === "agent-failure") assert.match(result.stderr, /retained for inspection/);
      else {
        assert.match(result.stderr, /could not prepare read access to Kubernetes cluster selected-cluster/);
        assert.match(result.stderr, /current standing roles.*cached login/s);
        assert.match(result.stderr, /Kubernetes access denied/);
      }
    }
    assert.equal(removals.length, ["cleanup", "setup-failure"].includes(scenario) ? 1 : 0);
    assert.ok(removals.every((argv) => argv[4] === uuid));
    assert.equal(calls.some((argv) => argv.includes("publish")), false);
    assert.equal(calls.some((argv) => argv.includes("start")), scenario !== "setup-failure");
  });
}
