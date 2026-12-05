import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";

for (const outcome of ["success", "owned-resources", "rerun", "unrelated-resource", "unhealthy", "http-failure", "login-failed", "invalid-name"]) {
  test(`example fault reaches the cluster through Teleport and validates its baseline: ${outcome}`, (t) => {
    const dir = mkdtempSync(join(tmpdir(), "oncall-example-"));
    t.after(() => rmSync(dir, { recursive: true, force: true }));
    const state = join(dir, ".oncall", "example-chosen-cluster");
    writeFileSync(join(dir, "kubectl"), `#!${process.execPath}
const fs = require('node:fs'), args = process.argv.slice(2), outcome = process.env.ONCALL_TEST_OUTCOME;
fs.appendFileSync(process.env.ONCALL_TEST_CALLS, JSON.stringify({ args, kubeconfig: process.env.KUBECONFIG })+'\\n');
if(args.includes('apply')) fs.copyFileSync(args[args.indexOf('-f')+1], process.env.ONCALL_TEST_CALLS+'-applied');
if(args.includes('get') && args.includes('-f')) {
 const labels = outcome === 'owned-resources' ? {'app.kubernetes.io/part-of':'oncall-change-example'} : {owner:'someone-else'};
 console.log(JSON.stringify({items:['owned-resources','unrelated-resource'].includes(outcome) ? [{kind:'Deployment',metadata:{namespace:'oncall-example',name:'web',labels}}] : []}));
}
if(args.includes('rollout') && outcome === 'unhealthy') process.exit(17);
if(args.includes('--raw') && outcome === 'http-failure') process.exit(18);
`, { mode: 0o755 });
    writeFileSync(join(dir, "tsh"), `#!${process.execPath}
require('node:fs').appendFileSync(process.env.ONCALL_TEST_TSH_CALLS, JSON.stringify(process.argv.slice(2))+'\\n');
if(process.env.ONCALL_TEST_OUTCOME === 'login-failed') process.exit(23);
`, { mode: 0o755 });
    const callsPath = join(dir, "calls"), tshCalls = join(dir, "tsh-calls");
    if (outcome === "rerun") {
      const previous = spawnSync(process.execPath, ["scripts/example-resources.mjs"], { encoding: "utf8", env: { ...process.env, CR_MONITORING_NAMESPACE: "old-monitoring" } });
      assert.equal(previous.status, 0, previous.stderr);
      mkdirSync(state, { recursive: true });
      writeFileSync(join(state, "example-resources.json"), previous.stdout, { mode: 0o600 });
    }
    const env = { ...process.env, HOME: dir, PATH: `${dir}:${process.env.PATH}`, CR_KUBE_CLUSTER: "chosen-cluster",
      CR_MONITORING_NAMESPACE: outcome === "invalid-name" ? 'bad"namespace' : "chosen-monitoring", CR_MONITORING_RELEASE: "chosen-release",
      ONCALL_TEST_OUTCOME: outcome, ONCALL_TEST_CALLS: callsPath, ONCALL_TEST_TSH_CALLS: tshCalls };
    delete env.KUBECONFIG;
    const result = spawnSync("bash", ["scripts/example-up.sh"], { env, encoding: "utf8" });
    const expected = { unhealthy: 17, "http-failure": 18, "login-failed": 23, "invalid-name": 1, "unrelated-resource": 1 };
    assert.equal(result.status, expected[outcome] ?? 0, result.stderr);
    if (outcome === "invalid-name") {
      assert.match(result.stderr, /Invalid monitoring namespace/);
      assert.equal(existsSync(tshCalls), false, "invalid input stops before any Teleport call");
      return;
    }
    assert.deepEqual(readFileSync(tshCalls, "utf8").trim().split("\n").map(JSON.parse), [["kube", "login", "chosen-cluster"]]);
    if (outcome === "login-failed") {
      assert.equal(existsSync(callsPath), false);
      return;
    }
    const calls = readFileSync(callsPath, "utf8").trim().split("\n").map(JSON.parse);
    for (const call of calls) {
      assert.equal(call.kubeconfig, join(state, "kubeconfig"), "kubectl uses the Teleport kubeconfig, never the caller's own");
      assert.equal(call.args.some(arg => arg === "--kubeconfig" || arg === "--context"), false);
    }
    const scale = calls.find(call => call.args.includes("scale"))?.args;
    if (outcome === "unrelated-resource") {
      assert.match(result.stderr, /Refusing to overwrite unrelated Deployment/);
      assert.equal(calls.some(call => call.args.includes("apply") || call.args.includes("create") || call.args.includes("scale")), false);
      return;
    }
    const manifest = JSON.parse(readFileSync(join(state, "example-resources.json"), "utf8"));
    assert.equal(statSync(join(state, "example-resources.json")).mode & 0o777, 0o600);
    assert.equal(manifest.items.some(item => item.kind === "Namespace"), false, "cleanup must preserve a preexisting namespace");
    assert.equal(manifest.items.some(item => ["Role", "RoleBinding"].includes(item.kind)), false, "the demo creates no RBAC");
    const deployment = manifest.items.find(item => item.kind === "Deployment");
    assert.equal(deployment.metadata.namespace, "oncall-example");
    assert.equal(deployment.spec.replicas, 2);
    assert.equal(deployment.metadata.annotations["oncall.beams.run/expected-replicas"], "2");
    const rules = manifest.items.filter(item => item.kind === "PrometheusRule");
    assert.deepEqual(rules.map(rule => rule.metadata.namespace), outcome === "rerun" ? ["chosen-monitoring", "old-monitoring"] : ["chosen-monitoring"]);
    assert.equal(rules[0].metadata.labels.release, "chosen-release");
    assert.equal(rules[0].spec.groups[0].rules[0].expr, 'max by (namespace, deployment) (kube_deployment_status_replicas_available{namespace="oncall-example",deployment="web"}) < 2');
    if (outcome === "rerun") {
      const applied = JSON.parse(readFileSync(callsPath + "-applied", "utf8"));
      assert.deepEqual(applied.items.filter(item => item.kind === "PrometheusRule").map(rule => rule.metadata.namespace), ["chosen-monitoring"], "old resources stay listed for cleanup without being reapplied");
    }
    if (["unhealthy", "http-failure"].includes(outcome)) {
      assert.equal(scale, undefined, "failed baseline must prevent fault injection");
      return;
    }
    assert.ok(scale.includes("deployment/web"));
    assert.ok(scale.includes("--current-replicas=2"));
    assert.ok(scale.includes("--replicas=0"));
    const httpIndex = calls.findIndex(call => call.args.includes("--raw"));
    assert.equal(calls[httpIndex].args[calls[httpIndex].args.indexOf("--raw") + 1], "/api/v1/namespaces/oncall-example/services/web:80/proxy/");
    assert.ok(calls.findIndex(call => call.args.includes("scale")) > httpIndex);
    assert.match(result.stdout, /OncallExampleWebUnavailable/);
    assert.match(result.stdout, /KUBECONFIG=.* kubectl delete -f .*example-resources\.json/);
  });
}
