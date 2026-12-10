// JSON read model served by internal/swarm/view.go. Optional values also cover
// historical runs created before observer telemetry was added.
export interface Usage {
  accounting_version?: number;
  attempts?: number;
  reported_attempts?: number;
  costed_attempts?: number;
  reported?: boolean;
  cost_reported?: boolean;
  partial_tokens?: boolean;
  input_tokens?: number;
  output_tokens?: number;
  cache_read_tokens?: number;
  cache_write_tokens?: number;
  total_tokens?: number;
  cost_usd?: number;
}
export interface Execution {
  phase?: string;
  // Legacy wire name for the CLI harness. It does not identify the LLM gateway.
  provider?: string;
  model_source?: string;
  source?: string;
  cli_version?: string;
  current_tool?: string;
  elapsed_seconds?: number;
  tool_seconds?: number;
  timing_complete?: boolean;
  response_tps?: number;
  last_request_tokens?: number;
  event_gap?: boolean;
  session_mode?: string;
  native_session?: string;
}
export interface Activity { utc?: string; kind: string; text?: string; beam?: string }
export interface Worker {
  id: string; state: string; provider?: string; model?: string; effort?: string;
  task?: string; result?: string; error?: string; result_sha256?: string;
  parent_worker?: string; started?: string; finished?: string; usage?: Usage; execution?: Execution;
}
export interface Agent {
	budget?: Budget;
  alias: string; state: string; provider?: string; model?: string; effort?: string;
  round?: number; score?: string; exit_status?: string; last_text?: string; recent?: string[];
  execution?: Execution;
  connection?: { state?: string; observed?: string; error?: string };
  usage?: Usage; root_usage?: Usage; worker_usage?: Usage;
  report?: string; report_sha256?: string; report_truncated?: boolean;
  result_sequence?: string; activity?: Activity[]; subagents?: Worker[];
}
export interface Message { id: string; utc: string; from: string; alias: string; to?: string; kind: string; text: string }
export interface Artifact { name: string; bytes: number }
export interface Experiment {
  budget?: BudgetPolicy;
  final_summary?: SummaryPolicy;
  live_summary?: LiveSummaryPolicy;
  id?: string; summary?: string; communication?: string; artifacts?: string; memory?: string;
  memory_namespace?: string; subagents?: boolean; subagent_concurrent?: number;
  subagent_total?: number; subagent_depth?: number; agents?: number; deadline?: string;
  turn_timeout?: string; runner?: string; provider?: string; model?: string;
  fallback_provider?: string; fallback_model?: string; allowed_domains?: string[]; denied_domains?: string[];
  context?: string; version?: string; seed?: number;
}
export interface Verifier {
  configured?: boolean; review_required?: boolean; require_independent?: boolean;
  scope?: string; mode?: string; reached?: boolean; confirmations?: number; needed?: number;
  first_agent?: string; first_at?: string;
}
export interface Overview {
  headline?: string; working?: number; verified?: number; idle?: number; errored?: number;
  discoveries?: number; hypotheses?: number; candidates?: number; claims?: number;
  questions?: number; replies?: number; challenges?: number; handoffs?: number;
  agreements?: number; broadcasts?: number; findings?: Message[];
}
export type Tone = 'info' | 'success' | 'warning' | 'danger' | 'neutral';
export type RunAction = 'stop' | 'hold' | 'resume' | 'review';
// The one answer for a run: what happened, why, and what to do next.
// Automatic cleanup after a run whose swarm process exited (internal/swarm/reconcile.go).
export interface Cleanup { attempts?: number; last_attempt?: string; last_error?: string; next_attempt?: string; finished?: string }
export interface Outcome { key: string; label: string; tone: Tone; detail: string; next?: string; actions?: RunAction[]; cleanup?: Cleanup }
export interface Stage { key: string; label: string; since?: string; step: number; steps: number }
export interface Run {
  budget?: Budget;
  summary?: { master: string; status: string; report?: string; error?: string; usage?: Usage; budget?: Budget };
  live_summary?: LiveSummary;
  id: string; experiment_id?: string; launched_by?: string; goal?: string; experiment?: Experiment | null;
  outcome?: Outcome; stage?: Stage; failure?: string; ended?: string;
  state: string; started?: string; elapsed?: string; deadline?: string; limit?: string;
  agents: number; verdict?: string; termination?: string; valid?: boolean; observed?: string;
  usage?: Usage; verifier?: Verifier; overview?: Overview; researchers?: Agent[] | null;
  messages?: Message[] | null; journal?: Activity[] | null; artifacts?: Artifact[] | null;
  event_window?: { total?: number; shown?: number };
  deliveries?: { from: string; to?: string; sha256?: string; status: string; utc?: string }[];
  blockers?: { id?: string; utc?: string; blocker?: string; researcher?: string; note?: string }[];
  fingerprint?: Record<string, string>;
}
export interface Budget {
  limit_usd: number; estimated_usd: number; reserved_usd: number; uncertain_usd: number;
  remaining_usd: number; requests: number; denied: number; stop_reason?: string;
  observed_beams?: number; total_beams?: number; uncapped?: boolean; summary_estimated_usd?: number;
  live_summary_estimated_usd?: number;
  pending_requests?: number; unmeasured_requests?: number; untracked_invocations?: number;
}
export interface BudgetPolicy {
  agent_budget_usd: number;
}
export interface SummaryPolicy {
  enabled: boolean; master: string;
}
// Live summaries written by the run's supervisor (internal/swarm/live_summary.go).
// The model writes the prose; every figure on the page comes from the run itself.
export interface LiveSummaryPolicy { enabled: boolean; provider: string; model: string; interval: string; budget_usd: number }
export interface LiveCitation { id: string; source: string; who?: string; kind?: string; utc?: string; text: string }
export interface LiveResearcher { alias: string; focus: string; signal: string; filled?: boolean; evidence?: LiveCitation[] }
export interface LiveFinding { text: string; status: string; by?: string[]; evidence: LiveCitation[] }
export interface LiveAttention { level: 'info' | 'warning' | 'critical'; text: string; evidence: LiveCitation[] }
export interface LiveSummaryUpdate {
  sequence: number; generated: string; evidence_through?: string; mode: 'update' | 'rebuild' | 'closing';
  prompt_version: string; provider: string; model: string; stage?: string; new_events: number;
  attempts: number; latency_ms: number; usage?: Usage;
  headline: string; status: string; since_last: string[]; researchers: LiveResearcher[];
  findings: LiveFinding[]; attention: LiveAttention[]; next?: string;
}
export interface LiveSummary {
  status: 'starting' | 'ok' | 'error' | 'paused' | 'unavailable' | 'final' | 'stopped';
  detail?: string; updating?: boolean; provider: string; model: string; prompt_version: string;
  interval_seconds: number; budget_usd: number; priced: boolean; updates: number; failures?: number;
  started: string; updated: string; retry_at?: string; usage?: Usage; budget?: Budget; latest?: LiveSummaryUpdate;
}
export interface RunSummary {
  budget?: Budget;
  id: string; experiment: string; experiment_id?: string; agents: number; state: string; duration: string;
  started?: string; ended?: string; verdict?: string; first_pass?: string; termination?: string;
  outcome?: Outcome; stage?: Stage;
}
export interface PoolResearcher {
  alias: string; uuid?: string; region?: string; state: string; run_id?: string;
  expires?: string; recorded_at?: string;
}
export type Judging = 'automatic' | 'review' | 'none';
export interface Definition {
  budget?: BudgetPolicy;
  final_summary?: SummaryPolicy;
  live_summary?: LiveSummaryPolicy;
  id: string; name: string; example?: boolean; goal?: string; agents?: number; deadline?: string; judging?: Judging; error?: string;
}
export interface Workspace {
  user?: string; cluster?: string; researchers: PoolResearcher[]; experiments: Definition[]; error?: string;
  controller?: Controller;
  // access is 'teleport' when Teleport verified the viewer; roles are the operator roles that admitted them.
  access?: 'teleport'; roles?: string[];
}
export interface Controller {
  id?: string; generation?: number; role?: string; beam?: string; expires?: string; drain_at?: string;
  successor?: string; heartbeat?: string; host: string; writes: string; remaining?: string;
  detail: string; next?: string; error?: string; url?: string;
}
// A swarm launched from this dashboard. starting: no run id yet.
export interface Launch {
  id: string; experiment: string; by?: string; started: string;
  state: 'starting' | 'started' | 'exited' | 'failed'; run_id?: string; error?: string; login?: string; log: string;
}
export interface ExperimentDetail {
  revision?: string;
  runner?: { primary: NativeRunner; fallback: NativeRunner[] };
  name: string; id: string; file: string; goal?: string; agents?: number; deadline: string;
  turn_timeout?: string; max_rounds?: number; containment: string; setup: string[] | null; teardown: number; error?: string;
  judging: { kind: Judging; summary: string; checks: string[] | null; confirmations: number; stop_on_pass: boolean; independent?: boolean };
  research?: Experiment | null;
}
export interface NativeRunner { provider: string; model: string; custom?: boolean }
export type BeamUse = 'controller' | 'lab' | 'in_run' | 'cleanup' | 'available' | 'not_in_pool';
export interface BeamRow { alias: string; uuid?: string; region?: string; phase?: string; owner?: string; created?: string; expires?: string; use: BeamUse; run_id?: string }
export interface BeamsView {
  state: 'ok' | 'login_required' | 'unavailable'; message?: string; login?: string;
  host: string; user?: string; checked: string; beams: BeamRow[];
}
