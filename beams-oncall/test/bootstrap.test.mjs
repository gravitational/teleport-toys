import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { parse, parseAllDocuments } from "yaml";

for (const kind of ["executor", "investigator", "phase"]) for (const arch of ["amd64", "arm64"]) {
  test(`${kind} refuses a kubectl download with a mismatched pinned checksum (${arch})`, (t) => {
    const dir = mkdtempSync(join(tmpdir(), "oncall-download-"));
    t.after(() => rmSync(dir, { recursive: true, force: true }));
    const bin = join(dir, "bin"), beamHome = join(dir, "beam"), tools = join(dir, "tools");
    mkdirSync(bin); mkdirSync(tools);
    for (const tool of ["mkdir", "chmod", "mv", "rm"]) symlinkSync(`/bin/${tool}`, join(bin, tool));
    symlinkSync("/usr/bin/mktemp", join(bin, "mktemp"));
    writeFileSync(join(bin, "dpkg"), `#!${process.execPath}\nconsole.log(${JSON.stringify(arch)});\n`, { mode: 0o755 });
    writeFileSync(join(bin, "curl"), `#!${process.execPath}
const fs = require('node:fs'), a = process.argv.slice(2);
fs.writeFileSync(${JSON.stringify(join(dir, "url"))}, a.find(arg => arg.startsWith('https:')));
fs.writeFileSync(a[a.indexOf('-o')+1], 'tampered kubectl download');
`, { mode: 0o755 });
    writeFileSync(join(bin, "sha256sum"), `#!${process.execPath}
const fs = require('node:fs'), {createHash} = require('node:crypto');
const input = fs.readFileSync(0,'utf8'), [expected,file] = input.trim().split(/\\s+/);
fs.writeFileSync(${JSON.stringify(join(dir, "checked-hash"))}, expected);
const actual = createHash('sha256').update(fs.readFileSync(file)).digest('hex');
process.exit(actual === expected ? 0 : 1);
`, { mode: 0o755 });
    writeFileSync(join(bin, "apt-get"), "#!/bin/sh\nexit 0\n", { mode: 0o755 });
    writeFileSync(join(bin, "tsh"), `#!${process.execPath}\nrequire('node:fs').writeFileSync(${JSON.stringify(join(dir, "tsh-called"))},'unexpected'); process.exit(99);\n`, { mode: 0o755 });
    const source = kind === "phase"
      ? parse(readFileSync("phase.yaml", "utf8")).commands[0].shell
      : readFileSync(kind === "executor" ? "plan-runner/bootstrap.sh" : "investigator/bootstrap-investigate.sh", "utf8");
    const script = join(dir, "bootstrap.sh");
    writeFileSync(script, source.replaceAll("/home/beams", beamHome).replaceAll("/usr/local/bin", tools));
    const result = spawnSync("/bin/bash", [script, "teleport.example.com:443", "selected", "write"], {
      env: { PATH: bin, TELEPORT_LOGIN_AGENT_DIR: "/test/native-signer" }, encoding: "utf8",
    });
    assert.equal(result.status, 1, result.stderr);
    assert.equal(readFileSync(join(dir, "checked-hash"), "utf8"), arch === "amd64"
      ? "8791ec7c8966b61420d55103a5fb948de9f0ca3d7306d789734975ad9704bdb0"
      : "3abb0c2d7121e1833831f56fd857a93de386e76d14b64baf86220d0afe495209");
    assert.equal(readFileSync(join(dir, "url"), "utf8"), `https://dl.k8s.io/release/v1.31.14/bin/linux/${arch}/kubectl`);
    assert.equal(existsSync(join(kind === "phase" ? tools : join(beamHome, "bin"), "kubectl")), false);
    assert.equal(existsSync(join(dir, "tsh-called")), false, "a failed download must stop before any workload access");
  });
}

test("example roles expose no blanket request reasons and separate reviewers from submitters", () => {
  const roles = parseAllDocuments(readFileSync("teleport/roles.yaml", "utf8")).map(doc => doc.toJS());
  assert.ok(roles.every(role => !(role.spec.allow.rules ?? []).some(rule => rule.resources.includes("access_request"))));
  const reviewer = roles.find(role => role.metadata.name === "YOUR_REVIEWER_ROLE");
  assert.equal(reviewer.spec.allow.review_requests.where, '!contains(reviewer.roles, "YOUR_READ_ROLE") && !contains(reviewer.roles, "YOUR_WRITE_ROLE")');
});
