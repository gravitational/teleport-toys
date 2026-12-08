import { writeFileSync, mkdirSync, existsSync, rmSync, cpSync, chmodSync } from "node:fs";
import { join, dirname } from "node:path";
import { fileURLToPath } from "node:url";
import { nativeEnv } from "../shared/native";
import { getProxy, profileStateDir } from "../shared/settings";
import { echo, quoteShellArg, run, runJson, runOk, type RunOpts, type TshStatus } from "../shared/teleport";

export { getProxy } from "../shared/settings";
export const REPO = process.env.ONCALL_PROJECT_DIR ?? fileURLToPath(new URL("..", import.meta.url)).replace(/\/$/, "");

export function stateDir(): string {
  const directory = profileStateDir(getProxy());
  if (!existsSync(directory)) mkdirSync(directory, { recursive: true, mode: 0o700 });
  return directory;
}

export function step(msg: string) {
  echo(`▶ ${msg}`);
}

export async function currentUser(): Promise<string> {
  const status = await runJson<TshStatus>(
    ["tsh", "--proxy", getProxy(), "status", "--format", "json"],
    { echo: false, env: nativeEnv() },
  );
  return status?.active?.username ?? status?.username ?? "";
}

/** Read the native workload username rather than inferring it from a beam's alias. */
export async function beamUsername(beam: string): Promise<string | undefined> {
  return (await beamStatus(beam)).active?.username;
}

/** Read the beam's actual roles, including roles inherited through default delegation. */
export async function beamStatus(beam: string): Promise<TshStatus> {
  return JSON.parse(await beamExecOk(beam, ["tsh", "status", "--format=json"])) as TshStatus;
}

export async function requireRequestRoleNotStanding(beam: string, role: string): Promise<TshStatus> {
  const status = await beamStatus(beam);
  const roles = status.active?.roles;
  if (!Array.isArray(roles)) throw new Error("Cannot verify the beam's standing roles; check its native Teleport identity before submitting");
  if (roles.includes(role)) throw new Error(`The requested write role ${role} is already a standing role on beam ${beam}. Choose a separate requestable write role in settings.`);
  return status;
}

// ---- beams ---------------------------------------------------------------------

export interface BeamInfo {
  id: string;
  uuid: string;
  owner?: string;
  expires?: string;
  region?: string;
}

export async function createBeam(): Promise<BeamInfo> {
  const roles = process.env.CR_BEAM_ROLES?.trim(), phase = process.env.CR_BEAM_PHASE?.trim();
  // Without --roles Teleport would delegate every eligible role, and only the phase provides kubectl.
  if (!roles || !phase) throw new Error("Choose beam roles and the tools phase with npm run oncall -- setup, or set CR_BEAM_ROLES and CR_BEAM_PHASE");
  if (process.env.CR_APPROVAL_ROLE && roles.split(",").map((role) => role.trim()).includes(process.env.CR_APPROVAL_ROLE)) {
    throw new Error("The requested write role cannot be a standing beam role");
  }
  const beam = await runJson<BeamInfo>(
    ["tsh", "--proxy", getProxy(), "beams", "add", "--no-console", "--no-share-connected-accounts", "--format", "json", "--roles", roles, "--phase", phase],
    { timeoutMs: 180_000, env: nativeEnv() },
  );
  try {
    await waitForBeam(beam.id);
  } catch (error) {
    // Cleanup must not hide the original startup failure.
    await removeBeam(beam.uuid).catch(() => {});
    throw error;
  }
  return beam;
}

export async function listBeams(): Promise<BeamInfo[]> {
  return runJson<BeamInfo[]>(["tsh", "--proxy", getProxy(), "beams", "ls", "--format", "json"], { echo: false, env: nativeEnv() });
}

