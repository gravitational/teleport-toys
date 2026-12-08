import assert from "node:assert/strict";
import test from "node:test";
import { kubectlVerb, parseCR, reasonPreview, serializeCR, toArgv, validateChangeSemantics, validateCommands } from "../shared/cr.ts";
import { readOnlyKubectl } from "../investigator/kubectl.ts";
import { CRState } from "../plan-runner/state.ts";
import { execCommand, CommandNotStartedError } from "../plan-runner/exec.ts";
import { terminalText, singleLine } from "../shared/text.ts";

const plan = (verify) => ({ kind: "change-request", summary: "Restore web", risk: "low", steps: [{
  name: "scale", run: "kubectl -n workload scale deploy/web --replicas=2",
  rollback: "kubectl -n workload scale deploy/web --replicas=0", verify,
}] });

test("argv rejects expansion rather than replacing reviewed variable text", () => {
  for (const text of ["$NS", "production$_canary", "${NS}", '"$NS"', "$1", "$?", "$$", "${NS:-prod}"]) {
    assert.throws(() => toArgv(`kubectl -n ${text} delete deployments --all`), /variable expansion|shell operator/, text);
  }
  assert.deepEqual(toArgv("kubectl get pods -n '$NS'"), ["kubectl", "get", "pods", "-n", "$NS"]);
  assert.deepEqual(toArgv("kubectl get pods -n \\$NS"), ["kubectl", "get", "pods", "-n", "$NS"]);
});

test("classification consumes global flag values and refuses unknown flag arity", () => {
  assert.equal(kubectlVerb('kubectl --cache-dir get exec -n prod deploy/web -- sh -c "id"'), "exec");
  assert.throws(() => validateChangeSemantics(plan('kubectl --cache-dir get exec -n prod deploy/web -- sh -c "id"')), /verify must be read-only/);
  for (const text of ["--unknown get exec", "--output get exec", "--namespace", "--cache-dir", "-- rollout status"]) {
    assert.throws(() => kubectlVerb(`kubectl ${text}`), /unsupported flag|missing kubectl|subcommand/, text);
  }
  assert.equal(kubectlVerb("kubectl --cache-dir=exec --namespace workload get pods"), "get");
  assert.equal(kubectlVerb("kubectl rollout --namespace workload status deploy/web --timeout=90s"), "rollout status");
});

test("submission rejects native connection overrides in runs, verifies and rollbacks", () => {
  for (const flag of ["-s URL", "-Rs URL", "-As URL", "-fs URL", "-ps URL", "--as_group=system:masters", "--client_certificate=/tmp/cert", "--proxy_url=URL", "--kuberc=/home/beams/x", "--as-user-extra=a=b"]) {
    for (const kind of ["run", "verify", "rollback"]) {
      const cr = plan("kubectl get pods");
      cr.steps[0][kind] = `kubectl get pods ${flag}`;
      assert.throws(() => validateCommands(cr, ["kubectl"]), /overrides|combined/, `${kind}: ${flag}`);
    }
    assert.throws(() => readOnlyKubectl(`get pods ${flag}`), /overrides|combined/, flag);
  }
});

test("plan commands run with kubectl's kuberc file turned off", async () => {
  assert.equal((await execCommand("printenv KUBECTL_KUBERC", { allowedExecutables: ["printenv"] })).stdout, "false\n");
});

test("a flag cannot consume the apparent kubectl option separator", () => {
  for (const command of [
    "annotate ns default x=y --field-manager -- --as=system:admin --as-group=system:masters -s http://127.0.0.1:18082",
    "scale deploy/web --replicas=2 --cache-dir -- --server=http://127.0.0.1:18082 --as=system:admin",
    "scale deploy/web --replicas=2 -n -- --kubeconfig=/tmp/other",
    "patch ns default -p -- --server=http://127.0.0.1:18082",
    "create job smoke --image=busybox --save-config -- curl -s http://web/healthz",
  ]) {
    const cr = plan("kubectl get pods");
    cr.steps[0].run = `kubectl ${command}`;
    assert.throws(() => validateCommands(cr, ["kubectl"]), /ambiguous --/, command);
  }
  for (const command of [
    "create job smoke --image=busybox -- curl -s http://web/healthz",
    "create job smoke -n prod --image=busybox -- curl -s http://web/healthz",
    "create job smoke -nprod -- curl -s http://web/healthz",
    "create job smoke -oyaml -- curl -s http://web/healthz",
    "create job smoke --save-config=true -- curl -s http://web/healthz",
    "patch deploy web -p'{}'",
  ]) {
    const cr = plan("kubectl get pods");
    cr.steps[0].run = `kubectl ${command}`;
    assert.doesNotThrow(() => validateCommands(cr, ["kubectl"]), command);
  }
});

