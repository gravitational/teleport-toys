import { createInterface } from "node:readline/promises";
import { CONFIG_PATH, loadConfig, resolveSettings, saveConfig } from "./config";
import { normalizeProxy, ProfileFields, ProfileSchema, type Profile, type Settings } from "../shared/profile";
import { runJson, type TshStatus } from "../shared/teleport";
import { setupDiscovery, type Discovery, type SetupDiscovery } from "./discovery";
import { plain } from "./tui-view";

export type RequiredSetting = "approval_role" | "kube_cluster" | "model" | "beam_roles" | "beam_phase" | "alertmanager_service";
export type SetupMode = "full" | "missing" | "first" | "connect";
export function missingSettings(settings: Settings, required: RequiredSetting[]): string[] {
  return [...(!settings.proxy ? ["proxy"] : []), ...required.filter((key) => !settings[key])];
}

/** Pick up newly saved values without replacing the proxy of an active session. */
function withSavedSettings(initial: Settings, path = CONFIG_PATH): Settings {
  const saved = resolveSettings(loadConfig(path), {}, initial.proxy);
  const present = Object.fromEntries(Object.entries(initial).filter(([, value]) => value !== undefined));
  const { proxy, ...profile } = { ...saved, ...present };
  return { ...ProfileSchema.parse(profile), ...(proxy ? { proxy: normalizeProxy(proxy) } : {}) };
}

/** Collect locally, then atomically save; no Teleport resources are created. */
export async function setup(
  initial: Settings,
  required: RequiredSetting[] = [],
  { ask, emit = (line: string) => process.stderr.write(line + "\n"), path = CONFIG_PATH, mode = "full", discover = setupDiscovery, signal }: {
    ask: (prompt: string) => Promise<string>;
    emit?: (line: string) => void;
    path?: string;
    mode?: SetupMode;
    discover?: SetupDiscovery;
    signal?: AbortSignal;
  },
): Promise<Settings> {
  signal?.throwIfAborted();
  if (mode === "missing" || mode === "connect") {
    initial = withSavedSettings(initial, path);
    if (mode === "missing" && !missingSettings(initial, required).length) return initial;
  }
  emit(mode === "full" ? "Oncall setup. Enter keeps a saved value; '-' clears an optional setting." : mode === "first" || mode === "connect" ? "Connect Kubernetes alerts and choose a model." : "Complete the settings needed for this action.");
  let proxy = initial.proxy ? normalizeProxy(initial.proxy) : undefined;
  if (mode !== "full" && proxy) emit(`Using Teleport proxy: ${proxy}`);
  while (!proxy || mode === "full") {
    const answer = (await ask(`Teleport proxy${proxy ? ` [${proxy}]` : ""}: `)).trim();
    try {
      proxy = normalizeProxy(answer || proxy || "");
      break;
    } catch (error) { emit((error as Error).message); }
  }
  const { proxy: _proxy, ...previous } = initial;
  const profile: Profile = initial.proxy && normalizeProxy(initial.proxy) !== proxy ? {} : previous;
  async function field<K extends keyof Profile>(key: K, label: string, decode: (value: string) => unknown = (value) => value): Promise<void> {
    const current = profile[key];
    const display = Array.isArray(current) ? current.join(",") : current;
    while (true) {
      const raw = (await ask(`${label}${display ? ` [${display}]` : ""}: `)).trim();
      try {
        const value = raw === "-" ? undefined : raw ? decode(raw) : current;
        if (required.includes(key as RequiredSetting) && value === undefined) throw new Error(`${key} is required`);
        const parsed = ProfileFields[key].parse(value);
        // Let the next prompt remove a standing role that the new request role
        // replaces. The complete profile still validates before saving.
        if (key !== "approval_role" || mode === "missing") ProfileSchema.parse({ ...profile, [key]: parsed });
        Object.assign(profile, { [key]: parsed });
        return;
      } catch (error) { emit((error as Error).message); }
    }
  }
  async function choose<K extends "kube_cluster" | "alertmanager_service" | "model">(key: K, label: string, discovery: Discovery, hint: string, reselect = false) {
    signal?.throwIfAborted();
    const current = profile[key];
    if (current && !reselect) return;
    if (discovery.error) emit(discovery.error);
    const values = discovery.values.filter((value) => value.length <= 250 && !/[\r\n]/.test(value) && plain(value) === value && ProfileFields[key].safeParse(value).success);
    if (values.length === 1 && !current && !discovery.partial) {
      Object.assign(profile, { [key]: values[0] });
      emit(`Using ${label}: ${values[0]}`);
      return;
    }
    const shown = values.slice(0, 20);
    if (shown.length) {
      emit(`${label}:`);
      shown.forEach((value, index) => emit(`  ${index + 1}. ${value}`));
      if (values.length > shown.length) emit(`Showing ${shown.length} of ${values.length}; you can also type a value.`);
    } else emit(hint);
    while (true) {
      const answer = (await ask(`${label}${current ? ` [${plain(current)}]` : ""} ${shown.length ? `(number, value, or Enter to ${current ? "keep" : "skip"})` : `(value or Enter to ${current ? "keep" : "skip"})`}${current ? "; '-' clears" : ""}: `)).trim();
      if (!answer) return;
      if (answer === "-" && current) { delete profile[key]; return; }
      const numeric = shown.length && /^\d+$/.test(answer);
      const value = numeric ? shown[Number(answer) - 1] : answer;
      if (!value) { emit("Choose a listed number or enter a value."); continue; }
      const parsed = ProfileFields[key].safeParse(value);
      if (!parsed.success || value.length > 250 || /[\r\n]/.test(value) || plain(value) !== value) { emit(`Invalid ${label.toLowerCase()}. ${key === "model" ? "Use provider/model-id." : key === "alertmanager_service" ? "Use namespace/service:port." : "Enter a cluster name."}`); continue; }
      Object.assign(profile, { [key]: parsed.data });
      return;
    }
  }
  const roleList = (value: string) => value.split(",").map((name) => name.trim());
  if (mode === "missing") {
    const labels: Record<RequiredSetting, string> = {
      approval_role: "Write role to request for this change",
      kube_cluster: "Registered Kubernetes cluster",
      model: "Investigation model (provider/model-id)",
      beam_roles: "Beam roles, comma-separated (for example beam-user,oncall-reader)",
      beam_phase: "Tools phase that provides kubectl (for example oncall-tools)",
      alertmanager_service: "Alertmanager Kubernetes service, namespace/service:port",
    };
    for (const key of required) if (!profile[key]) await field(key, labels[key], key === "beam_roles" ? roleList : undefined);
  } else if (mode === "first" || mode === "connect") {
    const previousCluster = profile.kube_cluster;
    if (!profile.kube_cluster || mode === "connect") {
      emit("Looking for registered Kubernetes clusters...");
      await choose("kube_cluster", "Kubernetes cluster", await discover.clusters(proxy), "No accessible Kubernetes clusters found. Register one with Teleport, or enter its name.", mode === "connect");
    }
    if (profile.kube_cluster !== previousCluster && previousCluster) delete profile.alertmanager_service;
    if (profile.kube_cluster && (!profile.alertmanager_service || mode === "connect")) {
      emit(`Looking for Alertmanager in ${plain(profile.kube_cluster)}...`);
      await choose("alertmanager_service", "Alertmanager service", await discover.alertmanagers(proxy, profile.kube_cluster), "No accessible Alertmanager API found. Enter its Kubernetes service, or use an alert file.", mode === "connect");
    }
    if (!profile.model) {
      emit("Looking for available Beams models...");
      await choose("model", "Investigation model", await discover.models(proxy), "No Beams models found. Enter provider/model-id, or choose it when investigating.");
    }
  } else {
    required = [...required, "beam_roles", "beam_phase"];
    await field("approval_role", "Write role to request for changes (optional until submission)");
    emit("Beam roles are the only roles each beam gets. Include read access, for example beam-user,oncall-reader, and never the write role.");
    await field("beam_roles", "Beam roles (comma-separated)", roleList);
    await field("kube_cluster", "Default registered Kubernetes cluster (optional)");
    await field("model", "Investigation model, provider/model-id (optional until investigation)");
    await field("beam_phase", "Tools phase that provides kubectl (build it with tsh phase apply -f phase.yaml)");
    await field("alertmanager_service", "Alertmanager Kubernetes service, namespace/service:port (optional; alerts can also be loaded from a file)");
  }
  signal?.throwIfAborted();
  const validated = ProfileSchema.parse(profile);
  saveConfig(proxy, validated, path);
  emit(`Saved settings for ${proxy} in ${path}.`);
  return { ...validated, proxy };
}

