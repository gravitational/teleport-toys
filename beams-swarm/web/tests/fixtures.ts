import type { Page } from '@playwright/test';
import type { BeamsView, ExperimentDetail, Launch, LiveCitation, LiveSummary, LiveSummaryUpdate, Run, RunSummary, Workspace } from '../src/types';

export function demoOutcome(state: 'running' | 'hold' | 'finished' | 'passed' = 'running') {
  if (state === 'hold') return { key: 'held', label: 'On hold', tone: 'warning' as const, detail: 'Researchers pause after their current turn.', next: 'Resume to continue, or Stop to end the run.', actions: ['resume', 'stop'] as const };
  if (state === 'passed') return { key: 'passed', label: 'Passed', tone: 'success' as const, detail: 'The automatic checks succeeded.', next: 'Review the evidence if you need the details.' };
  if (state === 'finished') return { key: 'not_reached', label: 'Goal not reached', tone: 'neutral' as const, detail: 'The deadline ended before the checks passed.', next: 'Read the evidence, or start another run.' };
  return { key: 'running', label: 'Running', tone: 'info' as const, detail: 'Researchers are working toward the goal.', next: 'Hold pauses them. Stop ends the swarm.', actions: ['hold', 'stop'] as const };
}

function ago(ms: number) {
  return new Date(Date.now() - ms).toISOString();
}

