#!/usr/bin/env node
// Runs once inside an investigation beam. Native Beams services own its lifecycle;
// the LLM gateway owns inference transport. This agent only reads and drafts.
import { parseArgs } from "node:util";
import { readFileSync, writeFileSync, renameSync, existsSync, readdirSync } from "node:fs";
import { dirname, join } from "node:path";
import { Agent, type AgentTool } from "@earendil-works/pi-agent-core";
import { Type, type Model, type Api, type ThinkingLevel } from "@earendil-works/pi-ai";
import { builtinModels } from "@earendil-works/pi-ai/providers/all";
import { CRSchema, parseCR, serializeCR, validateChangeSemantics, validateCommands, verifyNotes } from "../shared/cr";
import { type InvestigationResult } from "../shared/investigation";
import { getProxy } from "../shared/settings";
import { nativeEnv } from "../shared/native";
import { quoteShellArg, run as runCommand } from "../shared/teleport";
import { investigateKubernetes } from "./kubectl";
import { auditQuery } from "./audit";
import bundledPrompt from "./prompt.md";

const { values: args } = parseArgs({
  options: {
    alert: { type: "string" },
    runbooks: { type: "string", default: "./runbooks" },
    "kube-cluster": { type: "string" },
    out: { type: "string", default: "cr.yaml" },
    prompt: { type: "string", default: "./prompt.md" },
    model: { type: "string", default: process.env.CR_MODEL },
    thinking: { type: "string", default: process.env.CR_THINKING ?? "off" },
    "max-turns": { type: "string", default: "25" },
    self: { type: "string" },
  },
});
const OUT = args.out!;
const resultPath = join(dirname(OUT), "result.json");