/** A new beam can take a few seconds before SSH accepts commands; retry a no-op until it does. */
export async function waitForBeam(beam: string, timeoutMs = 90_000): Promise<void> {
  const start = Date.now();
  let last = "";
  while (Date.now() - start < timeoutMs) {
    const r = await run(beamExecArgv(beam, ["true"]), { echo: false, timeoutMs: 30_000, env: nativeEnv() });
    if (r.code === 0) return;
    last = r.stderr.trim().split("\n").pop() ?? "";
    await new Promise((res) => setTimeout(res, 3000));
  }
  throw new Error(`beam ${beam} did not become reachable: ${last}`);
}

/** SSH joins the command into shell text; quote each argument before transport. */
export function beamExecArgv(beam: string, argv: string[]): string[] {
  return ["tsh", "--proxy", getProxy(), "beams", "exec", beam, "--", ...argv.map(quoteShellArg)];
}

type BeamExecOptions = Pick<RunOpts, "timeoutMs" | "echo">;

export async function beamExec(beam: string, argv: string[], opts: BeamExecOptions = {}) {
  return run(beamExecArgv(beam, argv), { timeoutMs: opts.timeoutMs ?? 600_000, echo: opts.echo, env: nativeEnv() });
}

/** Like beamExec but throws on non-zero exit. */
export async function beamExecOk(beam: string, argv: string[], opts: BeamExecOptions = {}): Promise<string> {
  const r = await beamExec(beam, argv, opts);
  if (r.code !== 0) throw new Error(`in beam ${beam}: ${argv.join(" ")} failed (exit ${r.code}): ${r.stderr.trim() || r.stdout.trim()}`);
  return r.stdout;
}

export async function beamScp(local: string, beam: string, remote: string): Promise<void> {
  await runOk(["tsh", "--proxy", getProxy(), "beams", "scp", local, `${beam}:${remote}`], { env: nativeEnv() });
}

/**
 * Reproducible init state for a beam: stage the given files under their target paths (relative
 * to /home/beams), tar.gz them, copy the archive once, extract it on the beam. One scp + one exec
 * instead of a copy per file, and the archive is the exact initial state (kept in ~/.oncall for the record).
 */
export async function beamInit(beam: string, entries: Array<{ local: string; remote: string }>, label: string): Promise<string> {
  const stage = join(stateDir(), `init-${label}`);
  rmSync(stage, { recursive: true, force: true });
  for (const e of entries) {
    const dest = join(stage, e.remote);
    mkdirSync(dirname(dest), { recursive: true });
    cpSync(e.local, dest, { recursive: true });
  }
  const archive = join(stateDir(), `init-${label}.tgz`);
  await runOk(["tar", "czf", archive, "-C", stage, "."], { echo: false });
  chmodSync(archive, 0o600);
  rmSync(stage, { recursive: true, force: true });
  await beamScp(archive, beam, "/home/beams/init.tgz");
  await beamExecOk(beam, ["tar", "xzf", "/home/beams/init.tgz", "-C", "/home/beams"]);
  await beamExec(beam, ["rm", "-f", "/home/beams/init.tgz"]);
  return archive;
}

/** Copy a file out of a beam (beam:remote → local). */
export async function beamScpFrom(beam: string, remote: string, local: string): Promise<void> {
  await runOk(["tsh", "--proxy", getProxy(), "beams", "scp", `${beam}:${remote}`, local], { env: nativeEnv() });
}

export async function removeBeam(beam: string): Promise<void> {
  // Native resource deletion can race the reconciler; retry comparison conflicts.
  for (let attempt = 0; attempt < 3; attempt++) {
    const removed = await run(["tsh", "--proxy", getProxy(), "beams", "rm", beam], { env: nativeEnv() });
    if (removed.code === 0 || /not found|does not exist/i.test(removed.stderr)) return;
    if (attempt < 2 && /condition failed|concurrently|compare failed/i.test(removed.stderr)) {
      await new Promise((resolve) => setTimeout(resolve, 300 * (attempt + 1)));
      continue;
    }
    throw new Error(`could not remove beam ${beam}: ${removed.stderr}`);
  }
}

export async function bundle(script: string): Promise<void> {
  await runOk(["npm", "run", "-s", script], { cwd: REPO, echo: false });
}