export function demoRun(id = 'run-demo001', experiment = 'deployment-readiness'): Run {
  const now = new Date().toISOString();
  const usage = { accounting_version: 2, attempts: 1, reported_attempts: 1, costed_attempts: 1, reported: true, cost_reported: true, input_tokens: 8000, output_tokens: 2400, cache_read_tokens: 3200, total_tokens: 13600, cost_usd: 0.14 };
  return {
    id, experiment_id: experiment, state: 'running', valid: true, agents: 20,
    started: new Date(Date.now() - 300000).toISOString(), limit: '4h',
    outcome: demoOutcome(), stage: { key: 'researching', label: 'Researching', step: 4, steps: 6 },
    goal: 'Assess release readiness. Gather evidence from service documentation, deployment configuration, and test reports. Share findings and produce a clear recommendation.',
    experiment: { summary: 'Assess release readiness with independent researchers on Teleport Beams.', communication: 'board', artifacts: 'shared', memory: 'experiment', runner: 'claude → codex', provider: 'claude', model: 'claude-opus-4-6', fallback_provider: 'codex', fallback_model: 'gpt-5.4', subagents: true, subagent_concurrent: 3, subagent_total: 12, subagent_depth: 1, deadline: '4h', version: '3' },
    verifier: { configured: true, confirmations: 0, needed: 2, reached: false, scope: 'guest', mode: 'all', require_independent: true },
    overview: { headline: 'Researchers are gathering evidence. The verifier is waiting for independently confirmed results.', discoveries: 18, hypotheses: 8, candidates: 4, claims: 0, questions: 14, replies: 9, handoffs: 3, agreements: 2, broadcasts: 1 },
    usage: { ...usage, attempts: 20, reported_attempts: 20, costed_attempts: 20, total_tokens: 272000, cost_usd: 2.8 },
    researchers: Array.from({ length: 20 }, (_, i) => ({
      alias: ['tidal-memory', 'warm-orbit', 'quiet-cosmos', 'bright-signal', 'swift-current'][i] || `researcher-${i + 1}`,
      state: 'running', provider: i % 2 ? 'codex' : 'claude', model: i % 2 ? 'gpt-5.4' : 'claude-opus-4-6', effort: 'high', round: 3,
      usage, root_usage: usage,
      execution: { phase: i === 2 ? 'failed' : i % 3 ? 'working' : 'tool', current_tool: ['Read deployment config', 'Compare test reports', 'Inspect service documentation'][i % 3], elapsed_seconds: 87, tool_seconds: 24, timing_complete: true, response_tps: 38.1, source: 'provider_events', session_mode: 'fresh' },
      connection: { state: 'observed', observed: now },
      result_sequence: i === 1 ? 'result-1' : undefined,
      report: 'Reviewed deployment configuration and the latest test reports. Two services have complete release evidence. A third needs an updated rollback procedure before the release can be recommended.',
      activity: [
        { utc: ago(280000 - i * 3500), kind: 'tool', text: 'Read deployment configuration' },
        { utc: ago(190000 - i * 2800), kind: 'OUTPUT', text: 'Compared service documentation against the latest test reports.' },
        { utc: ago(110000 - i * 2200), kind: 'DISCOVERY', text: 'Rollback procedure requires an update.' },
        { utc: ago(45000 - i * 1400), kind: i % 2 ? 'ASK' : 'ANSWER', text: i % 2 ? 'Need the rollback owner.' : 'Rollback owner is documented in the runbook.' },
      ],
      subagents: i === 0 ? [{ id: 'sub-one', state: 'finished', provider: 'codex', task: 'Review deployment tests and summarize the evidence.', result: 'All deployment tests pass. One rollback procedure needs revision.', usage, execution: { elapsed_seconds: 42 }, started: ago(240000), finished: ago(198000) }] : [],
    })),
    messages: [
      { id: 'm1', utc: ago(125000), from: 'RESEARCHER-tidal-memory', alias: 'tidal-memory', kind: 'DISCOVERY', text: 'The rollout checks pass. The rollback procedure needs an update.' },
      { id: 'm2', utc: ago(98000), from: 'RESEARCHER-warm-orbit', alias: 'warm-orbit', to: 'tidal-memory', kind: 'ASK', text: 'Can you share the test report so I can independently verify that?' },
      { id: 'm3', utc: ago(72000), from: 'RESEARCHER-tidal-memory', alias: 'tidal-memory', to: 'warm-orbit', kind: 'HANDOFF', text: 'Published the deployment test summary. Please review the rollback coverage.' },
      { id: 'm4', utc: ago(51000), from: 'RESEARCHER-quiet-cosmos', alias: 'quiet-cosmos', to: 'tidal-memory', kind: 'CHALLENGE', text: 'The rollback steps still name a retired service.' },
      { id: 'm5', utc: ago(28000), from: 'RESEARCHER-bright-signal', alias: 'bright-signal', kind: 'BROADCAST', text: 'Two services have complete release evidence.' },
      { id: 'm6', utc: ago(12000), from: 'RESEARCHER-warm-orbit', alias: 'warm-orbit', to: 'quiet-cosmos', kind: 'AGREE', text: 'Confirmed the retired service name in the rollback path.' },
    ],
    event_window: { shown: 6, total: 36 },
    artifacts: [{ name: 'tidal-memory/report.md', bytes: 220 }, { name: 'tidal-memory/subagents/sub-one/result.md', bytes: 94 }],
    journal: [
      { utc: ago(295000), kind: 'researcher_started', beam: 'RESEARCHER-tidal-memory', text: 'Researcher started on its Beam.' },
      { utc: ago(270000), kind: 'researcher_started', beam: 'RESEARCHER-warm-orbit', text: 'Researcher started on its Beam.' },
      { utc: ago(40000), kind: 'operator', text: 'Hold requested from the dashboard.' },
    ],
    live_summary: demoLiveSummary(),
  };
}

function cite(id: string, source: string, who: string, kind: string, ms: number, text: string): LiveCitation {
  return { id, source, who, kind, utc: ago(ms), text };
}

