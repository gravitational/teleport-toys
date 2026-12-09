import { createHash } from "node:crypto";
import { homedir } from "node:os";
import { join } from "node:path";
import { normalizeProxy } from "./profile";

/** Resolve the proxy at use time so help needs no Teleport setup. */
export function getProxy(proxy = process.env.CR_PROXY ?? process.env.TELEPORT_PROXY): string {
  if (!proxy?.trim()) {
    throw new Error("Run npm run oncall -- setup or set CR_PROXY to your Teleport proxy (host:443).");
  }
  return normalizeProxy(proxy);
}

/** Keep request caches, plans, and logs isolated even when replacing a profile. */
export function profileStateDir(proxy: string, root = join(homedir(), ".oncall")): string {
  return join(root, "proxies", createHash("sha256").update(normalizeProxy(proxy)).digest("hex").slice(0, 16));
}
