import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";

for (const outcome of ["success", "explicit-group", "helm-failure", "missing-cluster"]) {
  test(`development monitoring targets only the chosen cluster: ${outcome}`, (t) => {
    const dir = mkdtempSync(join(tmpdir(), "oncall-monitoring-"));
    t.after(() => rmSync(dir, { recursive: true, force: true }));
    if (outcome !== "missing-cluster") writeFileSync(join(dir, "kubeconfig"), "test config");
    const stub = `#!${process.execPath}
const fs = require('node:fs'), path = require('node:path'), args = process.argv.slice(2), tool = path.basename(process.argv[1]);
const stdin = args.includes('apply') ? fs.readFileSync(0, 'utf8') : '';
fs.appendFileSync(process.env.ONCALL_TEST_CALLS, JSON.stringify({tool,args,stdin})+'\\n');
if(tool==='helm'&&args.includes('upgrade')&&process.env.ONCALL_TEST_FAILURE==='1')process.exit(19);
if(tool==='kubectl'&&args.includes('create'))console.log(JSON.stringify({args}));
`;
    for (const tool of ["kubectl", "helm"]) writeFileSync(join(dir, tool), stub, { mode: 0o755 });
    const callsPath = join(dir, "calls");
    const result = spawnSync("bash", ["scripts/monitoring-up.sh"], {
      env: {
        ...process.env, PATH: `${dir}:${process.env.PATH}`, CR_KUBE_CLUSTER: "chosen-cluster", CR_KIND_STATE_DIR: dir,
        CR_KUBE_READ_GROUP: outcome === "explicit-group" ? "tenant-read-group" : "",
        CR_MONITORING_NAMESPACE: "chosen-monitoring", CR_MONITORING_RELEASE: "chosen-monitoring",
        CR_MONITORING_CHART_VERSION: "92.14.1", ONCALL_TEST_CALLS: callsPath, ONCALL_TEST_FAILURE: outcome === "helm-failure" ? "1" : "0",
      }, encoding: "utf8",
    });
    assert.equal(result.status, outcome === "missing-cluster" ? 1 : outcome === "helm-failure" ? 19 : 0, result.stderr);
    if (outcome === "missing-cluster") { assert.match(result.stderr, /run scripts\/kind-up.sh first/); return; }
    const calls = readFileSync(callsPath, "utf8").trim().split("\n").map(JSON.parse);
    for (const call of calls) {
      if (call.tool === "kubectl" || call.args.includes("upgrade")) {
        const contextFlag = call.tool === "helm" ? "--kube-context" : "--context";
        assert.equal(call.args[call.args.indexOf(contextFlag) + 1], "kind-chosen-cluster");
        assert.equal(call.args[call.args.indexOf("--kubeconfig") + 1], join(dir, "kubeconfig"));
      }
    }
    const install = calls.find(call => call.tool === "helm" && call.args.includes("upgrade"));
    assert.ok(install.args.includes("prometheus-community/kube-prometheus-stack"));
    assert.ok(install.args.includes("prometheus.prometheusSpec.externalLabels.cluster=chosen-cluster"));
    assert.ok(install.args.includes("grafana.enabled=false"));
    const grants = calls.filter(call => call.tool === "kubectl" && call.args.includes("create"));
    if (outcome === "explicit-group") {
      assert.equal(grants.length, 3);
      assert.ok(grants.some(call => call.args.includes("--clusterrole=view") && call.args.includes("tenant-read-group")));
      const proxyRole = grants.find(call => call.args.includes("role"));
      assert.ok(proxyRole.args.includes("--verb=get"));
      assert.ok(proxyRole.args.includes("--resource=services/proxy"));
      assert.ok(proxyRole.args.includes("--resource-name=alertmanager-operated:9093"));
      for (const apply of calls.filter(call => call.args.includes("apply"))) assert.ok(JSON.parse(apply.stdin).args.includes("create"));
    } else assert.deepEqual(grants, [], "monitoring must not invent a tenant group or grant access after installation fails");
    if (outcome === "helm-failure") assert.equal(calls.some(call => call.args.includes("wait")), false);
    else assert.match(result.stdout, /chosen-monitoring\/alertmanager-operated:9093/);
  });
}