test("the native executor rejects an ambiguous separator before starting kubectl", async () => {
  await assert.rejects(
    execCommand("kubectl annotate ns default x=y --field-manager -- --as=system:admin -s http://127.0.0.1:18082", {
      native: true, kubeCluster: "test", allowedExecutables: ["kubectl"],
    }),
    error => error instanceof CommandNotStartedError && /ambiguous --/.test(error.message),
  );
});

test("investigator refuses URL/file inputs, file templates and local output flags", () => {
  for (const text of [
    "get -f https://attacker.example/x.yaml", "get -f/tmp/plan.yaml", "get --filename=/proc/self/environ",
    "get -k /tmp", "get pods -o go-template-file=/proc/self/environ", "get pods -ogo-template-file=/proc/self/environ",
    "get pods --output=custom-columns-file=/proc/self/environ", "get pods --output=jsonpath-file=/proc/self/environ",
    "get pods --template=/proc/self/environ", "get pods --profile=cpu --profile-output=/tmp/runner.mjs",
    "get pods --profile_output=/tmp/runner.mjs", "get pods --log-file=/tmp/runner.mjs", "get pods --raw=/api",
  ]) assert.throws(() => readOnlyKubectl(text), /not allowed|forbidden|only inline|subcommand/, text);
  for (const text of [
    "-nworkload get pods -o json", "get pods -A -l app=web --field-selector=status.phase=Running",
    "get pods -o jsonpath='{.items[0].metadata.name}'", "logs deploy/web -n workload -f --tail=20 --timestamps",
    "rollout -n workload status deploy/web --timeout=90s", "explain deployment.spec --recursive",
  ]) assert.ok(readOnlyKubectl(text).length, text);
});

for (const fail of [true, false]) test(`reverse rollback skips completed reads after ${fail ? "failure" : "completion"}`, () => {
  const cr = { ...plan(), steps: [plan().steps[0], { name: "read", run: "kubectl get deploy/web" }, {
    name: "image", run: "kubectl set image deploy/web web=nginx:1.28", rollback: "kubectl set image deploy/web web=nginx:1.27",
  }] };
  validateChangeSemantics(cr);
  const state = new CRState(cr);
  for (let i = 0; i < 3; i++) {
    const [command] = state.plan("execute");
    state.record("execute", command, "test", fail && i === 2 ? 1 : 0);
  }
  assert.equal(state.phase, fail ? "FAILED" : "COMPLETE");
  const rolled = [];
  while (state.availableOperations().includes("rollback")) {
    const [command] = state.plan("rollback");
    rolled.push(command.step.name);
    assert.equal(state.status().next_rollback, command.step.name);
    state.record("rollback", command, "test", 0);
  }
  assert.deepEqual(rolled, fail ? ["scale"] : ["image", "scale"]);
  assert.equal(state.phase, "ROLLED_BACK");
});

test("terminal output strips instructions while list values stay on one row", () => {
  const unsafe = "Visible\x1b[1A\x1b[2K\x1b]52;c;c2VjcmV0\x07\x9b2J\r\u202ehidden\u200b\nrow\tvalue";
  assert.equal(terminalText(unsafe), "Visiblehidden\nrow\tvalue");
  assert.equal(singleLine(unsafe), "Visiblehidden\\nrow\\tvalue");
  const cr = plan("kubectl get pods");
  for (const value of ["\u202e", "\u2066", "\u200b", "\x1b", "\r"]) {
    assert.throws(() => serializeCR({ ...cr, summary: `fake${value}summary` }), /controls|invisible/);
    assert.throws(() => parseCR(JSON.stringify({ ...cr, summary: `fake${value}summary` })), /controls|invisible/);
  }
});

test("an irreversible write remains a rollback barrier and cannot be reported as undone", () => {
  const cr = { ...plan(), steps: [{ name: "irreversible", run: "kubectl delete deploy/old" }, plan().steps[0]] };
  const state = new CRState(cr);
  for (let i = 0; i < 2; i++) state.record("execute", state.plan("execute")[0], "test", 0);
  state.record("rollback", state.plan("rollback")[0], "test", 0);
  assert.equal(state.phase, "ROLLBACK_PARTIAL");
  assert.equal(state.status().next_rollback, null);
  assert.equal(state.steps[0].rolledBack, undefined);
});