async function main(): Promise<InvestigationResult> {
  if (!args.alert || !args["kube-cluster"]) throw new Error("--alert and --kube-cluster are required");
  const maxTurns = Number(args["max-turns"]);
  if (!Number.isSafeInteger(maxTurns) || maxTurns < 1) throw new Error("--max-turns must be a positive integer");
  const alert = JSON.parse(readFileSync(args.alert, "utf8"));
  const self: { kubeCluster?: string; proxy?: string; model?: string; thinking?: string } = args.self ? JSON.parse(readFileSync(args.self, "utf8")) : {};
  const thinking = self.thinking ?? args.thinking!;
  if (!["off", "minimal", "low", "medium", "high", "xhigh"].includes(thinking)) throw new Error(`unknown thinking level: ${thinking}`);
  const proxy = getProxy(self.proxy);
  const cluster = args["kube-cluster"];
  if (self.kubeCluster && self.kubeCluster !== cluster) throw new Error("Kubernetes cluster does not match the deployed investigation");
  const alertName: string = alert?.labels?.alertname ?? "unknown";
  const runbooks = loadRunbooks(args.runbooks!, alertName);
  const modelName = self.model ?? args.model;
  if (!modelName) throw new Error("An investigation model is required (provider/model-id)");
  const separator = modelName.indexOf("/");
  const provider = modelName.slice(0, separator), modelId = modelName.slice(separator + 1);
  if (!provider || !modelId) throw new Error("model must be provider/model-id");
  const models = builtinModels();
  const known = models.getModel(provider, modelId);
  const base = known ?? models.getModels(provider)[0];
  if (!base) throw new Error(`no model for ${modelName}`);
  const baseUrl = provider === "anthropic" ? process.env.ANTHROPIC_BASE_URL : process.env.OPENAI_BASE_URL;
  const model: Model<Api> = { ...base, id: known ? base.id : modelId, ...(baseUrl ? { baseUrl: baseUrl.replace(/\/$/, "") } : {}) };

  const kubectlTool: AgentTool<any> = {
    name: "kubectl",
    label: "kubectl (read-only)",
    description: "Read the affected cluster with get, describe, logs, top, explain, api-resources, or rollout status/history. Pass arguments as a string, e.g. 'get pods -n workload -o wide'. Credential overrides, --raw, and shell operators are forbidden.",
    parameters: Type.Object({ args: Type.String({ description: "read-only kubectl arguments" }) }),
    execute: async (_id, params: any) => {
      const r = await investigateKubernetes(String(params.args ?? ""), cluster, proxy);
      const text = `exit ${r.code}\n${r.stdout}${r.stderr ? `\n[stderr]\n${r.stderr}` : ""}`.slice(0, 12_000);
      return { content: [{ type: "text", text }], details: { code: r.code } };
    },
  };

  // kube_request audit events are retained for one of these windows; pick the smallest that covers
  // how far back we need to look (tctl rejects any other value).
  const AUDIT_DAY_BUCKETS = [7, 30, 90, 120];
  let auditEvidence: string | undefined;
  function auditDays(sinceMs: number): number {
    const days = Math.ceil((Date.now() - sinceMs) / 86_400_000) + 1;
    return AUDIT_DAY_BUCKETS.find((d) => d >= days) ?? 120;
  }
  // Root-cause attribution: who (human or bot identity) made a recent write against the cluster's
  // Kubernetes API, per Teleport's own audit log (kube_request events), not the cluster's state.
  // Requires the operator role’s audit_query/use grant.
  const auditTool: AgentTool<any> = {
    name: "audit_find_change",
    label: "audit log: who changed it",
    description:
      "Search the Teleport audit log's kube_request events (every Kubernetes API call Teleport proxied, successful or not) to find which identity -- a human user or a bot -- made a recent write (PATCH/PUT/POST/DELETE) that could be the root cause. This is Teleport's record of who did it, independent of and often more reliable than cluster state (which only shows the result). Use it when the cause might be a recent human or automated change rather than an organic failure (capacity, upstream, crash).",
    parameters: Type.Object({
      namespace: Type.Optional(Type.String({ description: "restrict to this Kubernetes namespace" })),
      resourceKind: Type.Optional(Type.String({ description: "restrict to this resource kind, e.g. deployments, pods, secrets, configmaps" })),
      resourceName: Type.Optional(Type.String({ description: "restrict to this exact resource name" })),
      sinceMinutes: Type.Optional(Type.Number({ description: "how far back to look, in minutes (default: since the alert fired, padded by 30 minutes, or 60 if that can't be determined)" })),
      includeReads: Type.Optional(Type.Boolean({ description: "include GET/WATCH/LIST too, not just writes (default false)" })),
      limit: Type.Optional(Type.Number({ description: "max rows, 1-100 (default 20)" })),
    }),
    execute: async (_id, p: any) => {
      if (!process.env.TELEPORT_LOGIN_AGENT_DIR) {
        return { content: [{ type: "text", text: "audit log lookup is not available in this investigation (native signer unavailable)." }], details: { error: true } };
      }
      const alertSinceMs = alert?.startsAt ? Date.parse(alert.startsAt) : NaN;
      const minutes = Number(p?.sinceMinutes) > 0 ? Number(p.sinceMinutes) : Number.isFinite(alertSinceMs) ? Math.max(30, Math.round((Date.now() - alertSinceMs) / 60_000) + 30) : 60;
      const sinceMs = Date.now() - minutes * 60_000;
      const since = new Date(sinceMs).toISOString(); // e.g. 2026-09-26T20:02:57.805Z
      const limit = Math.min(Math.max(Math.trunc(Number(p?.limit) || 20), 1), 100);
      // event_date/event_time are partition pseudo-columns: any WHERE comparison on them (even
      // equality) fails with "code 1002"; `time` (the plain varchar event timestamp, same format
      // as `since`) filters and sorts fine lexicographically.
      const sql = auditQuery(cluster, since, {
        namespace: p?.namespace ? String(p.namespace) : undefined,
        resourceKind: p?.resourceKind ? String(p.resourceKind) : undefined,
        resourceName: p?.resourceName ? String(p.resourceName) : undefined,
        includeReads: Boolean(p?.includeReads), limit,
      });
      const queryArgv = ["tctl", "audit", "query", "exec", sql, `--days=${auditDays(sinceMs)}`, "--format=json", "--auth-server", proxy];
      const r = await run(queryArgv, 30_000);
      if (r.code !== 0) {
        if (!auditEvidence) auditEvidence = `Teleport audit query failed (exit ${r.code}): ${(r.stderr || r.stdout).slice(0, 500)}`;
        return { content: [{ type: "text", text: `audit query failed (exit ${r.code}):\n${(r.stderr || r.stdout).slice(0, 2000)}` }], details: { error: true } };
      }
      let rows: string[][];
      try {
        rows = (JSON.parse(r.stdout) as Array<{ data: string[] }>).map((row) => row.data);
      } catch {
        return { content: [{ type: "text", text: `could not parse audit query output:\n${r.stdout.slice(0, 2000)}` }], details: { error: true } };
      }
      const [header = [], ...body] = rows;
      const proxyHost = proxy.replace(/:\d+$/, "");
      const nameIdx = header.indexOf("resource_name");
      const userIdx = header.indexOf("user");
      const verbIdx = header.indexOf("verb");
      const term = (nameIdx >= 0 && body[0]?.[nameIdx]) || (userIdx >= 0 && body[0]?.[userIdx]) || undefined;
      const auditUrl = `https://${proxyHost}/web/cluster/${proxyHost}/audit${term ? `?search=${encodeURIComponent(term)}` : ""}`;
      const queryLine = queryArgv.map(quoteShellArg).join(" ");
      // Never truncate a shell command: a partial query can still be executable.
      const evidence = (description: string) => {
        const footer = `\nQuery: ${queryLine}`;
        if (footer.length > 1800) return `${description.slice(0, 1900)}\nQuery omitted: too long to include safely.`;
        return description.slice(0, 2000 - footer.length) + footer;
      };
      const writes = verbIdx < 0 ? [] : body.filter((row) => ["PATCH", "PUT", "POST", "DELETE"].includes(row[verbIdx]));
      if (writes.length) {
        auditEvidence = evidence(`Related Teleport audit events (correlation does not establish cause):\n${header.join(" | ")}\n${writes.slice(0, 3).map((row) => row.join(" | ").slice(0, 300)).join("\n")}\nAudit: ${auditUrl}`);
      } else if (!auditEvidence) {
        auditEvidence = evidence(`No matching Teleport write events since ${since}. Out-of-band changes may not appear; events may arrive later.\nAudit: ${auditUrl}`);
      }
      if (!body.length) return { content: [{ type: "text", text: `No matching Teleport kube_request events since ${since}. Changes made outside Teleport may not appear; audit events can also take time to arrive. Do not infer an actor from missing events.\n${queryLine}` }], details: { display: "audit: no matching events" } };
      const text = [header.join(" | "), ...body.map((row) => row.join(" | "))].join("\n");
      // Include both the searchable audit view and the exact query for review.
      const footer = `\n\naudit log: ${auditUrl}\nexact query: ${queryLine}`;
      return {
        content: [{ type: "text", text: text + footer }],
        details: { display: `audit: ${body.length} matching event(s) since ${since}`, rows: body.length, auditUrl },
      };
    },
  };

  let outcome: InvestigationResult | undefined;
  const draftTool: AgentTool<any> = {
    name: "submit_change_request",
    label: "write change request",
    description: "Finish the investigation with a minimal reversible change request for human review. Each step contains one state-changing run, a rollback, and a blocking read-only verify with a timeout. This writes a draft only; the operator handles submission and approval separately.",
    parameters: Type.Object({
      summary: Type.String({ description: "one line: what is wrong and what the change does" }),
      risk: Type.Union([Type.Literal("low"), Type.Literal("medium"), Type.Literal("high")]),
      steps: Type.Array(
        Type.Object({
          name: Type.String({ description: "short kebab-case name" }),
          run: Type.String({ description: "the state-changing command" }),
          rollback: Type.String({ description: "the command that returns to the state before run" }),
          verify: Type.String({
            description:
              "Waits for and asserts the intended state, with a timeout: `kubectl wait --for=jsonpath='{<field run changed>}'=<new value> ... --timeout=90s`, `kubectl wait --for=condition=Available ...`, or `kubectl rollout status ... --timeout=90s`. Exit code is the verdict. `get`, `describe` and `logs` always exit 0 and verify nothing.",
          }),
        }),
        { minItems: 1, maxItems: 6 },
      ),
    }),
    execute: async (_id, params: any) => {
      if (outcome) throw new Error("investigation already concluded");
      const cr = CRSchema.parse({ kind: "change-request", summary: params.summary, risk: params.risk,
        steps: Array.isArray(params.steps) ? params.steps.map((step: any) => ({
          name: step.name, run: step.run, rollback: step.rollback, verify: step.verify,
        })) : params.steps,
        ...(auditEvidence ? { audit_evidence: auditEvidence } : {}), alert: {
        name: alertName, fingerprint: alert?.fingerprint, namespace: alert?.labels?.namespace, since: alert?.startsAt,
      } });
      validateCommands(cr, ["kubectl"]);
      validateChangeSemantics(cr);
      const yaml = serializeCR(cr);
      parseCR(yaml); // includes duplicate step-name validation
      writeFileSync(OUT, yaml, { mode: 0o600 });
      outcome = { outcome: "drafted", summary: cr.summary };
      const notes = verifyNotes(cr);
      return { content: [{ type: "text", text: `Draft written to ${OUT}.${notes.length ? ` Review notes: ${notes.join("; ")}.` : ""}` }], details: { path: OUT } };
    },
  };
  const concludeTool: AgentTool<any> = {
    name: "conclude_no_change",
    label: "conclude without a change",
    description: "Finish without a change when the alert recovered, needs no action, or there is insufficient evidence for a safe fix. State the evidence and any limits or missing information.",
    parameters: Type.Object({
      summary: Type.String({ minLength: 1, description: "what happened and why no change is proposed" }),
      evidence: Type.String({ minLength: 1, description: "observations and commands supporting the conclusion" }),
      watch: Type.Optional(Type.String({ description: "what to watch for or investigate next" })),
    }),
    execute: async (_id, params: any) => {
      if (outcome) throw new Error("investigation already concluded");
      const text = `# Investigation conclusion\n\n${params.summary}\n\n## Evidence\n\n${params.evidence}\n${params.watch ? `\n## Follow-up\n\n${params.watch}\n` : ""}`;
      writeFileSync(join(dirname(OUT), "conclusion.md"), text, { mode: 0o600 });
      outcome = { outcome: "no-change", summary: params.summary };
      return { content: [{ type: "text", text: "Conclusion recorded." }], details: {} };
    },
  };

  let turns = 0;
  const agent = new Agent({
    initialState: {
      systemPrompt: loadPrompt(args.prompt!).replaceAll("{{runbooks}}", runbooks),
      model,
      thinkingLevel: thinking as ThinkingLevel,
      tools: [kubectlTool, auditTool, draftTool, concludeTool],
      messages: [],
    },
    streamFn: models.streamSimple.bind(models),
    getApiKey: () => process.env.ANTHROPIC_API_KEY ?? process.env.OPENAI_API_KEY ?? "beam",
    toolExecution: "sequential",
    finishTurn: () => {
      if (outcome || ++turns >= maxTurns) return { action: "end" };
    },
  });
  agent.subscribe((ev) => {
    if (ev.type === "message_update" && ev.assistantMessageEvent?.type === "text_delta") {
      process.stdout.write(ev.assistantMessageEvent.delta);
    } else if (ev.type === "tool_execution_start") {
      process.stdout.write(`\n▶ ${ev.toolName} ${JSON.stringify(ev.args)}\n`);
    } else if (ev.type === "tool_execution_end") {
      const text = ev.result?.content?.map((c: any) => c.text ?? "").join("\n") ?? "";
      if (text) process.stdout.write(text.split("\n").slice(0, 40).join("\n") + "\n");
    }
  });
  await agent.prompt(`Alert fired:\n${JSON.stringify(alert, null, 2)}\n\nInvestigate and finish with a draft or an evidence-backed conclusion.`);
  if (agent.state.errorMessage) throw new Error(agent.state.errorMessage);
  if (!outcome) throw new Error(turns >= maxTurns ? `Investigation reached its ${maxTurns}-turn limit without a conclusion` : "Investigator returned without a draft or conclusion");
  return outcome;
}