export function demoLiveSummary(): LiveSummary {
  const generated = ago(20000);
  const latest: LiveSummaryUpdate = {
    sequence: 3, generated, evidence_through: ago(28000), mode: 'update', prompt_version: 'live-summary/v1',
    provider: 'claude', model: 'claude-sonnet-5', stage: 'researching', new_events: 4, attempts: 1, latency_ms: 4200,
    usage: { accounting_version: 2, attempts: 1, reported_attempts: 1, costed_attempts: 1, reported: true, cost_reported: true, input_tokens: 5200, output_tokens: 610, total_tokens: 5810, cost_usd: 0.0248 },
    headline: 'Researchers agree the rollback runbook names a retired service; two services have full release evidence.',
    status: 'converging',
    since_last: ['quiet-cosmos challenged the rollback steps and warm-orbit confirmed the retired service name.', 'bright-signal reported full release evidence for two services.'],
    researchers: [
      { alias: 'tidal-memory', focus: 'Publishing the deployment test summary for peers to review.', signal: 'working', evidence: [cite('E3', 'board', 'tidal-memory', 'HANDOFF', 72000, 'Published the deployment test summary. Please review the rollback coverage.')] },
      { alias: 'warm-orbit', focus: 'Cross-checking the rollback path against the service catalogue.', signal: 'working', evidence: [cite('E6', 'board', 'warm-orbit', 'AGREE', 12000, 'Confirmed the retired service name in the rollback path.')] },
      { alias: 'quiet-cosmos', focus: 'Its last turn failed while reading the runbook.', signal: 'failed', filled: true, evidence: [] },
    ],
    findings: [
      { text: 'The rollback runbook still points at a retired service.', status: 'claimed', by: ['quiet-cosmos', 'warm-orbit'], evidence: [cite('E4', 'board', 'quiet-cosmos', 'CHALLENGE', 51000, 'The rollback steps still name a retired service.'), cite('E6', 'board', 'warm-orbit', 'AGREE', 12000, 'Confirmed the retired service name in the rollback path.')] },
      { text: 'Rollout checks pass for two services.', status: 'confirmed', by: ['bright-signal'], evidence: [cite('E5', 'board', 'bright-signal', 'BROADCAST', 28000, 'Two services have complete release evidence.')] },
    ],
    attention: [{ level: 'warning', text: 'quiet-cosmos stopped with an error and has not recovered.', evidence: [cite('E9', 'activity', 'quiet-cosmos', 'output', 60000, 'Turn failed: runbook fetch timed out.')] }],
    next: 'Whether a second researcher independently confirms the rollback gap.',
  };
  return {
    status: 'ok', provider: 'claude', model: 'claude-sonnet-5', prompt_version: 'live-summary/v1', interval_seconds: 45, budget_usd: 2, priced: true,
    updates: 3, started: ago(240000), updated: generated,
    usage: { accounting_version: 2, attempts: 3, reported_attempts: 3, costed_attempts: 3, reported: true, cost_reported: true, input_tokens: 14800, output_tokens: 1700, total_tokens: 16500, cost_usd: 0.071 },
    latest,
  };
}

// Newest first, as GET /api/runs/{id}/live-summary returns it.
export function demoLiveHistory(record: LiveSummary): LiveSummaryUpdate[] {
  const latest = record.latest;
  if (!latest) return [];
  return [
    latest,
    { ...latest, sequence: 2, generated: ago(90000), status: 'exploring', mode: 'update', headline: 'Researchers split the release checklist and started reading deployment configuration.', since_last: ['tidal-memory read the deployment configuration.'], findings: [], attention: [] },
    { ...latest, sequence: 1, generated: ago(200000), status: 'starting', mode: 'rebuild', headline: 'Twenty researchers started on their Beams.', since_last: [], findings: [], attention: [] },
  ];
}

export function summarize(run: Run): RunSummary {
  return { id: run.id, experiment: run.experiment_id || run.id, experiment_id: run.experiment_id, state: run.state, agents: run.agents, duration: '5m', started: run.started, ended: run.ended, verdict: run.verdict, outcome: run.outcome, stage: run.stage, budget: run.budget };
}

export function demoWorkspace(experiments = [{ id: 'deployment-readiness', name: 'deployment-readiness', example: true, goal: 'Assess release readiness.', agents: 20, deadline: '4h', judging: 'automatic' as const }]): Workspace {
  return { user: 'alice@example.com', cluster: 'example.teleport.sh', researchers: [], experiments };
}

