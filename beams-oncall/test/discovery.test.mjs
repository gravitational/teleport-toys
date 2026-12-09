import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { setupDiscovery } from "../cli/discovery.ts";

test("setup discovers only accessible Alertmanager APIs and the selected proxy's clusters and models", async (t) => {
  const dir = mkdtempSync(join(tmpdir(), "oncall-discovery-"));
  const previous = process.env.PATH;
  t.after(() => { process.env.PATH = previous; rmSync(dir, { recursive: true, force: true }); });
  const calls = join(dir, "calls");
  writeFileSync(join(dir, "tsh"), `#!${process.execPath}
const fs = require('node:fs'), a = process.argv.slice(2);
fs.appendFileSync(${JSON.stringify(calls)}, JSON.stringify(a)+'\\n');
if(a[2]==='kube' && a[3]==='ls') console.log(JSON.stringify([{kube_cluster_name:'cluster-b'},{kube_cluster_name:'cluster-a'},{kube_cluster_name:'cluster-b'}]));
else if(a[2]==='apps') console.log(JSON.stringify([
 {sub_kind:'llm',spec:{inference:{format:'anthropic',models:[{name:'tenant-model',provider_name:'vendor.tenant-model'},{name:'vendor.tenant-model'}]}}},
 {sub_kind:'llm',spec:{inference:{format:'openai',models:[{name:'other-model'}]}}},
 {sub_kind:'llm',spec:{inference:{format:'unsupported',models:[{name:'ignored'}]}}},
 {sub_kind:'web',spec:{inference:{format:'openai',models:[{name:'ignored'}]}}}
]));
else if(a.includes('--exec-arg=services')) console.log(JSON.stringify({items:[
 {metadata:{name:'alertmanager-operated',namespace:'ops'},spec:{ports:[{name:'http-web',port:9093},{name:'tcp-mesh',port:9094}]}},
 {metadata:{name:'other-alertmanager',namespace:'ops'},spec:{ports:[{name:'http',port:8080}]}},
 {metadata:{name:'random',namespace:'ops'},spec:{ports:[{name:'http',port:9093}]}}
]}));
else if(a.some(v=>v.includes('/services/alertmanager-operated:9093/'))) console.log('[]');
else process.exit(1);
`, { mode: 0o755 });
  process.env.PATH = `${dir}:${previous}`;
  assert.deepEqual((await setupDiscovery.clusters('teleport.example.com:443')).values, ['cluster-a', 'cluster-b']);
  assert.deepEqual((await setupDiscovery.alertmanagers('teleport.example.com:443', 'cluster-b')).values, ['ops/alertmanager-operated:9093']);
  assert.deepEqual((await setupDiscovery.models('teleport.example.com:443')).values, ['anthropic/tenant-model', 'openai/other-model']);
  const recorded = readFileSync(calls, 'utf8').trim().split('\n').map(JSON.parse);
  assert.ok(recorded.every(args => args[0] === '--proxy' && args[1] === 'teleport.example.com:443'));
  const probes = recorded.filter(args => args.includes('--exec-arg=--raw'));
  assert.equal(probes.length, 2, 'probe only candidate web ports');
  assert.ok(probes.every(args => args.includes('cluster-b')));
});

test("discovery reports unavailable tools instead of guessing or throwing", async (t) => {
  const dir = mkdtempSync(join(tmpdir(), "oncall-discovery-error-"));
  const previous = process.env.PATH;
  t.after(() => { process.env.PATH = previous; rmSync(dir, { recursive: true, force: true }); });
  writeFileSync(join(dir, 'tsh'), '#!/bin/sh\nexit 1\n', { mode: 0o755 });
  process.env.PATH = `${dir}:${previous}`;
  for (const result of [await setupDiscovery.clusters('teleport.example.com:443'), await setupDiscovery.alertmanagers('teleport.example.com:443', 'selected'), await setupDiscovery.models('teleport.example.com:443')]) {
    assert.deepEqual(result.values, []);
    assert.ok(result.error);
  }
});