export async function interactiveSetup(initial: Settings, required: RequiredSetting[] = [], mode: SetupMode = "missing"): Promise<Settings> {
  if (mode === "missing") {
    initial = withSavedSettings(initial);
    if (!missingSettings(initial, required).length) return initial;
  }
  if (!process.stdin.isTTY || !process.stderr.isTTY) {
    throw new Error(`Setup needs an interactive terminal. Run npm run oncall -- setup, edit ${CONFIG_PATH}, or supply the required CR_* environment variables.`);
  }
  if (!initial.proxy) {
    // A login is a hint, not a requirement. Setup also works before tsh login.
    const status = await runJson<TshStatus>(["tsh", "status", "--format=json"], { echo: false, timeoutMs: 5000 }).catch(() => undefined);
    const proxy = status?.active?.profile_url ?? status?.active?.proxy_url;
    if (proxy) initial = { ...initial, proxy: normalizeProxy(proxy) };
  }
  const readline = createInterface({ input: process.stdin, output: process.stderr });
  const abort = new AbortController();
  readline.on("SIGINT", () => abort.abort());
  readline.on("close", () => abort.abort());
  try {
    return await setup(initial, required, { ask: (prompt) => readline.question(prompt, { signal: abort.signal }), mode, signal: abort.signal });
  } catch (error) {
    if (abort.signal.aborted) throw new Error("Setup cancelled; configuration was not saved");
    throw error;
  } finally { readline.close(); }
}