export function demoExperiment(name = 'deployment-readiness'): ExperimentDetail {
  return {
    name, id: name, file: `experiments/${name}.yaml`,
    revision: 'fixture-revision', runner: { primary: { provider: 'claude', model: '' }, fallback: [{ provider: 'codex', model: '' }] },
    goal: 'Assess release readiness.', agents: 20, deadline: '4h',
    containment: 'The researchers run on Beams. The lab is a separate Beam.',
    setup: [], teardown: 0,
    judging: { kind: 'automatic', summary: 'Passes when any check succeeds for 2 researchers.', checks: ['A file exists on the researcher Beam'], confirmations: 2, stop_on_pass: true, independent: true },
    research: { communication: 'board', artifacts: 'shared', deadline: '4h', provider: 'claude', model: 'claude-opus-4-6', fallback_provider: 'codex', fallback_model: 'gpt-5.4' },
  };
}

export function demoBeams(): BeamsView {
  return {
    state: 'ok', host: 'controller', user: 'swarm', checked: new Date().toISOString(),
    beams: [
      { alias: 'mighty-vault', use: 'controller', owner: 'swarm', region: 'us-west-2' },
      { alias: 'tidal-memory', use: 'in_run', run_id: 'run-demo001', owner: 'swarm', region: 'us-west-2' },
      { alias: 'waiting-one', use: 'available', owner: 'swarm', region: 'us-east-1' },
    ],
  };
}

