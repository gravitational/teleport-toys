import { z } from "zod";

/** Canonical proxy keys keep spelling and default ports from creating new profiles. */
export function normalizeProxy(value: string): string {
  const url = new URL(value.includes("://") ? value.trim() : `https://${value.trim()}`);
  if (url.protocol !== "https:" || !url.hostname || url.username || url.password || url.pathname !== "/" || url.search || url.hash) {
    throw new Error("proxy must be a Teleport HTTPS host, optionally with a port");
  }
  return `${url.hostname}:${url.port || "443"}`;
}

const text = z.string().trim().min(1);
const role = text.refine((value) => !/[\s,\x00-\x1f]/.test(value) && !value.startsWith("-"), "enter one role name without commas or whitespace");
export const ProfileFields = {
  beam_roles: z.array(role).min(1).optional(),
  approval_role: role.optional(),
  kube_cluster: text.optional(),
  alertmanager_service: text.regex(/^[a-z0-9](?:[a-z0-9-]*[a-z0-9])?\/[a-z0-9](?:[a-z0-9-]*[a-z0-9])?(?::[a-z0-9-]+)?$/, "use namespace/service:port").optional(),
  beam_phase: text.optional(),
  model: text.regex(/^[^/\s]+\/\S+$/, "use provider/model-id").optional(),
  thinking: z.enum(["off", "minimal", "low", "medium", "high", "xhigh"]).optional(),
  request_duration: text.regex(/^(?:\d+(?:\.\d+)?(?:ms|s|m|h))+$/, "use a duration such as 30m or 1h").optional(),
};
export const ProfileSchema = z.object(ProfileFields).strict().superRefine((profile, ctx) => {
  if (profile.approval_role && profile.beam_roles?.includes(profile.approval_role)) {
    ctx.addIssue({ code: z.ZodIssueCode.custom, path: ["beam_roles"], message: "the requested write role cannot be a standing beam role" });
  }
  if (new Set(profile.beam_roles).size !== (profile.beam_roles?.length ?? 0)) {
    ctx.addIssue({ code: z.ZodIssueCode.custom, path: ["beam_roles"], message: "duplicate beam role" });
  }
});

export type Profile = z.infer<typeof ProfileSchema>;
export type Settings = Profile & { proxy?: string };

export const ENV_FIELDS = {
  beam_roles: "CR_BEAM_ROLES", approval_role: "CR_APPROVAL_ROLE", kube_cluster: "CR_KUBE_CLUSTER",
  alertmanager_service: "CR_ALERTMANAGER_SERVICE",
  beam_phase: "CR_BEAM_PHASE", model: "CR_MODEL", thinking: "CR_THINKING",
  request_duration: "CR_REQUEST_DURATION",
} as const;

export function environmentProfile(env: NodeJS.ProcessEnv): Partial<Profile> {
  const values: Record<string, unknown> = {};
  for (const [key, name] of Object.entries(ENV_FIELDS)) {
    const value = env[name]?.trim();
    if (env[name] === undefined) continue;
    values[key] = !value ? undefined : key === "beam_roles" ? value.split(",").map((name) => name.trim()) : value;
  }
  return values;
}

/** Apply a fully resolved profile; omitted fields must not leak in from an old one. */
export function applySettings(settings: Settings, env = process.env): void {
  if (settings.proxy) env.CR_PROXY = normalizeProxy(settings.proxy);
  else delete env.CR_PROXY;
  for (const [key, name] of Object.entries(ENV_FIELDS)) {
    const value = settings[key as keyof Profile];
    if (value === undefined) delete env[name];
    else env[name] = Array.isArray(value) ? value.join(",") : value;
  }
}
