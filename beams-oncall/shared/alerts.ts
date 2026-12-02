import { readFileSync } from "node:fs";
import { z } from "zod";
import { kubeCommand, nativeEnv } from "./native";
import { runOk } from "./teleport";

const AlertSchema = z.object({
  labels: z.record(z.string(), z.string()).refine((labels) => Boolean(labels.alertname), "alertname label is required"),
  annotations: z.record(z.string(), z.string()).default({}),
  startsAt: z.string().optional(),
  fingerprint: z.string().optional(),
  status: z.object({ state: z.string().optional() }).optional(),
});
/** sourceCluster is attached locally for live alerts; it is never read from alert JSON. */
export type Alert = z.infer<typeof AlertSchema> & { sourceCluster?: string };

/** Accept an Alertmanager API array, webhook envelope, or a single alert. */
export function parseAlerts(input: unknown): Alert[] {
  const raw = input && typeof input === "object" && "alerts" in input ? input.alerts : input;
  return z.array(AlertSchema).parse(Array.isArray(raw) ? raw : [raw]);
}

export interface AlertSource {
  file?: string;
  proxy: string;
  cluster?: string;
  /** Explicit tenant-owned namespace/service:port; the app assumes no installation names. */
  service?: string;
}

export async function fetchAlerts(source: AlertSource): Promise<Alert[]> {
  if (source.file) return parseAlerts(JSON.parse(readFileSync(source.file, "utf8")));
  if (!source.service) return [];
  if (!source.cluster) throw new Error("Choose a registered Kubernetes cluster in setup to read Alertmanager");
  const [namespace, service] = source.service.split("/");
  const path = `/api/v1/namespaces/${namespace}/services/${service}/proxy/api/v2/alerts?active=true&silenced=false&inhibited=false`;
  const output = await runOk(kubeCommand(source.cluster, "kubectl", ["get", "--raw", path], source.proxy), { echo: false, env: nativeEnv() });
  return parseAlerts(JSON.parse(output)).map((alert) => ({ ...alert, sourceCluster: source.cluster, labels: { ...alert.labels, cluster: alert.labels.cluster || source.cluster! } }));
}

export function alertTitle(alert: Alert): string {
  const labels = alert.labels;
  const resource = labels.deployment || labels.pod || labels.job || labels.instance;
  return [labels.alertname, labels.namespace, resource].filter(Boolean).join(" · ");
}
