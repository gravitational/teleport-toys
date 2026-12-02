import { parseAlerts } from "../shared/alerts";
import { kubeCommand, nativeEnv } from "../shared/native";
import { ProfileFields } from "../shared/profile";
import { runJson } from "../shared/teleport";

export type Discovery = { values: string[]; error?: string; partial?: boolean };
export interface SetupDiscovery {
  clusters(proxy: string): Promise<Discovery>;
  alertmanagers(proxy: string, cluster: string): Promise<Discovery>;
  models(proxy: string): Promise<Discovery>;
}

const timeoutMs = 10_000;
const opts = () => ({ echo: false, timeoutMs, env: nativeEnv() });
const distinct = (values: string[]) => [...new Set(values)].sort();

/** Discovery is read-only. An unavailable catalog never prevents manual setup. */
export const setupDiscovery: SetupDiscovery = {
  async clusters(proxy) {
    try {
      const result = await runJson<unknown>(["tsh", "--proxy", proxy, "kube", "ls", "--format=json"], opts());
      if (!Array.isArray(result)) throw new Error("invalid cluster list");
      return { values: distinct(result.flatMap((item) => typeof item?.kube_cluster_name === "string" && item.kube_cluster_name.trim() ? [item.kube_cluster_name] : [])) };
    } catch {
      return { values: [], error: "Could not list Kubernetes clusters through Teleport. Check your login and cluster access." };
    }
  },
  async alertmanagers(proxy, cluster) {
    try {
      const result = await runJson<{ items?: unknown }>(kubeCommand(cluster, "kubectl", ["get", "services", "--all-namespaces", "-o", "json"], proxy), opts());
      if (!Array.isArray(result.items)) throw new Error("invalid service list");
      const candidates: string[] = [];
      for (const service of result.items) {
        const name = service?.metadata?.name, namespace = service?.metadata?.namespace;
        const labels = service?.metadata?.labels ?? {};
        if (typeof name !== "string" || typeof namespace !== "string" || !/alertmanager/i.test(`${name} ${labels["app.kubernetes.io/name"] ?? ""} ${labels.app ?? ""}`)) continue;
        const ports = Array.isArray(service?.spec?.ports) ? service.spec.ports : [];
        const web = ports.filter((port: any) => (port.protocol === undefined || port.protocol === "TCP") && Number.isInteger(port.port) && port.port > 0 && port.port <= 65535 &&
          (port.port === 9093 || /^(https?|https?-web|web)$/i.test(port.name ?? "") || port.appProtocol === "http" && !/metrics|reloader/i.test(port.name ?? "")));
        if (!web.length && ports.length === 1 && (ports[0]?.protocol === undefined || ports[0]?.protocol === "TCP") && Number.isInteger(ports[0]?.port)) web.push(ports[0]);
        for (const port of web) {
          const candidate = `${namespace}/${name}:${port.port}`;
          if (ProfileFields.alertmanager_service.safeParse(candidate).success) candidates.push(candidate);
        }
      }
      // Confirm the actual API and access; names alone don't establish either.
      const unique = distinct(candidates);
      const verified = await Promise.all(unique.slice(0, 20).map(async (candidate) => {
        const [namespace, service] = candidate.split("/");
        const path = `/api/v1/namespaces/${namespace}/services/${service}/proxy/api/v2/alerts?active=true&silenced=false&inhibited=false`;
        try {
          parseAlerts(await runJson<unknown>(kubeCommand(cluster, "kubectl", ["get", "--raw", path], proxy), opts()));
          return candidate;
        } catch { return undefined; }
      }));
      const partial = unique.length > 20;
      return { values: verified.filter((value): value is string => value !== undefined),
        ...(partial ? { partial, error: "Only the first 20 Alertmanager candidates were checked; you can enter another service manually." } : {}) };
    } catch {
      return { values: [], error: "Could not discover Alertmanager services. Check kubectl and your Kubernetes service-list permissions." };
    }
  },
  async models(proxy) {
    try {
      const result = await runJson<unknown>(["tsh", "--proxy", proxy, "apps", "ls", "--format=json"], opts());
      if (!Array.isArray(result)) throw new Error("invalid application list");
      const values: string[] = [];
      for (const app of result) {
        const inference = app?.spec?.inference;
        const provider = inference?.format;
        if (app?.sub_kind !== "llm" || !["anthropic", "openai"].includes(provider) || !Array.isArray(inference.models)) continue;
        const aliases = new Set(inference.models.map((model: any) => model?.provider_name).filter((name: unknown) => typeof name === "string"));
        for (const model of inference.models) {
          if (typeof model?.name !== "string" || (!model.provider_name && aliases.has(model.name))) continue;
          const name = `${provider}/${model.name}`;
          if (ProfileFields.model.safeParse(name).success) values.push(name);
        }
      }
      return { values: distinct(values) };
    } catch {
      return { values: [], error: "Could not list Beams models through Teleport. You can enter a model manually." };
    }
  },
};