function saveResult(result: InvestigationResult): void {
  writeFileSync(`${resultPath}.tmp`, JSON.stringify(result), { mode: 0o600 });
  renameSync(`${resultPath}.tmp`, resultPath);
}

try {
  saveResult(await main());
} catch (error) {
  const message = error instanceof Error ? error.message : String(error);
  console.error(message);
  saveResult({ outcome: "failed", error: message });
  process.exitCode = 1;
}

/** The Markdown prompt file, minus its explanatory header (everything above the first `---`). */
function loadPrompt(path: string): string {
  let text: string;
  if (existsSync(path)) text = readFileSync(path, "utf8");
  else {
    process.stderr.write(`prompt file ${path} not found; using the copy bundled at build time\n`);
    text = bundledPrompt;
  }
  const i = text.indexOf("\n---\n");
  return (i >= 0 ? text.slice(i + 5) : text).trim();
}

/** General runbooks (`_*.md`, always) followed by the alert's runbook (or `_default.md`). */
function loadRunbooks(dir: string, name: string): string {
  if (!existsSync(dir)) return "No runbooks available.";
  const files = readdirSync(dir).filter((f) => f.endsWith(".md")).sort();
  const general = files.filter((f) => f.startsWith("_") && f !== "_default.md");
  const specific = files.includes(`${name}.md`) ? `${name}.md` : files.includes("_default.md") ? "_default.md" : undefined;
  const parts = [...general, ...(specific ? [specific] : [])].map((f) => `<!-- runbooks/${f} -->\n${readFileSync(join(dir, f), "utf8").trim()}`);
  if (!specific) parts.push(`No specific runbook selected. Available: ${files.join(", ")}`);
  return parts.join("\n\n---\n\n");
}

function run(argv: string[], timeoutMs = 60_000) {
  return runCommand(argv, { env: nativeEnv(), timeoutMs, echo: false });
}
