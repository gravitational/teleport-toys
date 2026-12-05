import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { parse, parseAllDocuments } from "yaml";

function stubTools(t) {
  const dir = mkdtempSync(join(tmpdir(), "oncall-tools-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const bin = join(dir, "bin");
  mkdirSync(bin);
  for (const tool of ["bash", "mkdir", "rm", "install", "mktemp", "cat", "grep", "head"]) {
    const path = ["/bin", "/usr/bin"].map((root) => join(root, tool)).find(existsSync);
    symlinkSync(path, join(bin, tool));
  }
  writeFileSync(join(bin, "tsh"), `#!${process.execPath}\nrequire('node:fs').writeFileSync(${JSON.stringify(join(dir, "tsh-called"))},'unexpected'); process.exit(99);\n`, { mode: 0o755 });
  return { dir, bin };
}

for (const outcome of ["verified", "tampered"]) for (const arch of ["amd64", "arm64"]) {
  test(`phase installs stable kubectl only when its published checksum matches: ${outcome} (${arch})`, (t) => {
    const { dir, bin } = stubTools(t);
    const tools = join(dir, "tools");
    mkdirSync(tools);
    const binary = "#!/bin/sh\necho kubectl-client\n";
    writeFileSync(join(bin, "dpkg"), `#!${process.execPath}\nconsole.log(${JSON.stringify(arch)});\n`, { mode: 0o755 });
    writeFileSync(join(bin, "curl"), `#!${process.execPath}
const fs = require('node:fs'), a = process.argv.slice(2), url = a.find(arg => arg.startsWith('https:'));
fs.appendFileSync(${JSON.stringify(join(dir, "urls"))}, url + '\\n');
if (url.endsWith('/stable.txt')) process.stdout.write('v1.99.0');
else if (url.endsWith('.sha256')) process.stdout.write(${JSON.stringify(outcome)} === 'verified' ? require('node:crypto').createHash('sha256').update(${JSON.stringify(binary)}).digest('hex') : 'f'.repeat(64));
else fs.writeFileSync(a[a.indexOf('-o')+1], ${JSON.stringify(binary)});
`, { mode: 0o755 });
    writeFileSync(join(bin, "sha256sum"), `#!${process.execPath}
const fs = require('node:fs'), {createHash} = require('node:crypto');
const [expected, file] = fs.readFileSync(0,'utf8').trim().split(/\\s+/);
process.exit(createHash('sha256').update(fs.readFileSync(file)).digest('hex') === expected ? 0 : 1);
`, { mode: 0o755 });
    const script = join(dir, "phase.sh");
    writeFileSync(script, parse(readFileSync("phase.yaml", "utf8")).commands[0].shell.replaceAll("/usr/local/bin", tools));
    const result = spawnSync("/bin/bash", [script], { env: { PATH: `${tools}:${bin}` }, encoding: "utf8" });
    const kubectl = `https://dl.k8s.io/release/v1.99.0/bin/linux/${arch}/kubectl`;
    assert.deepEqual(readFileSync(join(dir, "urls"), "utf8").trim().split("\n"), ["https://dl.k8s.io/release/stable.txt", kubectl, `${kubectl}.sha256`]);
    if (outcome === "verified") {
      assert.equal(result.status, 0, result.stderr);
      assert.match(result.stdout, /kubectl-client/);
    } else {
      assert.notEqual(result.status, 0);
      assert.equal(existsSync(join(tools, "kubectl")), false);
    }
  });
}

for (const kind of ["executor", "investigator"]) test(`${kind} bootstrap stops before any Teleport call when kubectl is missing`, (t) => {
  const { dir, bin } = stubTools(t);
  const source = readFileSync(kind === "executor" ? "plan-runner/bootstrap.sh" : "investigator/bootstrap-investigate.sh", "utf8");
  const script = join(dir, "bootstrap.sh");
  writeFileSync(script, source.replaceAll("/home/beams", join(dir, "beam")));
  const result = spawnSync("/bin/bash", [script, "teleport.example.com:443", "selected", "write"], {
    env: { PATH: bin, TELEPORT_LOGIN_AGENT_DIR: "/test/native-signer" }, encoding: "utf8",
  });
  assert.equal(result.status, 1);
  assert.match(result.stderr, /kubectl not found\. Start beams from the tools phase/);
  assert.equal(existsSync(join(dir, "tsh-called")), false);
});

test("example roles expose no blanket request reasons and separate reviewers from submitters", () => {
  const roles = parseAllDocuments(readFileSync("teleport/roles.yaml", "utf8")).map(doc => doc.toJS());
  assert.deepEqual(roles.map(role => role.metadata.name), ["oncall-reader", "oncall-writer", "oncall-reviewer"]);
  assert.ok(roles.every(role => !(role.spec.allow.rules ?? []).some(rule => rule.resources.includes("access_request"))));
  const [reader, writer, reviewer] = roles;
  assert.deepEqual(reader.spec.allow.request.roles, ["oncall-writer"]);
  assert.deepEqual(reviewer.spec.allow.review_requests.roles, ["oncall-writer"]);
  assert.equal(reviewer.spec.allow.review_requests.where, '!contains(reviewer.roles, "oncall-reader") && !contains(reviewer.roles, "oncall-writer")');
  // The Kubernetes bindings must name the same groups and the demo namespace.
  const bindings = parseAllDocuments(readFileSync("examples/kubernetes-rbac.yaml", "utf8")).map(doc => doc.toJS());
  const groups = bindings.flatMap(item => item.subjects ?? []).map(subject => subject.name);
  assert.deepEqual([...new Set(groups)].sort(), [...reader.spec.allow.kubernetes_groups, ...writer.spec.allow.kubernetes_groups].sort());
  assert.ok(bindings.some(item => item.kind === "Namespace" && item.metadata.name === writer.spec.allow.kubernetes_resources[0].namespace));
});
