import type { Agent, Run, Usage } from './types';

export const activeRun = (r: Pick<Run, 'state'>) => ['running', 'hold'].includes(r.state);
export const number = (n?: number) => (n ?? 0).toLocaleString();
// The existing wire field `provider` identifies the CLI harness, not the
// inference service behind it. Preserve unknown names for custom adapters.
export function providerLabel(value?: string) {
  if (!value) return 'Not configured';
  return ({ claude: 'Claude', codex: 'Codex', pi: 'Pi', exec: 'Custom' } as Record<string, string>)[value.toLowerCase()] || value;
}
export function harnessLabel(value?: string) {
  if (!value) return 'Harness not reported';
  return ({ claude: 'Claude Code', codex: 'Codex CLI', pi: 'Pi', exec: 'Custom command' } as Record<string, string>)[value.toLowerCase()] || value;
}
export function usageLabel(u?: Usage) {
  if (!u || (!u.reported_attempts && !u.reported)) return 'Not reported';
  return number(u.total_tokens) + (u.partial_tokens || !u.attempts || (u.reported_attempts ?? 0) < u.attempts ? ' · partial' : '');
}
export function costLabel(u?: Usage) {
  if (!u || (!u.costed_attempts && !u.cost_reported)) return 'Not reported';
  return '$' + (u.cost_usd ?? 0).toFixed(3) + (!u.attempts || (u.costed_attempts ?? 0) < u.attempts ? ' · partial' : '');
}
export function seconds(n?: number) {
  if (n === undefined || !Number.isFinite(n)) return 'Not reported';
  const s = Math.max(0, Math.floor(n));
  return s >= 60 ? Math.floor(s / 60) + 'm ' + s % 60 + 's' : s + 's';
}
export function clock(iso?: string) {
  const t = Date.parse(iso ?? '');
  return Number.isFinite(t) ? new Date(t).toISOString().slice(11, 19) : 'Unknown time';
}
// Local date and time, the way the Teleport web UI shows resource timestamps.
export function dateTime(iso?: string) {
  const t = Date.parse(iso ?? '');
  if (!Number.isFinite(t)) return 'Not recorded';
  return new Date(t).toLocaleString(undefined, { year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
}
export function relative(iso?: string, now = Date.now()) {
  const t = Date.parse(iso ?? '');
  if (!Number.isFinite(t)) return '';
  const s = Math.round((t - now) / 1000);
  const abs = Math.abs(s);
  if (abs < 45) return s < 0 ? 'just now' : 'in a few seconds';
  const [n, unit] = abs < 3600 ? [Math.floor(abs / 60), 'minute'] : abs < 86400 ? [Math.floor(abs / 3600), 'hour'] : [Math.floor(abs / 86400), 'day'];
  const text = `${n || 1} ${unit}${n === 1 || n === 0 ? '' : 's'}`;
  return s < 0 ? `${text} ago` : `in ${text}`;
}
export function duration(ms: number) {
  const s = Math.max(0, Math.floor(ms / 1000));
  const h = Math.floor(s / 3600), m = Math.floor(s / 60) % 60;
  return h ? `${h}h ${m}m` : m ? `${m}m ${s % 60}s` : `${s}s`;
}
// Time left before the run's deadline, or undefined when none is set.
export function remaining(v: Pick<Run, 'deadline'>, now = Date.now()) {
  const t = Date.parse(v.deadline ?? '');
  return Number.isFinite(t) ? t - now : undefined;
}
export function experimentName(v: { experiment_id?: string; experiment?: unknown }) {
  const id = v.experiment_id || (typeof v.experiment === 'string' && v.experiment !== '-' ? v.experiment : '');
  return id || 'Unknown experiment';
}
export function elapsed(v: Run, now = Date.now()) {
  const start = Date.parse(v.started ?? '');
  if (!activeRun(v) || !Number.isFinite(start)) return v.elapsed || 'Not reported';
  const s = Math.max(0, Math.floor((now - start) / 1000));
  return `${Math.floor(s / 3600)}:${String(Math.floor(s / 60) % 60).padStart(2, '0')}:${String(s % 60).padStart(2, '0')}`;
}
export function freshness(a: Agent, active: boolean, now = Date.now()) {
  const c = a.connection;
  if (c?.state === 'unreachable') return c.state;
  if (active && c?.observed && now - Date.parse(c.observed) > 15000) return 'stale';
  return c?.state || 'unknown';
}
export const resultKey = (v: Run, a: Agent) => v.id + ':' + a.alias;
export const newResult = (v: Run, a: Agent, seen: Record<string, string>) => Boolean(a.result_sequence && seen[resultKey(v, a)] !== a.result_sequence);
export function needsAttention(v: Run, a: Agent, seen: Record<string, string>, now = Date.now()) {
  return newResult(v, a, seen) || ['failed', 'timeout'].includes(a.execution?.phase ?? '') ||
    ['stale', 'unreachable'].includes(freshness(a, activeRun(v), now)) ||
    (v.blockers ?? []).some(b => !b.researcher || b.researcher === a.alias);
}
export function latestActivity(a: Agent) {
  if (a.execution?.current_tool) return a.execution.current_tool;
  const events = a.activity ?? [];
  const workKinds = new Set(['TOOL', 'OUTPUT', 'FAILOVER', 'DISCOVERY', 'CLAIM', 'HYPOTHESIS', 'CANDIDATE', 'ASK', 'ANSWER']);
  const event = [...events].reverse().find(e => workKinds.has(e.kind.toUpperCase())) ?? events.at(-1);
  return event ? `${event.kind}  ${event.text ?? ''}`.trim() : a.recent?.at(-1) || a.last_text || 'No activity reported';
}
export const communicationKinds = new Set(['ASK', 'ANSWER', 'REPLY', 'AGREE', 'CHALLENGE', 'HANDOFF', 'BROADCAST']);
export const findingKinds = new Set(['DISCOVERY', 'FAILED_ROUTE', 'CANDIDATE', 'HYPOTHESIS', 'CLAIM', 'ALERT']);
export function fileHref(v: Run, name: string) {
  return `/api/runs/${encodeURIComponent(v.id)}/artifacts/${name.split('/').map(encodeURIComponent).join('/')}`;
}
export function readSeen(): Record<string, string> {
  try {
    const value: unknown = JSON.parse(sessionStorage.getItem('beam-observer-seen') ?? '{}');
    if (value && typeof value === 'object' && !Array.isArray(value)) {
      return Object.fromEntries(Object.entries(value).filter(([, v]) => typeof v === 'string'));
    }
  } catch { /* Restricted storage must not prevent observing. */ }
  return {};
}
