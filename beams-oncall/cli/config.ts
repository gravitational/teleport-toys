import { readFileSync, writeFileSync, renameSync, mkdirSync, rmSync } from "node:fs";
import { randomUUID } from "node:crypto";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import { parse, stringify } from "yaml";
import { z } from "zod";
import { environmentProfile, normalizeProxy, ProfileFields, ProfileSchema, type Profile, type Settings } from "../shared/profile";

export const CONFIG_PATH = process.env.ONCALLRC ?? join(homedir(), ".oncallrc");
export interface ConfigFile {
  version: 1;
  active_proxy?: string;
  proxies: Record<string, Profile>;
}

// Enrollment labels belonged to the development helper, not an operator profile.
// Ignore previously saved values without rewriting the file during loading.
const StoredProfileSchema = z.preprocess((value) => {
  if (value && typeof value === "object" && !Array.isArray(value) && "kube_labels" in value) {
    const { kube_labels: _labels, ...profile } = value;
    return profile;
  }
  return value;
}, ProfileSchema);

const FileSchema = z.object({
  version: z.literal(1), active_proxy: z.string().optional(), proxies: z.record(z.string(), StoredProfileSchema),
}).strict();

const LegacySchema = z.object({
  proxy: z.string().optional(),
  ...ProfileFields,
  // Old presentation, dedicated reviewer, and development-helper settings are ignored.
  ...Object.fromEntries([
    "editor", "attach", "refresh_every", "target", "reviewer", "reviewer_home",
    "reviewer_auth", "hide_closed_after", "silence_minutes", "kube_labels",
  ].map((key) => [key, z.unknown().optional()])),
}).strict();

export function parseConfig(input: unknown): ConfigFile {
  // Migrate the previous flat file without inventing missing roles or models.
  if (input === null || input === undefined) return { version: 1, proxies: {} };
  if (typeof input === "object" && !Array.isArray(input) && !("version" in input) && !("proxies" in input) && !("active_proxy" in input)) {
    const legacy = LegacySchema.parse(input);
    // Unscoped legacy values must not become defaults for an arbitrary tenant.
    // Setup will collect a proxy; loading never rewrites the original file.
    if (!legacy.proxy?.trim()) return { version: 1, proxies: {} };
    const proxy = normalizeProxy(legacy.proxy);
    const keys = Object.keys(ProfileFields) as Array<keyof Profile>;
    const fields = Object.fromEntries(keys.filter((key) => legacy[key] !== undefined).map((key) => [key, legacy[key]]));
    return { version: 1, active_proxy: proxy, proxies: { [proxy]: ProfileSchema.parse(fields) } };
  }
  const doc = FileSchema.parse(input);
  const entries = Object.entries(doc.proxies);
  if (entries.length > 1) throw new Error("only one proxy profile is supported; keep one entry under proxies");
  const proxies = Object.fromEntries(entries.map(([key, profile]) => [normalizeProxy(key), profile]));
  const active_proxy = doc.active_proxy ? normalizeProxy(doc.active_proxy) : undefined;
  if (entries.length && (!active_proxy || !Object.hasOwn(proxies, active_proxy))) throw new Error("active_proxy must select the saved proxy profile");
  if (!entries.length && active_proxy) throw new Error("active_proxy has no saved profile");
  return { version: 1, ...(active_proxy ? { active_proxy } : {}), proxies };
}

export function loadConfig(path = CONFIG_PATH): ConfigFile {
  try { return parseConfig(parse(readFileSync(path, "utf8"))); }
  catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return { version: 1, proxies: {} };
    const detail = error instanceof z.ZodError
      ? error.issues.map((issue) => `${issue.path.join(".") || "configuration"}: ${issue.message}`).join("; ")
      : (error as Error).message;
    throw new Error(`Invalid configuration in ${path}: ${detail}`, { cause: error });
  }
}

export function resolveSettings(doc: ConfigFile, env = process.env, selected?: string): Settings {
  const rawProxy = selected ?? env.CR_PROXY ?? env.TELEPORT_PROXY ?? doc.active_proxy;
  if (!rawProxy) return ProfileSchema.parse(environmentProfile(env));
  const proxy = normalizeProxy(rawProxy);
  if (doc.active_proxy && proxy !== doc.active_proxy) {
    throw new Error(`Saved settings belong to ${doc.active_proxy}, not ${proxy}. Run npm run oncall -- setup --proxy ${proxy} to replace the single proxy profile.`);
  }
  return { ...ProfileSchema.parse({ ...doc.proxies[proxy], ...environmentProfile(env) }), proxy };
}

export function saveConfig(proxy: string, profile: Profile, path = CONFIG_PATH): ConfigFile {
  proxy = normalizeProxy(proxy);
  const doc = parseConfig({ version: 1, active_proxy: proxy, proxies: { [proxy]: ProfileSchema.parse(profile) } });
  mkdirSync(dirname(path), { recursive: true, mode: 0o700 });
  const temporary = `${path}.${randomUUID()}.tmp`;
  try {
    writeFileSync(temporary, stringify(doc), { flag: "wx", mode: 0o600 });
    renameSync(temporary, path);
  } finally { rmSync(temporary, { force: true }); }
  return doc;
}
