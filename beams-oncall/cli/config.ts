import { readFileSync, writeFileSync, renameSync, mkdirSync, rmSync } from "node:fs";
import { randomUUID } from "node:crypto";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import { parse, stringify } from "yaml";
import { z } from "zod";
import { environmentProfile, normalizeProxy, ProfileFields, ProfileSchema, type Profile, type Settings } from "../shared/profile";

export const CONFIG_PATH = process.env.ONCALLRC ?? join(homedir(), ".oncallrc");

// Saved settings always name their proxy, so they never apply to another tenant.
const FileSchema = z.object({ proxy: z.string(), ...ProfileFields }).strict();

export function parseConfig(input: unknown): Settings {
  if (input === null || input === undefined) return {};
  const { proxy, ...profile } = FileSchema.parse(input);
  return { proxy: normalizeProxy(proxy), ...ProfileSchema.parse(profile) };
}

export function loadConfig(path = CONFIG_PATH): Settings {
  try { return parseConfig(parse(readFileSync(path, "utf8"))); }
  catch (error) {
    if ((error as NodeJS.ErrnoException).code === "ENOENT") return {};
    const detail = error instanceof z.ZodError
      ? error.issues.map((issue) => `${issue.path.join(".") || "configuration"}: ${issue.message}`).join("; ")
      : (error as Error).message;
    throw new Error(`Invalid configuration in ${path}: ${detail}. Fix or delete the file, then run npm run oncall -- setup.`, { cause: error });
  }
}

export function resolveSettings(saved: Settings, env = process.env, selected?: string): Settings {
  const rawProxy = selected ?? env.CR_PROXY ?? env.TELEPORT_PROXY ?? saved.proxy;
  if (!rawProxy) return ProfileSchema.parse(environmentProfile(env));
  const proxy = normalizeProxy(rawProxy);
  if (saved.proxy && proxy !== saved.proxy) {
    throw new Error(`Saved settings belong to ${saved.proxy}, not ${proxy}. Run npm run oncall -- setup --proxy ${proxy} to replace them.`);
  }
  const { proxy: _saved, ...profile } = saved;
  return { ...ProfileSchema.parse({ ...profile, ...environmentProfile(env) }), proxy };
}

export function saveConfig(proxy: string, profile: Profile, path = CONFIG_PATH): Settings {
  const settings = parseConfig({ proxy, ...profile });
  mkdirSync(dirname(path), { recursive: true, mode: 0o700 });
  const temporary = `${path}.${randomUUID()}.tmp`;
  try {
    writeFileSync(temporary, stringify(settings), { flag: "wx", mode: 0o600 });
    renameSync(temporary, path);
  } finally { rmSync(temporary, { force: true }); }
  return settings;
}