export async function installFixture(
  page: Page,
  runs: Run[] = [demoRun()],
  saved: Run[] = [],
  workspace: Workspace = demoWorkspace(),
  stream = true,
  extras: { beams?: BeamsView; launches?: Launch[]; experiments?: Record<string, ExperimentDetail> } = {},
) {
  const beams = extras.beams ?? demoBeams();
  const launches = extras.launches ?? [];
  const details = extras.experiments ?? Object.fromEntries(workspace.experiments.map(d => [d.name, demoExperiment(d.name)]));
  await page.addInitScript(({ initialRuns, workspace, stream, launches }) => {
    let currentRuns = initialRuns;
    let currentLaunches = launches;
    let connections = 0;
    let allowLive = stream;
    class FixtureEventSource extends EventTarget {
      static CONNECTING = 0;
      static OPEN = 1;
      static CLOSED = 2;
      static instance: FixtureEventSource;
      readyState = 1;
      onerror: (() => void) | null = null;
      constructor() {
        super(); FixtureEventSource.instance = this; this.readyState = 1; connections++;
        if (allowLive) queueMicrotask(() => this.dispatchEvent(new MessageEvent('live', { data: JSON.stringify({ runs: currentRuns, workspace, launches: currentLaunches }) })));
      }
      close() { this.readyState = 2; }
    }
    Object.defineProperty(window, 'EventSource', { value: FixtureEventSource, configurable: true });
    Object.assign(window, {
      emitLive: (runs: unknown[], extra?: { launches?: unknown[] }) => {
        currentRuns = runs as typeof initialRuns;
        if (extra?.launches) currentLaunches = extra.launches as typeof launches;
        FixtureEventSource.instance.dispatchEvent(new MessageEvent('live', { data: JSON.stringify({ runs, launches: currentLaunches }) }));
      },
      emitWorkspace: (workspace: unknown) => FixtureEventSource.instance.dispatchEvent(new MessageEvent('live', { data: JSON.stringify({ runs: currentRuns, workspace, launches: currentLaunches }) })),
      disconnectLive: () => {
        allowLive = false;
        FixtureEventSource.instance.readyState = 2;
        FixtureEventSource.instance.onerror?.();
      },
      blipLive: () => {
        FixtureEventSource.instance.readyState = 0;
        FixtureEventSource.instance.onerror?.();
        FixtureEventSource.instance.readyState = 1;
      },
      streamConnections: () => connections,
    });
  }, { initialRuns: runs, workspace, stream, launches });
  await page.route('**/api/**', async route => {
    const url = new URL(route.request().url());
    const path = url.pathname;
    const method = route.request().method();
    if (path === '/api/models') return route.fulfill({ json: { models: { claude: ['claude-sonnet-5', 'claude-opus-5', 'claude-opus-5[1m]', 'claude-opus-4-6[1m]', 'claude-sonnet-4-6', 'claude-opus-4-6', 'claude-haiku-4-5-20251001'], codex: ['openai.gpt-5.6-sol', 'openai.gpt-5.6-terra', 'openai.gpt-5.6-luna', 'openai.gpt-5.5', 'openai.gpt-5.4', 'gpt-5.4'] }, budget_models: { claude: ['claude-sonnet-4-6', 'claude-sonnet-5', 'claude-opus-5', 'claude-opus-5[1m]', 'claude-opus-4-6', 'claude-opus-4-6[1m]', 'claude-haiku-4-5-20251001'], codex: ['gpt-5.4', 'openai.gpt-5.6-sol', 'openai.gpt-5.6-terra', 'openai.gpt-5.6-luna', 'openai.gpt-5.5', 'openai.gpt-5.4'] } } });
    if (path === '/api/workspace') return route.fulfill({ json: workspace });
    if (path === '/api/live') return route.fulfill({ json: runs });
    if (path === '/api/snapshot') return route.fulfill({ json: { runs, workspace, launches } });
    if (path === '/api/launches') return route.fulfill({ json: launches });
    if (path === '/api/beams') return route.fulfill({ json: beams });
    if (path === '/api/runs' && method === 'GET') return route.fulfill({ json: [...runs, ...saved].map(summarize) });
    if (path === '/api/runs' && method === 'POST') {
      const body = route.request().postDataJSON() as { experiment?: string };
      return route.fulfill({ status: 202, json: { id: 'l-aaaaaaaaaaaaaaaa', experiment: body.experiment, started: new Date().toISOString(), state: 'started', run_id: 'run-started001', log: 'launches/l-aaaaaaaaaaaaaaaa.log' } });
    }
    const control = path.match(/^\/api\/runs\/([^/]+)\/(hold|resume|stop)$/);
    if (control && method === 'POST') return route.fulfill({ status: 200, json: {} });
    const live = path.match(/^\/api\/runs\/([^/]+)\/live-summary(\/refresh)?$/);
    if (live) {
      const run = [...runs, ...saved].find(r => r.id === decodeURIComponent(live[1]));
      if (!run) return route.fulfill({ status: 404, body: 'Not found' });
      if (live[2] && method === 'POST') return route.fulfill({ status: 202, json: { id: run.id, status: 'requested' } });
      if (!live[2] && method === 'GET') return route.fulfill({ json: { record: run.live_summary ?? null, history: run.live_summary ? demoLiveHistory(run.live_summary) : [] } });
    }
    const experiment = path.match(/^\/api\/experiments\/([^/]+)$/);
    if (experiment && method === 'GET') {
      const name = decodeURIComponent(experiment[1]);
      return details[name] ? route.fulfill({ json: details[name] }) : route.fulfill({ status: 404, body: 'Not found' });
    }
    if (path.includes('/artifacts/')) return route.fulfill({ contentType: 'text/plain', body: 'Evidence file <script>window.fixtureScriptRan = true</script> retained safely as text.' });
    const run = [...runs, ...saved].find(r => path === `/api/runs/${r.id}`);
    return run ? route.fulfill({ json: run }) : route.fulfill({ status: 404, body: 'Not found' });
  });
}

export async function emit(page: Page, runs: Run[], extra?: { launches?: Launch[] }) {
  await page.evaluate(([runs, extra]) => (window as unknown as { emitLive: (runs: Run[], extra?: { launches?: Launch[] }) => void }).emitLive(runs, extra), [runs, extra] as const);
}
