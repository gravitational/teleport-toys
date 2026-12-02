import { randomUUID } from "node:crypto";
import { runnerCommand, type Operation } from "./cr";

/** Each logical operation keeps its ID across native SSH connection retries. */
export function runnerArgs(op: Operation | "status", expect?: string): string[] {
  return ["bash", "/home/beams/plan-runner/invoke.sh", runnerCommand(op),
    ...(op === "status" ? [] : ["--invocation", randomUUID()]),
    ...(expect ? ["--expect", expect] : [])];
}

export interface RunnerReply<S = unknown> {
  output: string;
  isError: boolean;
  denied?: boolean;
  status?: S;
}

export function parseRunnerReply<S>(stdout: string): RunnerReply<S> {
  const reply = JSON.parse(stdout) as RunnerReply<S>;
  if (typeof reply.output !== "string" || typeof reply.isError !== "boolean") {
    throw new Error("invalid response from native executor");
  }
  return reply;
}
