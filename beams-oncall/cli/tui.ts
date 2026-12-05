// Interactive operator workflow. Teleport and the native runner remain authoritative.
import { existsSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { spawnSync } from "node:child_process";
import { randomUUID } from "node:crypto";
import { join, resolve } from "node:path";
import { z } from "zod";
import {
  decodeKittyPrintable, isKeyRelease, parseKey, ProcessTerminal, TuiAltScreen, type Component,
} from "@earendil-works/pi-tui";
import { alertTitle, fetchAlerts, type Alert } from "../shared/alerts";
import { parseCR, toArgv } from "../shared/cr";
import { applySettings, type Settings } from "../shared/profile";
import { setEchoSink, type AccessRequest } from "../shared/teleport";
import { terminalText } from "../shared/text";
import { removeBeam, stateDir } from "./beamops";
import { investigate } from "./investigate";
import { approvalWarning, callOperation, executorStatus, listCRs, reviewCR, submit, teardown, type ExecutorStatus, type Operation, type ListedRequest } from "./ops";
import { interactiveSetup, missingSettings, type RequiredSetting } from "./setup";
import { PANES, plain, renderFrame, statusTone, type DetailLine, type ListRow } from "./tui-view";

const InvestigationSchema = z.object({
  id: z.string(), title: z.string(), alertFile: z.string(), cluster: z.string().optional(),
  status: z.enum(["running", "drafted", "concluded", "failed", "interrupted", "removed"]),
  summary: z.string().optional(), path: z.string().optional(), requestId: z.string().optional(),
  beam: z.string().optional(), uuid: z.string().uuid().optional(),
});
type Investigation = z.infer<typeof InvestigationSchema>;
type RequestRow = { request: ListedRequest; summary: string };
type Prompt = { label: string; value: string; accept: (value: string) => Promise<void> };
/** prompt: the action only opens a prompt; its answer does the work. */
type Action = { key: string; label: string; run: () => Promise<void>; prompt?: true };

export interface TuiOptions {
  settings: Settings;
  alertsFile?: string;
  kubeCluster?: string;
}

/** Never turn a cached or approved request into permission to run: use live runner actions. */
export function executionActions(status?: ExecutorStatus): Operation[] {
  return status?.approved && !status.inflight ? status.available : [];
}

/** Live alerts target the selected Teleport cluster, even when labels use another naming scheme. */
export function investigationCluster(alert: Alert, override?: string, configured?: string): string | undefined {
  return override || alert.sourceCluster || alert.labels.cluster || configured;
}

/** Match only the exact draft and native parent; never associate another plan. */
export function submittedDraftRequests(entry: Investigation, requests: AccessRequest[]): AccessRequest[] {
  if (!entry.path || !entry.beam) return [];
  let draft;
  try { draft = parseCR(readFileSync(entry.path, "utf8")); }
  catch { return []; }
  const { executor: _executor, ...draftPlan } = draft;
  return requests.filter((request) => {
    try {
      const { executor, ...plan } = parseCR(request.reason);
      return !!executor && executor.parent === entry.beam && executor.username === request.user && JSON.stringify(plan) === JSON.stringify(draftPlan);
    } catch { return false; }
  });
}

export async function startTui(options: TuiOptions): Promise<void> {
  if (!process.stdin.isTTY || !process.stdout.isTTY) throw new Error("The TUI needs an interactive terminal");
  let settings = options.settings;
  let alertsFile = options.alertsFile;
  let kubeCluster = options.kubeCluster;
  const terminal = new ProcessTerminal();
  const tui = new TuiAltScreen(terminal, false, stateDir(), { mouse: false });
  const historyPath = join(stateDir(), "tui-investigations.json");
  const investigations: Investigation[] = existsSync(historyPath)
    ? z.array(InvestigationSchema).parse(JSON.parse(readFileSync(historyPath, "utf8"))) : [];
  // Reopening the UI never replays remote work whose outcome is unknown.
  for (const entry of investigations) if (entry.status === "running") entry.status = "interrupted";
  let alerts: Alert[] = [];
  let requests: RequestRow[] = [];
  const live = new Map<string, ExecutorStatus>();
  const selections = [0, 0, 0];
  const logs: string[] = [];
  let pane = 0, scroll = 0;
  let showLog = false, refreshing = false, stopped = false, restart = false;
  let busy: string | undefined;
  let refreshed = Promise.resolve();
  let prompt: Prompt | undefined;
  let lastRefresh = "";
  let finish!: () => void;
  const done = new Promise<void>((resolve) => { finish = resolve; });

  function log(text: string) {
    logs.push(...terminalText(text).split(/\r?\n/).filter(Boolean));
    if (logs.length > 1000) logs.splice(0, logs.length - 1000);
    if (!stopped) tui.requestRender();
  }
  function saveHistory() {
    const temporary = `${historyPath}.${randomUUID()}.tmp`;
    try {
      writeFileSync(temporary, JSON.stringify(investigations, null, 2), { mode: 0o600, flag: "wx" });
      renameSync(temporary, historyPath);
    } finally { rmSync(temporary, { force: true }); }
  }
  const restoreEcho = setEchoSink(log);
  const cluster = () => kubeCluster || settings.kube_cluster;
  const currentInvestigation = () => investigations[selections[1]];
  const currentRequest = () => pane === 1 ? currentInvestigation()?.requestId : pane === 2 ? requests[selections[2]]?.request.id : undefined;

  async function guarded(label: string, action: () => Promise<void>) {
    // A refresh takes a few seconds; hold the key until it ends instead of dropping it.
    if (refreshing && !busy) await refreshed;
    if (busy || refreshing) { log(`Wait for ${busy || "refresh"} to finish.`); return; }
    busy = label;
    tui.requestRender();
    try { await action(); }
    catch (error) { log(`Error: ${(error as Error).message}`); }
    finally {
      busy = undefined;
      if (!stopped && !restart) {
        if (!prompt) await refresh();
        tui.requestRender();
      }
    }
  }

  async function suspend<T>(action: () => Promise<T>): Promise<T> {
    tui.stop();
    try { return await action(); }
    finally { if (!stopped) { tui.start(); tui.requestRender(true); } }
  }

  async function ensureSettings(required: RequiredSetting[]) {
    if (missingSettings(settings, required).length) {
      updateSettings(await suspend(() => interactiveSetup(settings, required)));
    }
  }

  function updateSettings(next: Settings) {
    if (next.proxy !== settings.proxy) {
      restart = true;
      finish();
      throw new Error("Proxy changed. Restart oncall to use the new profile.");
    }
    settings = next;
    applySettings(settings);
  }

  async function refresh() {
    if (busy || refreshing || stopped || prompt) return;
    refreshing = true;
    let settle!: () => void;
    refreshed = new Promise((resolve) => { settle = resolve; });
    tui.requestRender();
    try {
      // Keep whichever source succeeded visible if the other source is unavailable.
      const results = await Promise.allSettled([
        fetchAlerts({ file: alertsFile, proxy: settings.proxy!, cluster: cluster(), service: settings.alertmanager_service }),
        listCRs(),
      ]);
      if (results[0].status === "fulfilled") alerts = results[0].value;
      else log(`Alerts: ${results[0].reason.message}`);
      if (results[1].status === "fulfilled") {
        requests = results[1].value.map((request) => ({ request, summary: parseCR(request.reason).summary }));
        let changed = false;
        for (const entry of investigations) {
          if (entry.requestId || entry.status !== "drafted") continue;
          const matches = submittedDraftRequests(entry, results[1].value);
          if (matches.length === 1) { entry.requestId = matches[0].id; changed = true; }
        }
        if (changed) saveHistory();
      }
      else log(`Change Requests: ${results[1].reason.message}`);
      selections[0] = Math.min(selections[0], Math.max(0, alerts.length - 1));
      selections[2] = Math.min(selections[2], Math.max(0, requests.length - 1));
      const id = currentRequest();
      if (id && requests.find((row) => row.request.id === id)?.request.visibility === "owned") {
        try { live.set(id, await executorStatus(id)); }
        catch (error) { live.delete(id); log(`Executor: ${(error as Error).message}`); }
      }
      lastRefresh = new Date().toLocaleTimeString();
    } finally { refreshing = false; settle(); if (!stopped) tui.requestRender(); }
  }

  function ask(label: string, accept: Prompt["accept"], value = "") { prompt = { label, value, accept }; }

  async function beginInvestigation(alert: Alert) {
    const entry: Investigation = {
      id: randomUUID(), title: alertTitle(alert), alertFile: "", status: "running",
      cluster: investigationCluster(alert, kubeCluster, settings.kube_cluster),
    };
    investigations.unshift(entry);
    selections[1] = 0;
    pane = 1;
    scroll = 0;
    showLog = false;
    // Paint before setup can suspend the terminal or any remote work begins.
    tui.renderNow();
    let recorded = false;
    try {
      await ensureSettings(["model", "beam_roles", "beam_phase", ...(!kubeCluster && !alert.sourceCluster && !alert.labels.cluster ? ["kube_cluster" as const] : [])]);
      entry.cluster = investigationCluster(alert, kubeCluster, settings.kube_cluster);
      entry.alertFile = join(stateDir(), `alert-${entry.id}.json`);
      writeFileSync(entry.alertFile, JSON.stringify(alert), { mode: 0o600 });
      saveHistory();
      recorded = true;
      const result = await investigate({ alertFile: entry.alertFile, kubeCluster: entry.cluster, onOutput: log,
        onBeamCreated: (beam) => { entry.beam = beam.id; entry.uuid = beam.uuid; saveHistory(); },
      });
      Object.assign(entry, {
        status: result.outcome === "drafted" ? "drafted" : "concluded", summary: result.summary,
        path: result.path, beam: result.beam, uuid: result.uuid, cluster: result.kubeCluster,
      });
      log(result.summary);
    } catch (error) {
      if (recorded) {
        entry.status = "failed";
        entry.summary = (error as Error).message;
      } else {
        // A cancelled setup never started an investigation or modified history.
        const index = investigations.indexOf(entry);
        if (index >= 0) investigations.splice(index, 1);
        selections[1] = Math.min(selections[1], Math.max(0, investigations.length - 1));
      }
      throw error;
    } finally { if (recorded) saveHistory(); }
  }

  async function submitDraft(entry: Investigation) {
    // A prior submission may have succeeded after the client lost its reply,
    // or been submitted from the CLI while this UI was open.
    const matches = submittedDraftRequests(entry, await listCRs());
    if (matches.length > 1) throw new Error("Multiple requests match this draft. Review them in Change Requests before submitting again.");
    if (matches.length === 1) {
      entry.requestId = matches[0].id;
      saveHistory();
      log(`This draft was already submitted as ${matches[0].id}. Review it in Change Requests.`);
      return;
    }
    await ensureSettings(["approval_role", ...(!entry.cluster ? ["kube_cluster" as const] : [])]);
    const result = await submit(entry.path!, log, entry.beam, undefined, entry.cluster || cluster());
    entry.requestId = result.requestId;
    saveHistory();
    pane = 2;
    scroll = 0;
    log(`Submitted ${result.requestId}. Review the plan in Change Requests or in Teleport.`);
  }

  async function editDraft(entry: Investigation) {
    const editor = process.env.VISUAL || process.env.EDITOR;
    if (!editor) throw new Error(`Set VISUAL or EDITOR, or edit ${entry.path} in another terminal`);
    const argv = toArgv(editor);
    await suspend(async () => {
      const result = spawnSync(argv[0], [...argv.slice(1), entry.path!], { stdio: "inherit" });
      if (result.error) throw result.error;
      if (result.status !== 0) throw new Error(`Editor exited with status ${result.status}`);
    });
    parseCR(readFileSync(entry.path!, "utf8"));
    log("Draft saved. Review it before submission.");
  }

  async function operate(id: string, operation: Operation) {
    const status = live.get(id);
    const expect = operation === "execute" ? status?.next_execute : operation === "rollback" ? status?.next_rollback : undefined;
    const result = await callOperation(id, operation, log, { expect: expect || undefined });
    live.set(id, result.status);
    log(`Executor: ${result.status.phase}`);
  }

  function confirm(label: string, action: () => Promise<void>) {
    ask(`${label} Type yes to confirm`, async (answer) => { if (answer === "yes") await action(); else log("Cancelled."); });
  }

  function actions(): Action[] {
    const out: Action[] = [];
    if (pane === 0) {
      const alert = alerts[selections[0]];
      if (alert) out.push({ key: "i", label: "investigate", run: () => beginInvestigation(alert) });
      out.push({ key: "o", label: "open alerts file", prompt: true, run: async () => {
        ask("Alert JSON path", async (path) => {
          const file = resolve(path);
          const loaded = await fetchAlerts({ file, proxy: settings.proxy! });
          alertsFile = file;
          alerts = loaded;
          selections[0] = 0;
        });
      } });
      out.push({ key: "c", label: "connect alerts", run: async () => {
        updateSettings(await suspend(() => interactiveSetup(settings, [], "connect")));
        kubeCluster = undefined;
        if (settings.kube_cluster && settings.alertmanager_service) alertsFile = undefined;
        log("Alert connection updated.");
      } });
    }
    const entry = pane === 1 ? currentInvestigation() : undefined;
    if (entry?.status === "drafted" && entry.path && !entry.requestId) {
      out.push({ key: "e", label: "edit draft", run: () => editDraft(entry) });
      out.push({ key: "s", label: "submit draft", prompt: true, run: async () => confirm("Submit the displayed draft for approval?", () => submitDraft(entry)) });
    }
    const id = currentRequest();
    const status = id ? live.get(id) : undefined;
    if (id) {
      for (const op of executionActions(status)) out.push({
        key: { execute: "n", verify: "v", rollback: "b" }[op], label: op,
        prompt: true, run: async () => confirm(`${op} on ${id.slice(0, 8)}?`, () => operate(id, op)),
      });
      if (pane === 2 && requests[selections[2]]?.request.state === "PENDING" && requests[selections[2]]?.request.visibility === "reviewable") {
        for (const decision of ["approve", "deny"] as const) out.push({
          key: decision === "approve" ? "a" : "d", label: decision,
          prompt: true, run: async () => ask(`${decision} ${id.slice(0, 8)} as your current Teleport user · reason`, async (reason) => {
            if (!reason) throw new Error("Enter a review reason");
            log(await reviewCR(id, decision, reason));
          }),
        });
      }
      if (requests.find((row) => row.request.id === id)?.request.visibility !== "reviewable") out.push({ key: "x", label: "remove executor", prompt: true, run: async () => confirm("Remove this executor? Workload changes will remain.", () => teardown(id, log)) });
    }
    if (entry?.uuid && entry.status !== "removed") out.push({
      key: "X", label: "remove investigator", prompt: true, run: async () => confirm("Remove this investigator? Submit its draft first if needed.", async () => {
        await removeBeam(entry.uuid!);
        entry.status = "removed";
        saveHistory();
      }),
    });
    return out;
  }

  function listRows(): ListRow[] {
    if (pane === 0) return alerts.map((alert) => ({ status: alert.labels.severity, title: alertTitle(alert) }));
    if (pane === 1) return investigations.map((entry) => ({ status: entry.status, title: entry.title }));
    return requests.map(({ request, summary }) => ({ status: request.state, title: summary }));
  }

  function details(): DetailLine[] {
    const section = (text: string): DetailLine => ({ text, tone: "heading" });
    const line = (text: string): DetailLine => ({ text });
    const blank = (): DetailLine => line("");
    if (showLog) return [section("Recent activity"), blank(), ...logs.map(line)];
    if (pane === 0) {
      const alert = alerts[selections[0]];
      if (!alert) return [section("Alerts"), blank(), line("No alerts loaded."), blank(), line("Press c to connect Alertmanager, or o to open an alert JSON file.")];
      const target = investigationCluster(alert, kubeCluster, settings.kube_cluster);
      const clusterWarning = alert.sourceCluster && alert.labels.cluster && alert.labels.cluster !== alert.sourceCluster
        ? [{ text: `Alert cluster label ${alert.labels.cluster} differs from the selected Teleport cluster; live investigations use ${alert.sourceCluster}.`, tone: "warning" as const }]
        : [];
      return [section(alertTitle(alert)), ...(target ? [line(`Investigation cluster: ${target}`)] : []), ...clusterWarning, blank(), section("Annotations"),
        ...Object.entries(alert.annotations).map(([key, value]) => line(`${plain(key)}: ${plain(value)}`)), blank(), section("Labels"),
        ...Object.entries(alert.labels).map(([key, value]) => line(`${plain(key)}: ${plain(value)}`))];
    }
    const entry = pane === 1 ? currentInvestigation() : undefined;
    const id = currentRequest();
    const request = requests.find((row) => row.request.id === id)?.request;
    const status = id ? live.get(id) : undefined;
    const lines: DetailLine[] = [];
    if (entry) {
      lines.push(section(entry.title), { text: `Investigation: ${entry.status}`, tone: statusTone(entry.status) }, line(`Cluster: ${entry.cluster || ""}`));
      if (entry.beam) lines.push(line(`Beam: ${entry.beam}`));
      if (entry.summary) lines.push(blank(), section("Summary"), line(entry.summary));
      if (entry.uuid) lines.push(blank(), line(`Inspect: tsh --proxy ${settings.proxy} beams exec ${entry.uuid} -- beamctl logs investigator`));
      if (entry.status === "interrupted") lines.push({ text: "The UI closed before collecting a result. Inspect the beam before starting another investigation.", tone: "warning" });
      if (entry.path) {
        lines.push(blank(), section("Result"), line(entry.path), blank());
        try { lines.push(line(readFileSync(entry.path, "utf8"))); }
        catch (error) { lines.push({ text: `Cannot read result: ${(error as Error).message}`, tone: "error" }); }
      }
    }
    if (request) {
      if (lines.length) lines.push(blank());
      lines.push(section("Change request"), line(`Request: ${request.id}`),
        { text: `State: ${request.state}`, tone: statusTone(request.state) }, line(`Requester: ${request.user}`),
        line(`Roles: ${request.roles.join(", ")}`), line(`Expires: ${request.accessExpiry || request.expires}`));
      if (request.visibility === "reviewable") lines.push({ text: approvalWarning(request), tone: "warning" });
      if (request.visibility === "snapshot") lines.push({ text: "Local snapshot: executor is unavailable or gone; request state may be stale.", tone: "warning" });
    }
    if (status) {
      lines.push(blank(), section("Execution"), { text: `Executor: ${status.phase}`, tone: statusTone(status.phase) },
        { text: `Approval: ${status.approved ? "active" : status.approvalNote || "unavailable"}`, tone: status.approved ? "success" : "warning" });
      for (const step of status.steps) lines.push(line(`${step.rolledBack ? "↶" : step.verified ? "✓" : step.ran ? "•" : "·"} ${step.name}: ${step.run}`));
    }
    if (request) lines.push(blank(), section("Plan"), line(request.planUnavailable ? "Plan unavailable; no cached plan is available." : request.reason));
    return lines.length ? lines : [section(PANES[pane]), blank(), line("No items.")];
  }

  const root: Component = {
    invalidate() {},
    render(width) {
      const frame = renderFrame({
        width, height: terminal.rows || 24, pane, selection: selections[pane], scroll,
        proxy: settings.proxy, cluster: cluster(), activity: busy || (refreshing ? "refreshing" : lastRefresh ? `refreshed ${lastRefresh}` : "connecting"),
        items: listRows(), details: details(), actions: actions(), message: logs.at(-1), prompt, showLog,
        color: process.env.NO_COLOR === undefined && process.env.TERM !== "dumb",
      });
      scroll = frame.scroll;
      return frame.lines;
    },
  };

  tui.addChild(root);
  tui.addInputListener((data) => {
    if (isKeyRelease(data)) return { consume: true };
    const key = parseKey(data) || data;
    if (prompt) {
      if (key === "escape" || key === "ctrl+c") prompt = undefined;
      else if (key === "enter" || data === "\r") {
        const answer = prompt;
        prompt = undefined;
        void guarded(answer.label, () => answer.accept(answer.value.trim()));
      } else if (key === "backspace") prompt.value = Array.from(prompt.value).slice(0, -1).join("");
      else {
        const pasted = data.startsWith("\x1b[200~") ? data.slice(6).replace(/\x1b\[201~$/, "") : undefined;
        const printable = pasted ?? decodeKittyPrintable(data) ?? (key === "space" ? " " : data.length === 1 && data >= " " ? data : "");
        prompt.value += plain(printable).replace(/[\r\n]/g, " ");
      }
    } else if (key === "q" || key === "ctrl+c") {
      if (busy || refreshing) log("Work is in progress. Wait before quitting; closing the UI does not undo remote work.");
      else finish();
    } else if (key === "tab" || key === "shift+tab" || /^[123]$/.test(key)) {
      pane = /^[123]$/.test(key) ? Number(key) - 1 : (pane + (key === "tab" ? 1 : 2)) % 3;
      scroll = 0;
      void refresh();
    } else if (["up", "down", "j", "k"].includes(key)) {
      const delta = key === "up" || key === "k" ? -1 : 1;
      selections[pane] = Math.max(0, Math.min(listRows().length - 1, selections[pane] + delta));
      scroll = 0;
      void refresh();
    } else if (data === "[" || key === "pageup") scroll = Math.max(0, scroll - 5);
    else if (data === "]" || key === "pagedown") scroll += 5;
    else if (data === "L" || key === "shift+l") { showLog = !showLog; scroll = 0; }
    else if (data === "R" || key === "shift+r") void refresh();
    else if (data === "S" || key === "shift+s") void guarded("setup", async () => {
      updateSettings(await suspend(() => interactiveSetup(settings, [], "full")));
    });
    else {
      const action = actions().find((action) => /^[A-Z]$/.test(action.key) ? data === action.key || key === `shift+${action.key.toLowerCase()}` : key === action.key);
      // Open prompts at once, even during a refresh, so keys typed while waiting can't land in them.
      if (action) void (action.prompt && !busy ? action.run() : guarded(action.label, action.run));
    }
    tui.requestRender();
    return { consume: true };
  });

  function restore() {
    if (stopped) return;
    stopped = true;
    clearInterval(timer);
    tui.stop();
    restoreEcho();
  }
  const onSignal = () => { restore(); process.exit(130); };
  const onCrash = (error: unknown) => { restore(); console.error(error); process.exit(1); };
  const timer = setInterval(() => { void refresh().catch((error) => log((error as Error).message)); }, 20_000);
  process.on("SIGINT", onSignal);
  process.on("SIGTERM", onSignal);
  process.on("SIGHUP", onSignal);
  process.on("uncaughtException", onCrash);
  process.on("unhandledRejection", onCrash);
  process.on("exit", restore);
  try {
    tui.start();
    await refresh();
    await done;
    await terminal.drainInput();
  } finally {
    restore();
    process.off("SIGINT", onSignal);
    process.off("SIGTERM", onSignal);
    process.off("SIGHUP", onSignal);
    process.off("uncaughtException", onCrash);
    process.off("unhandledRejection", onCrash);
    process.off("exit", restore);
    if (restart) console.log("Proxy changed. Run oncall again to open its profile.");
  }
}
