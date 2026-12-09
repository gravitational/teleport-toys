import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";

for (const outcome of ["success", "owned-resources", "explicit-group", "rerun-without-group", "audited-fault", "audited-denied", "unrelated-resource", "unhealthy", "http-failure", "missing-cluster", "invalid-name"]) {
  test(`development example scopes the fault and validates its baseline: ${outcome}`, (t) => {
    const dir = mkdtempSync(join(tmpdir(), "oncall-example-"));
    t.after(() => rmSync(dir, { recursive: true, force: true }));
    if (outcome !== "missing-cluster") writeFileSync(join(dir, "kubeconfig"), "test config");
    writeFileSync(join(dir, "kubectl"), `#!${process.execPath}
const fs = require('node:fs'), args = process.argv.slice(2), outcome = process.env.ONCALL_TEST_OUTCOME;
fs.appendFileSync(process.env.ONCALL_TEST_CALLS, JSON.stringify(args)+'\\n');
if(args.includes('apply')) fs.copyFileSync(args[args.indexOf('-f')+1], process.env.ONCALL_TEST_CALLS+'-applied');
if(args.includes('get') && args.includes('-f')) {
 const labels = outcome === 'owned-resources' ? {'app.kubernetes.io/part-of':'oncall-change-example'} : {owner:'someone-else'};
 console.log(JSON.stringify({items:['owned-resources','unrelated-resource'].includes(outcome) ? [{kind:'Deployment',metadata:{namespace:'chosen-workload',name:'chosen-web',labels}}] : []}));
}
if(args.includes('rollout') && outcome === 'unhealthy') process.exit(17);
if(args.includes('--raw') && outcome === 'http-failure') process.exit(18);
`, { mode: 0o755 });
    writeFileSync(join(dir, "tsh"), `#!${process.execPath}
const fs = require('node:fs'), args = process.argv.slice(2);
fs.appendFileSync(process.env.ONCALL_TEST_TSH_CALLS, JSON.stringify(args)+'\\n');
if(process.env.ONCALL_TEST_OUTCOME === 'audited-denied') process.exit(23);
`, { mode: 0o755 });
    const callsPath = join(dir, "calls");
    if (outcome === "rerun-without-group") {
      const previous = spawnSync(process.execPath, ["scripts/example-resources.mjs"], { encoding: "utf8", env: {
        ...process.env, CR_EXAMPLE_NAMESPACE: "chosen-workload", CR_EXAMPLE_DEPLOYMENT: "chosen-web",
        CR_MONITORING_NAMESPACE: "chosen-monitoring", CR_MONITORING_RELEASE: "chosen-release", CR_KUBE_WRITE_GROUP: "previously-selected-group",
      } });
      assert.equal(previous.status, 0, previous.stderr);
      writeFileSync(join(dir, "example-resources.json"), previous.stdout, { mode: 0o600 });
    }
    const result = spawnSync("bash", ["scripts/example-up.sh"], {
      env: { ...process.env, PATH: `${dir}:${process.env.PATH}`, CR_KUBE_CLUSTER: "chosen-cluster", CR_KIND_STATE_DIR: dir,
        CR_EXAMPLE_NAMESPACE: outcome === "invalid-name" ? 'bad"namespace' : "chosen-workload", CR_EXAMPLE_DEPLOYMENT: "chosen-web",
        CR_MONITORING_NAMESPACE: "chosen-monitoring", CR_MONITORING_RELEASE: "chosen-release",
        CR_KUBE_WRITE_GROUP: outcome === "explicit-group" ? "tenant-approved-group" : "",
        CR_PROXY: "teleport.example.com:443", CR_EXAMPLE_FAULT_VIA_TELEPORT: outcome.startsWith("audited-") ? "1" : "0",
        ONCALL_TEST_OUTCOME: outcome, ONCALL_TEST_CALLS: callsPath, ONCALL_TEST_TSH_CALLS: join(dir, 'tsh-calls') }, encoding: "utf8",
    });
    assert.equal(result.status, ["success", "owned-resources", "explicit-group", "rerun-without-group", "audited-fault"].includes(outcome) ? 0 : outcome === "unhealthy" ? 17 : outcome === "http-failure" ? 18 : outcome === "audited-denied" ? 23 : 1, result.stderr);
    if (["missing-cluster", "invalid-name"].includes(outcome)) {
      assert.match(result.stderr, outcome === "missing-cluster" ? /run scripts\/kind-up.sh first/ : /Invalid example resource name/);
      return;
    }
    const calls = readFileSync(callsPath, "utf8").trim().split("\n").map(JSON.parse);
    for (const args of calls) {
      assert.equal(args[args.indexOf("--context") + 1], "kind-chosen-cluster");
      assert.equal(args[args.indexOf("--kubeconfig") + 1], join(dir, "kubeconfig"));
    }
    const scale = calls.find(args => args.includes("scale"));
    if (outcome === "unrelated-resource") {
      assert.match(result.stderr, /Refusing to overwrite unrelated Deployment/);
      assert.equal(calls.some(args => args.includes("apply") || args.includes("create") || args.includes("scale")), false);
      return;
    }
    const manifest = JSON.parse(readFileSync(join(dir, "example-resources.json"), "utf8"));
    assert.equal(statSync(join(dir, "example-resources.json")).mode & 0o777, 0o600);
    assert.equal(manifest.items.some(item => item.kind === "Namespace"), false, "cleanup must preserve a preexisting namespace");
    const deployment = manifest.items.find(item => item.kind === "Deployment");
    assert.equal(deployment.metadata.namespace, "chosen-workload");
    assert.equal(deployment.spec.replicas, 2);
    assert.equal(deployment.metadata.annotations["oncall.beams.run/expected-replicas"], "2");
    const rule = manifest.items.find(item => item.kind === "PrometheusRule");
    assert.equal(rule.metadata.namespace, "chosen-monitoring");
    assert.equal(rule.metadata.labels.release, "chosen-release");
    assert.equal(rule.spec.groups[0].rules[0].expr, 'max by (namespace, deployment) (kube_deployment_status_replicas_available{namespace="chosen-workload",deployment="chosen-web"}) < 2');
    const binding = manifest.items.find(item => item.kind === "RoleBinding");
    if (["explicit-group", "rerun-without-group"].includes(outcome)) {
      assert.equal(binding.subjects[0].name, outcome === "explicit-group" ? "tenant-approved-group" : "previously-selected-group");
      const role = manifest.items.find(item => item.kind === "Role");
      assert.deepEqual(role.rules[0].resourceNames, ["chosen-web"]);
      assert.deepEqual(role.rules[0].resources, ["deployments", "deployments/scale"]);
      if (outcome === "rerun-without-group") {
        const applied = JSON.parse(readFileSync(callsPath + "-applied", "utf8"));
        assert.equal(applied.items.some(item => ["Role", "RoleBinding"].includes(item.kind)), false, "preserve old RBAC for cleanup without reapplying it");
      }
    } else assert.equal(binding, undefined, "never invent a write group");
    if (outcome.startsWith("audited-")) {
      assert.equal(scale, undefined, "never fall back to the local administrator connection");
      const args = JSON.parse(readFileSync(join(dir, 'tsh-calls'), 'utf8').trim());
      assert.deepEqual(args, ['--proxy', 'teleport.example.com:443', 'proxy', 'kube', 'chosen-cluster', '--exec-cmd=kubectl', '--exec-arg=--namespace=chosen-workload', '--exec-arg=scale', '--exec-arg=deployment/chosen-web', '--exec-arg=--current-replicas=2', '--exec-arg=--replicas=0']);
      if (outcome === 'audited-fault') assert.match(result.stdout, /audit log can record the active identity/);
    } else if (["unhealthy", "http-failure"].includes(outcome)) assert.equal(scale, undefined, "failed baseline must prevent fault injection");
    else {
      assert.ok(scale.includes("deployment/chosen-web"));
      assert.ok(scale.includes("--current-replicas=2"));
      assert.ok(scale.includes("--replicas=0"));
      const httpIndex = calls.findIndex(args => args.includes("--raw"));
      assert.equal(calls[httpIndex][calls[httpIndex].indexOf("--raw") + 1], "/api/v1/namespaces/chosen-workload/services/chosen-web:80/proxy/");
      assert.ok(calls.indexOf(scale) > httpIndex);
      assert.match(result.stdout, /OncallExampleWebUnavailable/);
      assert.match(result.stdout, /delete -f/);
    }
  });
}
