import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";

for (const outcome of ["success", "custom-labels", "with-monitoring", "with-example", "configure-failure", "existing-cluster"]) {
  test(`kind enrollment uses restricted Kubernetes joining: ${outcome}`, (t) => {
    const dir = mkdtempSync(join(tmpdir(), "oncall-kind-join-"));
    t.after(() => rmSync(dir, { recursive: true, force: true }));
    const stub = `#!${process.execPath}
const fs=require('node:fs'),p=require('node:path'),a=process.argv.slice(2),tool=p.basename(process.argv[1]),dir=process.env.ONCALL_TEST_DIR;
fs.appendFileSync(p.join(dir,'calls'),JSON.stringify({tool,args:a,kubeconfig:process.env.KUBECONFIG})+'\\n');
if(tool==='kind'&&a[0]==='get'&&process.env.ONCALL_OUTCOME==='existing-cluster') console.log('selected-cluster');
if(tool==='kind'&&a[0]==='create') fs.writeFileSync(a[a.indexOf('--kubeconfig')+1], 'test kubeconfig');
if(tool==='tctl') {
 if(a.includes('add')||a.includes('--force')||!a.includes('configure-kube')||!a.includes('--join-with=jwks'))process.exit(90);
 if(a[a.indexOf('--service-account')+1]!=='oncall-teleport'||a[a.indexOf('--namespace')+1]!=='teleport-agent')process.exit(91);
 if(a[a.indexOf('--context')+1]!=='kind-selected-cluster')process.exit(92);
 if(process.env.ONCALL_OUTCOME==='configure-failure')process.exit(9);
 fs.writeFileSync(a[a.indexOf('--out')+1],JSON.stringify({joinParams:{method:'kubernetes',tokenName:a[a.indexOf('--token-name')+1]},teleportClusterName:'auth-cluster-different-from-proxy'}));
}
if(tool==='helm'&&a.includes('upgrade')&&a.includes('teleport/teleport-kube-agent')) {
 const values=JSON.parse(fs.readFileSync(a[a.indexOf('-f')+1],'utf8'));
 if(values.authToken||values.joinParams.method!=='kubernetes'||values.teleportClusterName!=='auth-cluster-different-from-proxy')process.exit(93);
}
`;
    for (const tool of ["kind", "kubectl", "tctl", "helm"]) writeFileSync(join(dir, tool), stub, { mode: 0o755 });
    const result = spawnSync("bash", ["scripts/kind-up.sh"], {
      env: { ...process.env, PATH: `${dir}:${process.env.PATH}`, ONCALL_TEST_DIR: dir, ONCALL_OUTCOME: outcome,
        CR_PROXY: "proxy.example.com:443", CR_KUBE_CLUSTER: "selected-cluster", CR_KIND_STATE_DIR: join(dir, "state"), CR_KUBE_JOIN_TOKEN_NAME: "selected-policy",
        CR_KIND_MONITORING: ["with-monitoring", "with-example"].includes(outcome) ? "1" : "0",
        CR_KIND_EXAMPLE: outcome === "with-example" ? undefined : "0",
        CR_KUBE_WRITE_GROUP: "", CR_EXAMPLE_NAMESPACE: "example-workload", CR_EXAMPLE_DEPLOYMENT: "web",
        CR_KUBE_LABELS: outcome === "custom-labels" ? JSON.stringify({ team: "platform", environment: "local" }) : "" }, encoding: "utf8",
    });
    assert.equal(result.status, ["success", "custom-labels", "with-monitoring", "with-example"].includes(outcome) ? 0 : outcome === "configure-failure" ? 9 : 1, result.stderr);
    const calls = readFileSync(join(dir, "calls"), "utf8").trim().split("\n").map(JSON.parse);
    const install = calls.find(c => c.tool === "helm" && c.args.includes("teleport/teleport-kube-agent"));
    if (["success", "custom-labels", "with-monitoring", "with-example"].includes(outcome)) {
      assert.ok(install);
      assert.equal(calls.some(c => c.tool === "kubectl" && c.args.includes("create") && !c.args.includes("namespace")), false, "no access bindings are assumed");
      assert.equal(calls.some(c => c.tool === "kubectl" && c.args.includes("scale")), outcome === "with-example");
      const monitoring = calls.find(c => c.tool === "helm" && c.args.includes("prometheus-community/kube-prometheus-stack"));
      assert.equal(Boolean(monitoring), ["with-monitoring", "with-example"].includes(outcome));
      if (monitoring) assert.equal(monitoring.args[monitoring.args.indexOf("--kube-context") + 1], "kind-selected-cluster");
      const configure = calls.find(c => c.tool === "tctl");
      assert.equal(configure.args[configure.args.indexOf("--type") + 1], "kube");
      if (outcome === "custom-labels") {
        const labels = install.args[install.args.indexOf("--set-json") + 1];
        assert.deepEqual(JSON.parse(labels.slice("labels=".length)), { team: "platform", environment: "local" });
      } else assert.equal(install.args.some(arg => arg.startsWith("labels=")), false, "no label selector is required");
      assert.equal(install.kubeconfig, join(dir, "state/kubeconfig"));
      assert.match(result.stdout, /tokens rm selected-policy/);
    } else assert.equal(install, undefined, "enrollment must stop on configuration failure");
    if (outcome === "existing-cluster") assert.equal(calls.some(c => c.tool === "tctl"), false);
  });
}