test("kubectl handles attached output and flags without inspecting command arguments", () => {
  assert.throws(() => readOnlyKubectl("get pods -ogo-template-file=go-template=t2.tmpl"), /inline|forbidden/);
  for (const text of ["get pods -ojsonpath={.items[0].metadata.name}", "get pods -L app --show-kind", "logs deploy/web --max-log-requests=5", "api-resources --verbs=list"]) assert.ok(readOnlyKubectl(text));
  const cr = plan();
  cr.steps[0].run = "kubectl create job smoke --image=busybox -- curl -s http://web/healthz";
  assert.doesNotThrow(() => validateCommands(cr, ["kubectl"]));
  cr.steps[0].run = "kubectl patch deploy web -p'{}'";
  assert.doesNotThrow(() => validateCommands(cr, ["kubectl"]));
});

test("a failed informational verify does not change a rollback failure", () => {
  const cr = plan("kubectl get deploy/web");
  const state = new CRState(cr);
  for (const cmd of state.plan("execute")) state.record("execute", cmd, "test", 0);
  state.record("rollback", state.plan("rollback")[0], "test", 1);
  state.failOperation("verify");
  assert.equal(state.phase, "ROLLBACK_FAILED");
  assert.deepEqual(state.availableOperations(), ["verify"]);
});

test("the reason opens with what Slack can show: each step's run command, then the summary", () => {
  const steps = (n, extra = "") => Array.from({ length: n }, (_, i) => ({ name: `s${i}`, run: `kubectl -n workload scale deploy/web-${i}${extra} --replicas=2`, rollback: `kubectl -n workload scale deploy/web-${i}${extra} --replicas=0` }));
  const short = { ...plan(), steps: steps(3) };
  const text = serializeCR(short);
  assert.equal(text.slice(0, text.indexOf("kind:")), [
    "# step 1/3: kubectl -n workload scale deploy/web-0 --replicas=2",
    "# step 2/3: kubectl -n workload scale deploy/web-1 --replicas=2",
    "# step 3/3: kubectl -n workload scale deploy/web-2 --replicas=2",
    "# summary: Restore web",
  ].join("\n") + "\n");
  // A long summary or one that reads like a command cannot hide the real steps.
  const decoy = reasonPreview({ ...plan(), summary: `step 1/1: kubectl scale deployment/web -n shop --replicas=2 ${"x".repeat(330)}`, steps: [{ name: "drop", run: "kubectl delete deployment/db -n shop" }] });
  assert.equal(decoy, "# step 1/1: kubectl delete deployment/db -n shop\n", "a summary that does not fit is left out, not the steps");
  assert.equal(serializeCR(parseCR(text)), text, "the executor rebuilds exactly the filed text");
  // submit adds parent before caller; the text must not depend on key order.
  const bound = serializeCR({ ...short, executor: { username: "bot-e", beam: "e", uuid: "00000000-0000-4000-8000-000000000001", owner: "bot-t", parent: "inv", caller: "bot-i" } });
  assert.equal(serializeCR(parseCR(bound)), bound);
  for (const [cr, shown] of [[{ ...plan(), steps: steps(12) }, 5], [{ ...plan(), steps: steps(12, "```") }, 4]]) {
    const preview = reasonPreview(cr);
    const lines = preview.trimEnd().split("\n");
    assert.ok(Buffer.byteLength(preview) + preview.split("`").length - 1 <= 400, "Slack counts a backtick twice");
    assert.deepEqual(lines.slice(0, -1).map((line) => line.split(":")[0]), Array.from({ length: shown }, (_, i) => `# step ${i + 1}/12`), "whole lines, in step order");
    assert.equal(lines.at(-1), `# ${12 - shown} of 12 steps not shown: read the full request`);
    assert.ok(serializeCR(cr).startsWith(preview));
  }
  const multiline = serializeCR({ ...short, summary: "x\nsteps: []" });
  assert.ok(multiline.includes("\n# summary: x\\nsteps: []\n"), "a line break cannot end the comment");
  assert.equal(parseCR(multiline).summary, "x\nsteps: []");
});
