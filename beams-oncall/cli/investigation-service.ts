import { setTimeout as delay } from "node:timers/promises";
import { InvestigationResultSchema, type InvestigationResult } from "../shared/investigation";
import { type RunResult } from "../shared/teleport";
import { terminalText } from "../shared/text";

type Exec = (argv: string[]) => Promise<RunResult>;
const DIR = "/home/beams/investigate";

// Exit status covers startup errors before the agent can write result.json.
const PROBE = `
const fs = require('node:fs');
function read(name) {
  try { return fs.readFileSync('${DIR}/' + name, 'utf8'); }
  catch (e) { if (e.code !== 'ENOENT') throw e; return null; }
}
const result = read('result.json');
const exit = read('exit-code');
process.stdout.write(JSON.stringify({ result: result === null ? null : JSON.parse(result), exit }));
`;

export async function runInvestigationService(
  exec: Exec,
  cluster: string,
  emit: (output: string) => void,
  { timeoutMs = 20 * 60_000, pollMs = 2000 } = {},
): Promise<InvestigationResult> {
  const deadline = Date.now() + timeoutMs;
  async function readCommand(argv: string[], description: string) {
    for (let attempt = 0; ; attempt++) {
      const result = await exec(argv);
      if (result.code === 0) return result;
      const detail = result.stderr || result.stdout;
      const transient = /connection error|connection (?:reset|refused|closed)|transport:|context deadline exceeded|i\/o timeout|unexpected eof|ssh (?:disconnected|handshake failed)|dial tcp/i.test(detail);
      if (!transient || attempt >= 2 || Date.now() >= deadline) throw new Error(`${description}: ${detail}`);
      emit("Connection interrupted; retrying the investigation status check.\n");
      await delay(Math.min(pollMs, Math.max(0, deadline - Date.now())));
    }
  }
  const probe = async (): Promise<InvestigationResult | undefined> => {
    const read = await readCommand(["node", "-e", PROBE], "could not read investigation result");
    const status = JSON.parse(read.stdout) as { result: unknown; exit: string | null };
    if (status.result !== null) return InvestigationResultSchema.parse(status.result);
    if (status.exit !== null) throw new Error(`investigator exited ${status.exit.trim()} without a result`);
  };
  try {
    const started = await exec(["beamctl", "start", "--name", "investigator", "--", "bash", `${DIR}/run.sh`, cluster]);
    if (started.code !== 0) throw new Error(`could not start investigator: ${started.stderr || started.stdout}`);
    while (Date.now() < deadline) {
      let result = await probe();
      if (result) return result;
      const services = await readCommand(["beamctl", "list"], "could not check investigator service");
      if (!/^investigator\s+\(running(?:\s|\))/m.test(services.stdout)) {
        // Completion can race the first probe. Read the atomic result once more.
        result = await probe();
        if (result) return result;
        throw new Error(`investigator service stopped without a result: ${services.stdout.trim()}`);
      }
      await delay(Math.min(pollMs, Math.max(0, deadline - Date.now())));
    }
    throw new Error(`investigation timed out after ${timeoutMs / 1000} seconds; inspect the beam's service logs`);
  } catch (error) {
    // A failed client must not leave an unbounded agent running in the beam.
    await exec(["beamctl", "stop", "investigator"]).catch(() => {});
    throw error;
  } finally {
    const logs = await exec(["beamctl", "logs", "investigator"]).catch(() => undefined);
    if (logs?.code === 0 && logs.stdout) emit(terminalText(logs.stdout));
  }
}
