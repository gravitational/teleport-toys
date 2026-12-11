import { expect, test, type Page } from '@playwright/test';
import type { LiveSummary, Run } from '../src/types';
import { demoBeams, demoExperiment, demoOutcome, demoRun, demoWorkspace, emit, installFixture } from './fixtures';

async function openResearchers(page: Page) {
  await page.getByRole('tab', { name: /^Researchers/ }).click();
}

test('home starts a swarm; Swarms lists live attempts, not the controller, and History lists finished ones', async ({ page }) => {
  const live = { ...demoRun(), launched_by: 'alice@example.com' };
  const finished = { ...demoRun('run-history001', 'release-notes-review'), state: 'finished', ended: new Date().toISOString(), outcome: demoOutcome('passed') };
  const workspace = demoWorkspace([
    { id: 'deployment-readiness', name: 'deployment-readiness', goal: 'Assess release readiness.', agents: 20, deadline: '4h', judging: 'automatic' },
    { id: 'release-notes-review', name: 'release-notes-review', goal: 'Review release notes.', agents: 4, deadline: '1h', judging: 'review' },
  ]);
  workspace.controller = { host: 'beam', writes: 'allowed', beam: 'crisp-marker', remaining: '23h 33m', detail: 'This Beam is the swarm controller.' };
  await installFixture(page, [live], [finished], workspace);
  await page.goto('/');
  await expect(page).toHaveTitle('Start a swarm | Swarms');
  await expect(page.getByRole('heading', { name: 'Start a swarm' }).first()).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Launch an experiment' })).toBeVisible();
  await page.getByRole('navigation', { name: 'Product navigation' }).getByRole('link', { name: 'Swarms', exact: true }).click();
  await expect(page).toHaveURL(/#\/swarms$/);
  await expect(page).toHaveTitle('Swarms');
  await expect(page.getByRole('region', { name: 'Swarm controller' })).toBeVisible();
  await expect(page.getByRole('region', { name: 'Swarm controller' }).getByRole('heading', { name: 'crisp-marker' })).toBeVisible();
  await expect(page.getByText('This Beam hosts the dashboard. It is not a swarm.')).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Active swarms', exact: true })).toBeVisible();
  await expect(page.getByRole('article', { name: 'Controller crisp-marker' })).toHaveCount(0);
  const card = page.getByRole('article', { name: 'Swarm of deployment-readiness' });
  await expect(card).toBeVisible();
  await expect(card.getByText(/Launched .* by alice@example\.com/)).toBeVisible();
  await expect(page.getByText('Step 4 of 6: Researching', { exact: true })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Hold', exact: true })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Stop', exact: true })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'History', exact: true })).toBeVisible();
  await expect(page.getByRole('link', { name: 'Open swarm run-history001' })).toBeVisible();
  await expect(page.getByText('Passed', { exact: true })).toBeVisible();
  await expect(page.getByText(/\bruns?\b(?!-)/i)).toHaveCount(0);
  await page.getByRole('link', { name: 'Experiments', exact: true }).click();
  await expect(page.getByText('Judged by', { exact: true }).first()).toBeVisible();
  await expect(page.getByText('Type')).toHaveCount(0);
  await expect(page.getByText('Experiment definition')).toHaveCount(0);
});

test('experiments use rectangular tiles, example badges, a running outline, swarm badges, filters and a list view', async ({ page }) => {
  const live = demoRun('run-live001', 'puffin');
  await installFixture(page, [live], [], demoWorkspace([
    { id: 'puffin', name: 'puffin', example: true, goal: 'Find puffin photos.', agents: 3, deadline: '3m', judging: 'review' },
    { id: 'my-study', name: 'my-study', goal: 'Operator written goal.', agents: 2, deadline: '20m', judging: 'none' },
  ]));
  await page.goto('/#/experiments');
  const puffin = page.getByRole('listitem', { name: 'puffin, running' });
  await expect(puffin.getByText('Example', { exact: true })).toBeVisible();
  await expect.poll(() => page.getByRole('list').filter({ has: puffin }).evaluate(el => getComputedStyle(el).gridTemplateColumns.split(' ').length)).toBe(4);
  await expect(puffin.getByRole('link', { name: 'Open swarm run-live001' })).toBeVisible();
  await expect(puffin).toHaveAttribute('data-live', 'true');
  await expect(page.getByRole('listitem', { name: 'my-study' })).not.toHaveAttribute('data-live');
  await expect(page.getByRole('listitem', { name: 'my-study' }).getByText('Example')).toHaveCount(0);
  await page.getByRole('button', { name: 'Running', exact: true }).click();
  await expect(page.getByRole('listitem', { name: 'puffin, running' })).toBeVisible();
  await expect(page.getByRole('listitem', { name: 'my-study' })).toHaveCount(0);
  await page.getByRole('button', { name: 'All', exact: true }).click();
  await page.getByRole('button', { name: 'Yours', exact: true }).click();
  await expect(page.getByRole('listitem', { name: 'my-study' })).toBeVisible();
  await expect(page.getByRole('listitem', { name: /puffin/ })).toHaveCount(0);
  await page.getByRole('button', { name: 'Yours', exact: true }).click();
  await page.getByRole('button', { name: 'Sort name Z to A' }).click();
  await expect(page.getByRole('button', { name: 'Sort name A to Z' })).toBeVisible();
  await page.getByRole('radio', { name: 'List' }).click();
  await expect(page.getByRole('columnheader', { name: /Name/ })).toBeVisible();
  await expect(page.getByRole('row').filter({ hasText: 'puffin' })).toBeVisible();
  await expect(page.getByRole('row').filter({ hasText: 'my-study' })).toBeVisible();
});

test('research deadlines are normal finishes while turn timeouts remain errors', async ({ page }) => {
  const run = { ...demoRun(), state: 'finished', ended: new Date().toISOString(), termination: 'deadline', outcome: demoOutcome('finished') };
  run.researchers![0] = { ...run.researchers![0], state: 'finished', execution: { phase: 'deadline' }, report: 'Saved puffin findings.' };
  run.researchers![1] = { ...run.researchers![1], state: 'error', execution: { phase: 'timeout' } };
  await installFixture(page, [], [run]);
  await page.goto(`/#/swarms/${run.id}?researcher=tidal-memory`);
  const detail = page.getByRole('complementary', { name: 'Researcher detail' });
  await expect(detail.getByText('Time limit reached', { exact: true })).toBeVisible();
  await expect(detail.getByText('Timeout', { exact: true })).toHaveCount(0);
  await expect(detail.getByText('Saved puffin findings.', { exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Select researcher warm-orbit' }).click();
  await expect(detail.getByText('Timeout', { exact: true })).toBeVisible();
  await expect(detail.getByText('Time limit reached', { exact: true })).toHaveCount(0);
});

test('reruns the completed swarm experiment immediately', async ({ page }) => {
  const run = { ...demoRun('run-rerun001', 'puffin'), state: 'finished', ended: new Date().toISOString(), outcome: demoOutcome('finished') };
  const workspace = demoWorkspace([
    { id: 'deployment-readiness', name: 'deployment-readiness', goal: 'Assess release readiness.', agents: 20, deadline: '4h', judging: 'automatic' },
    { id: 'puffin', name: 'puffin', goal: 'Find puffin photos.', agents: 3, deadline: '3m', judging: 'review' },
  ]);
  await installFixture(page, [], [run], workspace);
  const posted: unknown[] = [];
  await page.route('**/api/runs', async route => {
    if (route.request().method() !== 'POST') return route.fallback();
    posted.push(route.request().postDataJSON());
    await route.fulfill({ status: 202, json: { id: 'l-rerun', experiment: 'puffin', state: 'started', run_id: 'run-started001', log: 'launches/l-rerun.log' } });
  });
  await page.goto(`/#/swarms/${run.id}?researcher=tidal-memory`);
  await page.getByRole('button', { name: 'Rerun experiment', exact: true }).click();
  await expect(page).toHaveURL(/#\/swarms\/run-started001$/);
  expect(posted).toEqual([{ experiment: 'puffin' }]);
});

test('acknowledges review and preserves the green Reviewed status in history and after reload', async ({ page }) => {
  const run = { ...demoRun('run-review001'), state: 'finished', ended: new Date().toISOString(), outcome: { key: 'review', label: 'Needs review', tone: 'warning' as const, detail: 'Read the reports and evidence.', actions: ['review' as const] } };
  await installFixture(page, [], [run]);
  let reviewed = false;
  const reviewedRun = { ...run, outcome: { key: 'reviewed', label: 'Reviewed', tone: 'success' as const, detail: 'Review acknowledged by local operator.' } };
  await page.route(`**/api/runs/${run.id}/review`, async route => {
    expect(route.request().method()).toBe('POST');
    expect(route.request().postDataJSON()).toEqual({});
    reviewed = true;
    await route.fulfill({ json: reviewedRun });
  });
  await page.route(`**/api/runs/${run.id}`, route => route.fulfill({ json: reviewed ? reviewedRun : run }));
  await page.route('**/api/runs', async route => {
    if (!reviewed) return route.fallback();
    await route.fulfill({ json: [{ id: run.id, experiment: run.experiment_id, state: 'finished', agents: run.agents, duration: '3m', ended: run.ended, outcome: reviewedRun.outcome }] });
  });
  await page.goto(`/#/swarms/${run.id}?researcher=tidal-memory`);
  await page.getByRole('tab', { name: 'Final summary', exact: true }).click();
  await page.getByRole('button', { name: 'Mark reviewed', exact: true }).click();
  await expect(page.getByText('Reviewed', { exact: true }).first()).toBeVisible();
  await expect(page.getByRole('img', { name: 'Review acknowledged', exact: true })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Mark reviewed', exact: true })).toHaveCount(0);
  await expect(page.getByRole('tab', { name: 'Final summary', exact: true })).toHaveAttribute('aria-selected', 'true');
  await page.reload();
  await expect(page.getByText('Reviewed', { exact: true }).first()).toBeVisible();
  await expect(page.getByText('Needs review', { exact: true })).toHaveCount(0);
  await page.getByRole('link', { name: 'Back to swarms', exact: true }).click();
  const row = page.getByRole('row').filter({ hasText: run.id });
  await expect(row.getByText('Reviewed', { exact: true })).toBeVisible();
  await expect(row.getByRole('img', { name: 'Review acknowledged', exact: true })).toBeVisible();
});

test('shows estimated budget and the final master summary across live updates', async ({ page }) => {
  const run = demoRun();
  run.budget = { limit_usd: 22, estimated_usd: 0.5, uncertain_usd: 0.1, reserved_usd: 2, remaining_usd: 19.4, requests: 4, denied: 0, observed_beams: 2, total_beams: 20 };
  run.summary = { master: 'tidal-memory', status: 'pending' };
  await installFixture(page, [run]);
  await page.goto(`/#/swarms/${run.id}`);
  await expect(page.getByRole('region', { name: 'Inference budget' }).getByText('$0.50', { exact: true })).toBeVisible();
  await openResearchers(page);
  const masterRow = page.getByRole('row').filter({ has: page.getByRole('button', { name: 'Select researcher tidal-memory', exact: true }) });
  const peerRow = page.getByRole('row').filter({ has: page.getByRole('button', { name: 'Select researcher warm-orbit', exact: true }) });
  await expect(masterRow.getByText('Summary Beam', { exact: true })).toBeVisible();
  await expect(peerRow.getByText('Summary Beam', { exact: true })).toHaveCount(0);
  await page.getByRole('button', { name: 'Select researcher tidal-memory', exact: true }).click();
  const detail = page.getByRole('complementary', { name: 'Researcher detail' });
  await expect(detail.getByText('Summary Beam', { exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Select researcher warm-orbit', exact: true }).click();
  await expect(detail.getByText('Summary Beam', { exact: true })).toHaveCount(0);
  await page.getByRole('button', { name: 'Close researcher detail', exact: true }).click();
  await page.getByRole('tab', { name: 'Final summary', exact: true }).click();
  await expect(page.getByText('The master Beam summarizes the collected results after research stops.', { exact: true })).toBeVisible();
  await emit(page, [{ ...run, researchers: run.researchers?.slice().reverse(), summary: { ...run.summary, status: 'completed', report: 'Master compared every Beam. Estimated spend: $0.60. Failed Beam: warm-orbit.' } }]);
  await expect(page.getByRole('tab', { name: 'Final summary', exact: true })).toHaveAttribute('aria-selected', 'true');
  await expect(page.getByText('Master compared every Beam. Estimated spend: $0.60. Failed Beam: warm-orbit.', { exact: true })).toBeVisible();
  await page.getByRole('tab', { name: /^Researchers/ }).click();
  await expect(masterRow.getByText('Summary Beam', { exact: true })).toBeVisible();
  await expect(peerRow.getByText('Summary Beam', { exact: true })).toHaveCount(0);
});

test('budget is visible as a per-researcher allowance across swarms, history, researchers and experiments', async ({ page }, testInfo) => {
  const policy = { agent_budget_usd: 5 };
  const summary = { enabled: true, master: 'first' };
  const run = demoRun('run-budget001', 'puffin');
  run.agents = 2;
  run.researchers = run.researchers!.slice(0, 2);
  run.experiment = { ...run.experiment, budget: policy, final_summary: summary };
  run.budget = { limit_usd: 10, estimated_usd: 1, reserved_usd: 0, uncertain_usd: 0, remaining_usd: 9, requests: 4, denied: 0, observed_beams: 2, total_beams: 2 };
  run.researchers[0].budget = { limit_usd: 5, estimated_usd: 0.5, reserved_usd: 0, uncertain_usd: 0, remaining_usd: 4.5, requests: 2, denied: 0 };
  const saved = { ...run, id: 'run-budget-history', ended: new Date().toISOString(), state: 'finished', outcome: demoOutcome('finished') };
  const workspace = { ...demoWorkspace(), experiments: [{ id: 'puffin', name: 'puffin', agents: 2, deadline: '3m', budget: policy, final_summary: summary }] };
  const detail = { ...demoExperiment('puffin'), agents: 2, research: { budget: policy, final_summary: summary } };
  await installFixture(page, [run], [saved], workspace, true, { experiments: { puffin: detail } });
  await page.goto('/#/swarms');
  const overview = page.getByRole('article', { name: 'Swarm of puffin' }).getByRole('region', { name: 'Inference budget' });
  await expect(overview.getByText('$1.00', { exact: true })).toBeVisible();
  await expect(overview.getByText('$9.00', { exact: true })).toBeVisible();
  await expect(page.getByRole('row').filter({ hasText: saved.id }).getByText('$1.00 / $10.00', { exact: true })).toBeVisible();
  await page.screenshot({ path: testInfo.outputPath('budgets-home.png'), fullPage: true });

  await page.getByRole('link', { name: 'Experiments', exact: true }).click();
  const puffin = page.getByRole('listitem').filter({ hasText: 'puffin' });
  await expect(puffin.getByText('$5.00 / researcher', { exact: true })).toBeVisible();
  await page.getByRole('link', { name: 'puffin', exact: true }).click();
  await expect(page.getByText('Research allowance', { exact: true })).toBeVisible();
  await expect(page.getByText('$10.00', { exact: true })).toBeVisible();
  await expect(page.getByText('Per researcher', { exact: true })).toBeVisible();
  await expect(page.getByText('$5.00', { exact: true }).first()).toBeVisible();
  await expect(page.getByText('Additional spend', { exact: true })).toBeVisible();

  await page.goto(`/#/swarms/${run.id}`);
  await expect(page.getByRole('tab', { name: /^Events/ })).toHaveAttribute('aria-selected', 'true');
  await openResearchers(page);
  await expect(page.getByRole('row').filter({ hasText: 'tidal-memory' }).getByText('$0.50 / $5.00', { exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Select researcher tidal-memory' }).click();
  await expect(page.getByRole('complementary', { name: 'Researcher detail' }).getByRole('region', { name: 'Inference budget' }).getByText('$4.50', { exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Close researcher detail' }).click();
  await page.screenshot({ path: testInfo.outputPath('budgets-researchers.png'), fullPage: true });
});

test('budget distinguishes awaiting usage, incomplete accounting and exhaustion', async ({ page }, testInfo) => {
  const run = demoRun();
  run.agents = 2;
  run.experiment = { ...run.experiment, budget: { agent_budget_usd: 5 } };
  await installFixture(page, [run]);
  await page.goto(`/#/swarms/${run.id}`);
  const overview = page.getByRole('region', { name: 'Inference budget' });
  await expect(overview.getByText('$10.00', { exact: true })).toBeVisible();
  await expect(overview.getByText('$0.00', { exact: true })).toHaveCount(0);
  await expect(overview.getByRole('meter')).toHaveCount(0);
  const partial = { ...run, budget: { limit_usd: 10, estimated_usd: 4.8, reserved_usd: 0, uncertain_usd: 0, remaining_usd: 5.2, requests: 3, denied: 0, unmeasured_requests: 1, observed_beams: 1, total_beams: 2 } };
  await emit(page, [partial]);
  await expect(overview.getByText('Partial estimate', { exact: true })).toBeVisible();
  await expect(overview.getByText('Recorded remaining', { exact: true })).toBeVisible();
  await expect(overview.getByText(/1 request without usable usage/)).toBeVisible();
  await expect(overview.getByRole('meter')).toHaveAttribute('aria-valuenow', '48');
  await emit(page, [{ ...partial, budget: { ...partial.budget, estimated_usd: 10.4, remaining_usd: 0, reserved_usd: 0, unmeasured_requests: 0, observed_beams: 2, stop_reason: 'budget_exhausted' } }]);
  await expect(overview.getByText('Budget reached', { exact: true })).toBeVisible();
  await expect(overview.getByText('Accounting stopped', { exact: true })).toHaveCount(0);
  await expect(overview.getByRole('meter')).toHaveAttribute('aria-valuenow', '100');
  await expect(overview.getByText('$10.40', { exact: true })).toBeVisible();
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(overview.getByText('$0.00', { exact: true })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  await page.screenshot({ path: testInfo.outputPath('budgets-mobile.png'), fullPage: true });
});

test('untracked inference is unknown rather than a zero-dollar estimate', async ({ page }) => {
  const run = demoRun();
  run.budget = { limit_usd: 20, estimated_usd: 0, reserved_usd: 0, uncertain_usd: 0, remaining_usd: 20, requests: 0, denied: 0, untracked_invocations: 4, observed_beams: 3, total_beams: 3 };
  run.researchers[0].budget = { ...run.budget, limit_usd: 5, remaining_usd: 5, untracked_invocations: 1, stop_reason: 'budget_gateway_untracked' };
  await installFixture(page, [run]);
  await page.goto(`/#/swarms/${run.id}`);
  const overview = page.getByRole('region', { name: 'Inference budget' });
  await expect(overview.getByText('Unknown', { exact: true })).toHaveCount(2);
  await expect(overview.getByText('$0.00', { exact: true })).toHaveCount(0);
  await expect(overview.getByRole('meter')).toHaveCount(0);
  await expect(overview.getByText(/4 model invocations without gateway accounting/)).toBeVisible();
  await openResearchers(page);
  await page.getByRole('button', { name: 'Select researcher tidal-memory' }).click();
  await expect(page.getByRole('complementary', { name: 'Researcher detail' }).getByText(/Total spend and remaining allowance are unknown/).first()).toBeVisible();
});

test('summary spend is additional and uncapped while the research meter excludes it', async ({ page }) => {
  const run = demoRun();
  run.agents = 2;
  run.experiment = { ...run.experiment, budget: { agent_budget_usd: 5 }, final_summary: { enabled: true, master: 'first' } };
  run.budget = { limit_usd: 10, estimated_usd: 16, summary_estimated_usd: 8, reserved_usd: 0, uncertain_usd: 0, remaining_usd: 2, requests: 3, denied: 0, observed_beams: 2, total_beams: 2 };
  run.summary = { master: 'tidal-memory', status: 'completed', report: 'Summary completed beyond the research allowance.', budget: { uncapped: true, limit_usd: 0, estimated_usd: 8, reserved_usd: 0, uncertain_usd: 0, remaining_usd: 0, requests: 1, denied: 0 } };
  await installFixture(page, [run]);
  await page.goto(`/#/swarms/${run.id}`);
  const overview = page.getByRole('region', { name: 'Inference budget' });
  await expect(overview.getByText('$16.00', { exact: true })).toBeVisible();
  await expect(overview.getByText('Final summary spend', { exact: true })).toBeVisible();
  await expect(overview.getByRole('meter')).toHaveAttribute('aria-valuenow', '80');
  await page.getByRole('tab', { name: 'Final summary', exact: true }).click();
  const summaryBudget = page.getByRole('tabpanel').getByRole('region', { name: 'Inference budget' });
  await expect(summaryBudget.getByText('$8.00', { exact: true })).toBeVisible();
  await expect(summaryBudget.getByText('Final summary has no dollar cap.', { exact: false })).toBeVisible();
  await expect(summaryBudget.getByText('Research allowance', { exact: true })).toHaveCount(0);
  await expect(summaryBudget.getByText('Remaining', { exact: true })).toHaveCount(0);
  await expect(summaryBudget.getByText('$0.00', { exact: true })).toHaveCount(0);
  await expect(summaryBudget.getByRole('meter')).toHaveCount(0);
});

test('keeps researcher focus, board filters and worker results across live snapshots', async ({ page }) => {
  const run = demoRun();
  await installFixture(page, [run, demoRun('run-demo002', 'documentation-audit')]);
  await page.goto('/#/swarms');
  await page.getByRole('link', { name: 'Open swarm' }).first().click();
  await openResearchers(page);
  await page.getByRole('button', { name: 'Select researcher tidal-memory' }).click();
  await page.getByText('sub-one', { exact: true }).click();
  const inspector = page.getByRole('complementary', { name: 'Researcher detail' });
  await expect(inspector.getByText('All deployment tests pass. One rollback procedure needs revision.', { exact: true })).toBeVisible();
  await emit(page, [{ ...run, overview: { ...run.overview, discoveries: 19 } }]);
  await expect(page.getByRole('button', { name: 'Select researcher tidal-memory' })).toHaveAttribute('aria-pressed', 'true');
  await expect(inspector.getByText('All deployment tests pass. One rollback procedure needs revision.', { exact: true })).toBeVisible();
  await page.getByRole('tab', { name: 'Board', exact: true }).click();
  await page.getByRole('tab', { name: 'Conversation', exact: true }).click();
  await expect(page.locator('#board-panel').getByText('Can you share the test report so I can independently verify that?', { exact: true })).toBeVisible();
  await expect(page.locator('#board-panel').getByText('The rollout checks pass. The rollback procedure needs an update.', { exact: true })).not.toBeVisible();
  await emit(page, [run]);
  await expect(page.getByRole('tab', { name: 'Conversation', exact: true })).toHaveAttribute('aria-selected', 'true');
  await page.getByRole('tab', { name: /^Researchers/ }).click();
  await expect(inspector.getByText('All deployment tests pass. One rollback procedure needs revision.', { exact: true })).toBeVisible();
});

test('views stay local and do not promote a new result to verification', async ({ page }) => {
  const run = demoRun();
  const writes: string[] = [];
  page.on('request', request => { if (!['GET', 'HEAD'].includes(request.method())) writes.push(request.url()); });
  await installFixture(page, [run]);
  await page.goto(`/#/swarms/${run.id}`);
  await openResearchers(page);
  await page.getByRole('button', { name: 'Select researcher warm-orbit' }).click();
  await expect(page.getByText('New result', { exact: true })).toHaveCount(0);
  await page.getByRole('button', { name: 'Select researcher warm-orbit' }).focus();
  await emit(page, [{ ...run, experiment: { ...run.experiment, summary: 'Live snapshot received while a researcher has keyboard focus.' } }]);
  await expect(page.getByRole('button', { name: 'Select researcher warm-orbit' })).toBeFocused();
  await page.keyboard.press('ArrowDown');
  await expect(page.getByRole('button', { name: 'Select researcher quiet-cosmos' })).toHaveAttribute('aria-pressed', 'true');
  await page.getByRole('tab', { name: 'Details', exact: true }).click();
  await expect(page.getByText('No', { exact: true })).toBeVisible();
  expect(writes).toEqual([]);
  expect(await page.evaluate(() => sessionStorage.getItem('beam-observer-seen'))).toContain('run-demo001:warm-orbit');
});

test('keeps the last snapshot on disconnect and labels unavailable telemetry', async ({ page }) => {
  const run = demoRun();
  run.researchers![0].usage = undefined;
  run.researchers![1].usage = { attempts: 2, reported_attempts: 1, reported: true, total_tokens: 0 };
  await installFixture(page, [run]);
  await page.goto(`/#/swarms/${run.id}`);
  await openResearchers(page);
  await page.getByRole('button', { name: 'Select researcher tidal-memory' }).click();
  await emit(page, [run]);
  await expect(page.getByText('0 · partial', { exact: true }).first()).toBeVisible();
  await page.evaluate(() => window.dispatchEvent(new Event('offline')));
  await expect(page.getByText(/Updates are delayed/)).toBeVisible();
  await expect(page.getByRole('heading', { name: 'deployment-readiness', exact: true })).toBeVisible();
  await expect(page.getByText('Token usage has not been reported.', { exact: true })).toBeVisible();
});

test('a dropped event stream refreshes over HTTP without flashing a stale warning', async ({ page }) => {
  const run = demoRun();
  await installFixture(page, [run]);
  const updated = { ...run, experiment_id: 'fresh-from-http', researchers: run.researchers!.map(a => ({ ...a, report: 'New findings received over HTTP.' })) };
  await page.route('**/api/snapshot', route => route.fulfill({ json: { runs: [updated], workspace: demoWorkspace(), launches: [] } }));
  await page.goto(`/#/swarms/${run.id}`);
  await openResearchers(page);
  await page.getByRole('button', { name: 'Select researcher tidal-memory' }).click();
  await page.evaluate(() => (window as unknown as { disconnectLive: () => void }).disconnectLive());
  await expect(page.getByRole('heading', { name: 'fresh-from-http', exact: true })).toBeVisible();
  await expect(page.getByText('New findings received over HTTP.', { exact: true })).toBeVisible();
  await expect(page.getByText(/Updates are delayed/)).toHaveCount(0);
  await emit(page, [{ ...updated, experiment_id: 'stream-reconnected' }]);
  await expect(page.getByRole('heading', { name: 'stream-reconnected', exact: true })).toBeVisible();
  await expect(page.getByRole('complementary', { name: 'Researcher detail' })).toBeVisible();
});

test('shown times keep moving with the clock', async ({ page }) => {
  await page.clock.install();
  await page.clock.pauseAt(Date.now() + 1000);
  const run = demoRun();
  await installFixture(page, [run]);
  await page.goto(`/#/swarms/${run.id}`);
  const elapsed = page.locator('dl > div').filter({ has: page.getByText('Elapsed', { exact: true }) }).locator('dd').filter({ hasText: /^\d+:\d\d:\d\d$/ });
  const seconds = async () => (await elapsed.innerText()).split(':').reduce((t, part) => t * 60 + Number(part), 0);
  const before = await seconds();
  await page.clock.runFor(3_000);
  await expect.poll(seconds).toBe(before + 3);
});

test('a silently stalled stream polls before data becomes stale and reopens automatically', async ({ page }) => {
  await page.clock.install({ time: new Date('2026-10-05T18:00:00Z') });
  await page.clock.pauseAt(new Date('2026-10-05T18:00:01Z'));
  const run = demoRun();
  await installFixture(page, [run]);
  await page.goto(`/#/swarms/${run.id}`);
  await expect(page.getByRole('heading', { name: 'deployment-readiness', exact: true })).toBeVisible();
  const connections = await page.evaluate(() => (window as unknown as { streamConnections: () => number }).streamConnections());
  const refreshed = { ...run, experiment_id: 'silent-stream-http-refresh' };
  await page.route('**/api/snapshot', route => route.fulfill({ json: { runs: [refreshed], workspace: demoWorkspace(), launches: [] } }));
  await page.clock.runFor(12_000);
  await expect(page.getByRole('heading', { name: 'silent-stream-http-refresh', exact: true })).toBeVisible();
  await expect(page.getByText(/Updates are delayed/)).toHaveCount(0);
  await page.clock.runFor(18_000);
  expect(await page.evaluate(() => (window as unknown as { streamConnections: () => number }).streamConnections())).toBeGreaterThan(connections);
  await expect(page.getByText(/Updates are delayed/)).toHaveCount(0);
});

test('only warns when snapshots remain stale and clears the warning on recovery', async ({ page }, testInfo) => {
  await page.clock.install({ time: new Date('2026-10-05T18:00:00Z') });
  await page.clock.pauseAt(new Date('2026-10-05T18:00:01Z'));
  const run = demoRun();
  await installFixture(page, [run]);
  await page.route('**/api/snapshot', route => route.fulfill({ status: 502, body: 'Temporarily unavailable' }));
  await page.goto(`/#/swarms/${run.id}`);
  await page.getByRole('tab', { name: 'Board', exact: true }).click();
  await page.evaluate(() => (window as unknown as { disconnectLive: () => void }).disconnectLive());
  await expect(page.getByText(/Updates are delayed/)).toHaveCount(0);
  await page.clock.runFor(16_000);
  await expect(page.getByText(/Updates are delayed\. Reconnecting automatically/)).toBeVisible();
  await expect(page.getByRole('heading', { name: 'deployment-readiness', exact: true })).toBeVisible();
  await page.screenshot({ path: testInfo.outputPath('delayed-updates.png') });
  await emit(page, [run]);
  await expect(page.getByText(/Updates are delayed/)).toHaveCount(0);
  await expect(page.getByRole('tab', { name: 'Board', exact: true })).toHaveAttribute('aria-selected', 'true');
});

test('a delayed fallback response cannot replace a newer streaming snapshot', async ({ page }) => {
  const run = demoRun();
  await installFixture(page, [run]);
  let release!: () => void;
  const ready = new Promise<void>(resolve => { release = resolve; });
  await page.route('**/api/snapshot', async route => { await ready; await route.fulfill({ json: { runs: [run] } }); });
  await page.goto(`/#/swarms/${run.id}`);
  await expect(page.getByRole('heading', { name: 'deployment-readiness', exact: true })).toBeVisible();
  const request = page.waitForRequest('**/api/snapshot');
  await page.evaluate(() => (window as unknown as { disconnectLive: () => void }).disconnectLive());
  await request;
  await emit(page, [{ ...run, experiment_id: 'newer-stream-result' }]);
  release();
  await expect(page.getByRole('heading', { name: 'newer-stream-result', exact: true })).toBeVisible();
  await expect(page.getByText(/Updates are delayed/)).toHaveCount(0);
});

test('a running swarm shows researcher-colored activity over time', async ({ page }, testInfo) => {
  await installFixture(page, [demoRun()]);
  await page.goto('/#/swarms/run-demo001');
  const explorer = page.getByRole('region', { name: 'Activity over time' });
  await expect(explorer).toBeVisible();
  await expect(explorer.getByRole('img', { name: /Event volume/ })).toBeVisible();
  await expect(explorer.getByRole('img', { name: 'Researcher activity lanes' })).toBeVisible();
  await expect(explorer.getByRole('button', { name: 'tidal-memory', exact: true })).toBeVisible();
  await explorer.getByRole('button', { name: 'Talking', exact: true }).click();
  await expect(explorer.getByRole('button', { name: 'Talking', exact: true })).toHaveAttribute('aria-pressed', 'true');
  await expect(explorer.getByRole('table', { name: 'Activity stream' }).getByText('Can you share the test report so I can independently verify that?')).toBeVisible();
  await expect(explorer.getByText(/talking/)).toBeVisible();
  const capture = testInfo.outputPath('activity-over-time.png');
  await page.screenshot({ path: capture, animations: 'disabled' });
  await testInfo.attach('Activity over time', { path: capture, contentType: 'image/png' });
});

test('filters the whole board window before the display cap and renders evidence as text', async ({ page }) => {
  const run = demoRun();
  run.messages = Array.from({ length: 200 }, (_, i) => ({ id: `m-${i}`, utc: new Date(Date.now() + i * 1000).toISOString(), alias: 'tidal-memory', from: 'RESEARCHER-tidal-memory', kind: i === 0 ? 'ASK' : 'DISCOVERY', text: i === 0 ? 'Early question retained after filtering' : `Evidence ${i}` }));
  run.event_window = { shown: 200, total: 1000 };
  await installFixture(page, [run]);
  await page.goto(`/#/swarms/${run.id}`);
  await page.getByRole('tab', { name: 'Board', exact: true }).click();
  await page.getByRole('tab', { name: 'Conversation', exact: true }).click();
  await expect(page.locator('#board-panel').getByText('Early question retained after filtering', { exact: true })).toBeVisible();
  await page.getByRole('tab', { name: 'Evidence (2)', exact: true }).click();
  await page.getByRole('button', { name: 'tidal-memory/report.md', exact: true }).click();
  await expect(page.getByRole('dialog')).toBeVisible();
  await expect(page.getByText(/Evidence file <script>/)).toBeVisible();
  expect(await page.evaluate(() => (window as unknown as { fixtureScriptRan?: boolean }).fixtureScriptRan)).toBeUndefined();
});

test('opens historical, original observer and old /runs deep links and switches theme', async ({ page }) => {
  const run = { ...demoRun('run-history001', 'release-notes-review'), state: 'finished', ended: new Date().toISOString(), verdict: 'pass', elapsed: '8m', outcome: demoOutcome('passed') };
  await installFixture(page, [], [run]);
  await page.goto('/#run-history001');
  await expect(page).toHaveURL(/#\/swarms\/run-history001/);
  await expect(page.getByRole('heading', { name: 'release-notes-review', exact: true })).toBeVisible();
  await page.goto('/#/runs/run-history001');
  await expect(page).toHaveURL(/#\/swarms\/run-history001/);
  await page.goto('/#/runs');
  await expect(page).toHaveURL(/#\/swarms$/);
  await page.getByRole('button', { name: 'User Menu' }).click();
  await page.getByRole('menuitem', { name: 'Switch to Light Theme' }).click();
  await expect(page.locator('html')).toHaveClass(/light/);
});

test('Help, Add New menu, Beams login notice and experiment detail describe the operator flow', async ({ page }) => {
  await installFixture(page, [], [], demoWorkspace(), true, { beams: { state: 'login_required', host: 'controller', user: 'swarm', checked: new Date().toISOString(), message: 'The swarm user\'s Teleport session has expired, so swarm cannot list or use Beams.', login: 'TELEPORT_HOME=/tmp/tsh tsh login --proxy=example --user=swarm', beams: [] } });
  await page.goto('/#/beams');
  await expect(page.getByText('The swarm needs a Teleport login')).toBeVisible();
  await expect(page.getByText(/tsh login --proxy=example --user=swarm/)).toBeVisible();
  await page.getByRole('navigation', { name: 'Product navigation' }).getByRole('button', { name: 'Add New' }).click();
  await expect(page.getByRole('region', { name: 'Create experiment' })).toBeVisible();
  await page.getByRole('button', { name: 'Help & Support' }).click();
  await expect(page.getByRole('heading', { name: 'How Swarms works' })).toBeVisible();
  await expect(page.getByText(/swarm hold \| swarm resume \| swarm stop/)).toBeVisible();
  await expect(page.getByText(/journaled with the Teleport user/)).toBeVisible();
  await page.getByRole('button', { name: 'Got it' }).click();
  await page.getByRole('link', { name: 'Experiments', exact: true }).click();
  await page.getByRole('link', { name: 'deployment-readiness', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Goal' })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'How the result is judged' })).toBeVisible();
  await expect(page.getByRole('heading', { name: 'What this experiment consists of' })).toBeVisible();
  await expect(page.getByRole('complementary', { name: 'Experiment details' })).toBeVisible();
  await expect(page.getByText('A file exists on the researcher Beam')).toBeVisible();
  await expect(page.getByText(/Definition file|swarm experiment show|\.yaml/)).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Launch', exact: true })).toBeVisible();
});

test('launches a swarm immediately, opens it, and posts hold with JSON', async ({ page }) => {
  const run = demoRun();
  const posts: { url: string; body: unknown }[] = [];
  await installFixture(page, [run]);
  await page.route('**/api/runs', async route => {
    if (route.request().method() !== 'POST') return route.fallback();
    posts.push({ url: route.request().url(), body: route.request().postDataJSON() });
    expect(route.request().headers()['content-type']).toBe('application/json');
    await route.fulfill({ status: 202, json: { id: 'l-bbbbbbbbbbbbbbbb', experiment: 'deployment-readiness', started: new Date().toISOString(), state: 'started', run_id: 'run-started001', log: 'launches/l.log' } });
  });
  await page.route('**/api/runs/*/hold', async route => {
    posts.push({ url: route.request().url(), body: route.request().postDataJSON() });
    expect(route.request().headers()['content-type']).toBe('application/json');
    await route.fulfill({ status: 200, json: {} });
  });
  await page.goto('/#/swarms');
  await expect(page.getByRole('region', { name: 'Experiment deployment-readiness' })).toBeVisible();
  await page.getByRole('button', { name: 'Launch deployment-readiness' }).click();
  await expect.poll(() => posts.some(p => p.url.endsWith('/api/runs') && (p.body as { experiment?: string }).experiment === 'deployment-readiness')).toBe(true);
  await expect(page).toHaveURL(/#\/swarms\/run-started001$/);
  await page.goto(`/#/swarms/${run.id}`);
  await page.getByRole('button', { name: 'Hold', exact: true }).click();
  await expect.poll(() => posts.some(p => p.url.endsWith(`/${run.id}/hold`))).toBe(true);
});

test('a swarm records who launched it and every dashboard action, and the user menu shows the operator role without an email', async ({ page }) => {
  const minute = 60_000;
  const run = {
    ...demoRun(), launched_by: 'alice@example.com', journal: [
      { utc: new Date(Date.now() - 5 * minute).toISOString(), kind: 'operator', text: 'alice@example.com launched this swarm from the dashboard' },
      { utc: new Date(Date.now() - 2 * minute).toISOString(), kind: 'operator', text: 'bob@example.com ran hold from the dashboard' },
      { utc: new Date(Date.now() - minute).toISOString(), kind: 'researcher_started', beam: 'RESEARCHER-tidal-memory', text: 'Researcher started on its Beam.' },
    ],
  };
  await installFixture(page, [run], [], { ...demoWorkspace(), user: 'alice@example.com', access: 'teleport', roles: ['swarm-operator'] });
  await page.goto(`/#/swarms/${run.id}`);
  await expect(page.getByText(/Launched .* by alice@example\.com/)).toBeVisible();
  await page.getByRole('tab', { name: 'Details', exact: true }).click();
  await expect(page.getByText('Operator actions', { exact: true })).toBeVisible();
  await expect(page.getByText('bob@example.com ran hold from the dashboard', { exact: true })).toHaveCount(3);
  await expect(page.getByText(/No dashboard actions recorded/)).toHaveCount(0);
  await page.getByRole('button', { name: 'User Menu' }).click();
  const menu = page.getByRole('menu', { name: 'User menu' });
  await expect(menu.getByText('Operator role', { exact: true })).toBeVisible();
  await expect(menu.getByText('swarm-operator', { exact: true })).toBeVisible();
  await expect(menu.getByText(/@example\.com/)).toHaveCount(0);
});

test('uses the cluster rail and full page width, reserving space only for an open researcher inspector', async ({ page }, testInfo) => {
  const run = demoRun();
  await installFixture(page, [run]);
  await page.goto(`/#/swarms/${run.id}`);
  await expect(page.getByRole('tab', { name: /^Events/ })).toHaveAttribute('aria-selected', 'true');
  await expect(page.getByRole('region', { name: 'Activity over time' })).toBeVisible();
  await openResearchers(page);
  const main = page.getByRole('main');
  const table = page.locator('#researchers-panel');
  const inspector = page.getByRole('complementary', { name: 'Researcher detail' });
  await expect(page.getByRole('button', { name: 'Select researcher tidal-memory' })).toBeVisible();
  const mainRect = (await main.boundingBox())!;
  expect(mainRect.x).toBe(84);
  expect(mainRect.width).toBe(1440 - 84);
  const tableRect = (await table.boundingBox())!;
  expect(tableRect.x).toBe(124);
  expect(tableRect.width).toBe(1440 - 84 - 80);
  await expect(inspector).not.toBeVisible();
  await expect(page.getByRole('navigation', { name: 'Product navigation' })).toHaveCSS('width', '84px');
  await page.getByRole('button', { name: 'Select researcher tidal-memory' }).click();
  await expect(inspector).toBeVisible();
  await expect(inspector).toHaveCSS('width', '450px');
  await expect.poll(async () => (await table.boundingBox())!.width).toBe(tableRect.width - 450);
  await page.getByText('sub-one', { exact: true }).click();
  await expect(inspector.getByText('All deployment tests pass. One rollback procedure needs revision.', { exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Close researcher detail' }).click();
  await expect(inspector).not.toBeVisible();
  await expect(page.getByRole('button', { name: 'Select researcher tidal-memory' })).toBeFocused();
  await page.getByRole('button', { name: 'Select researcher tidal-memory' }).click();
  await expect(inspector.getByText('All deployment tests pass. One rollback procedure needs revision.', { exact: true })).toBeVisible();
  await page.keyboard.press('Escape');
  await expect(inspector).not.toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  const screenshot = testInfo.outputPath('swarm-full-width.png');
  await page.screenshot({ path: screenshot, animations: 'disabled' });
  await testInfo.attach('Swarm · full width', { path: screenshot, contentType: 'image/png' });
});

test('a finished swarm replaces its live snapshot without resetting the workspace', async ({ page }) => {
  const run = demoRun();
  const finished = { ...run, state: 'finished', ended: new Date().toISOString(), elapsed: '8m', termination: 'deadline', outcome: demoOutcome('finished') };
  await installFixture(page, [run]);
  await page.route(`**/api/runs/${run.id}`, async route => { await route.fulfill({ json: finished }); });
  await page.goto(`/#/swarms/${run.id}`);
  await page.getByRole('tab', { name: 'Board', exact: true }).click();
  await page.getByRole('tab', { name: 'Conversation', exact: true }).click();
  await emit(page, []);
  await expect(page.getByText('Goal not reached', { exact: true }).first()).toBeVisible();
  await expect(page.getByRole('tab', { name: 'Board', exact: true })).toHaveAttribute('aria-selected', 'true');
  await expect(page.getByRole('tab', { name: 'Conversation', exact: true })).toHaveAttribute('aria-selected', 'true');
});

test('a delayed initial HTTP response cannot overwrite a newer live snapshot', async ({ page }) => {
  const run = demoRun();
  await installFixture(page, [run]);
  let releaseInitial!: () => void;
  const ready = new Promise<void>(resolve => { releaseInitial = resolve; });
  await page.route('**/api/live', async route => { await ready; await route.fulfill({ json: [run] }); });
  await page.goto(`/#/swarms/${run.id}`);
  await expect(page.getByRole('heading', { name: 'deployment-readiness', exact: true })).toBeVisible();
  await emit(page, [{ ...run, experiment_id: 'updated-from-stream' }]);
  await expect(page.getByRole('heading', { name: 'updated-from-stream', exact: true })).toBeVisible();
  const response = page.waitForResponse('**/api/live');
  releaseInitial();
  await response;
  await expect(page.getByRole('heading', { name: 'updated-from-stream', exact: true })).toBeVisible();
});

test('bundles Teleport fonts and tokens, without browser errors or remote assets', async ({ page }, testInfo) => {
  const errors: string[] = [];
  const remoteAssets: string[] = [];
  page.on('pageerror', error => errors.push(error.message));
  page.on('request', request => {
    if (['font', 'stylesheet', 'script', 'image'].includes(request.resourceType()) && new URL(request.url()).origin !== 'http://127.0.0.1:7780') remoteAssets.push(request.url());
  });
  const run = demoRun();
  await installFixture(page, [run]);
  await page.goto('/#/swarms');
  await expect(page.getByRole('article', { name: 'Swarm of deployment-readiness' })).toBeVisible();
  await page.evaluate(() => document.fonts.ready);
  expect(await page.getByRole('navigation', { name: 'Swarms toolbar', exact: true }).evaluate(element => element.getBoundingClientRect().top)).toBe(0);
  expect(await page.evaluate(() => getComputedStyle(document.body).backgroundColor)).toBe('rgb(12, 20, 61)');
  expect(await page.evaluate(() => getComputedStyle(document.querySelector('main')!).fontFamily)).toContain('Ubuntu2');
  const darkList = testInfo.outputPath('swarms-dark.png');
  await page.screenshot({ path: darkList, fullPage: true, animations: 'disabled' });
  await testInfo.attach('Swarms · dark', { path: darkList, contentType: 'image/png' });
  await page.getByRole('link', { name: 'Open swarm' }).click();
  await expect(page.getByRole('heading', { name: 'deployment-readiness', exact: true })).toBeVisible();
  expect(errors).toEqual([]);
  expect(remoteAssets).toEqual([]);
});

test('matches native Beams chrome and creates an experiment from Add New with only the required fields', async ({ page }) => {
  const workspace = demoWorkspace();
  await installFixture(page, [], [], workspace);
  let posted: unknown;
  await page.route('**/api/experiments', async route => {
    if (route.request().method() !== 'POST') return route.fallback();
    posted = route.request().postDataJSON();
    expect(route.request().headers()['content-type']).toBe('application/json');
    workspace.experiments.push({ id: 'my-study', name: 'my-study', goal: 'Find the planted token.', agents: 4, deadline: '45m', judging: 'none' });
    await route.fulfill({ status: 201, json: { id: 'my-study' } });
  });
  await page.route('**/api/experiments/my-study', route => route.fulfill({ json: { ...demoExperiment('my-study'), goal: 'Find the planted token.', agents: 4, deadline: '45m' } }));
  await page.goto('/');
  await expect(page.getByRole('navigation', { name: 'Swarms toolbar' }).getByRole('img', { name: 'Beams' })).toBeVisible();
  await expect(page.getByRole('navigation', { name: 'Swarms toolbar' }).getByText('Swarms', { exact: true })).toHaveCount(0);
  await expect(page.getByText('Beam Swarm')).toHaveCount(0);
  await page.getByRole('navigation', { name: 'Product navigation' }).getByRole('button', { name: 'Add New' }).click();
  const dialog = page.getByRole('region', { name: 'Create experiment' });
  await expect(dialog.getByRole('button', { name: 'Standard editor', exact: true })).toHaveAttribute('aria-pressed', 'true');
  await expect(dialog.getByRole('button', { name: 'YAML editor', exact: true })).toBeVisible();
  await expect(dialog.getByRole('region', { name: 'Page info' })).toBeVisible();
  await expect(dialog.getByRole('button', { name: 'Create', exact: true })).toBeDisabled();
  await dialog.getByRole('textbox', { name: 'Goal' }).fill('Find the planted token.');
  await expect(dialog.getByRole('textbox', { name: 'Name' })).toHaveValue('find-planted-token');
  await dialog.getByRole('textbox', { name: 'Name' }).fill('bad name');
  await expect(dialog.getByText(/letters, numbers, dashes or underscores/)).toBeVisible();
  await expect(dialog.getByRole('button', { name: 'Create', exact: true })).toBeDisabled();
  await dialog.getByRole('textbox', { name: 'Name' }).fill('my-study');
  await expect(dialog.getByRole('spinbutton', { name: 'Researchers' })).toHaveValue('2');
  await expect(dialog.getByRole('textbox', { name: 'Deadline' })).toHaveValue('20m');
  await expect(dialog.getByRole('tab', { name: 'Human review' })).toHaveAttribute('aria-selected', 'true');
  await expect(dialog.getByText(/person/i)).toHaveCount(0);
  await dialog.getByRole('spinbutton', { name: 'Researchers' }).fill('4');
  await dialog.getByRole('textbox', { name: 'Deadline' }).fill('45m');
  await expect(dialog.getByRole('button', { name: /Advanced options/ })).toHaveAttribute('aria-expanded', 'false');
  await expect(dialog.getByText('Shared board', { exact: true })).toBeHidden();
  await expect(dialog.getByText(/swarm run/)).toHaveCount(0);
  await dialog.getByRole('button', { name: 'Create', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'my-study', exact: true })).toBeVisible();
  expect(posted).toEqual({ id: 'my-study', goal: 'Find the planted token.', agents: 4, deadline: '45m' });
});

test('creates and launches in one step with an automatic check and one advanced option', async ({ page }) => {
  const workspace = demoWorkspace();
  await installFixture(page, [], [], workspace);
  const posts: { path: string; body: unknown }[] = [];
  await page.route('**/api/experiments', async route => {
    if (route.request().method() !== 'POST') return route.fallback();
    posts.push({ path: '/api/experiments', body: route.request().postDataJSON() });
    workspace.experiments.push({ id: 'find-planted-token', name: 'find-planted-token', goal: 'Find the planted token.', agents: 2, deadline: '20m', judging: 'automatic' });
    await route.fulfill({ status: 201, json: { id: 'find-planted-token' } });
  });
  await page.route('**/api/runs', async route => {
    if (route.request().method() !== 'POST') return route.fallback();
    posts.push({ path: '/api/runs', body: route.request().postDataJSON() });
    await route.fallback();
  });
  await page.goto('/#/experiments');
  await page.getByRole('button', { name: 'New experiment' }).first().click();
  const dialog = page.getByRole('region', { name: 'Create experiment' });
  await dialog.getByRole('textbox', { name: 'Goal' }).fill('Find the planted token.');
  await dialog.getByRole('tab', { name: 'Automatic check' }).click();
  await expect(dialog.getByRole('tab', { name: 'File on the Beam' })).toHaveAttribute('aria-selected', 'true');
  await expect(dialog.getByRole('textbox', { name: 'Path' })).toHaveValue('/home/beams/swarm/work/result.txt');
  await expect(dialog.getByRole('checkbox', { name: /Stop the swarm once the check passes/ })).toBeChecked();
  await dialog.getByRole('textbox', { name: 'Must contain' }).fill('FLAG{');
  await dialog.getByRole('button', { name: /Advanced options/ }).click();
  await expect(dialog.getByRole('checkbox', { name: /Shared files/ })).toBeChecked();
  await dialog.getByText('Shared files', { exact: true }).click();
  await expect(dialog.getByRole('checkbox', { name: /Shared files/ })).not.toBeChecked();
  await expect(dialog.getByRole('button', { name: /Advanced options/ })).toContainText('1 changed');
  await dialog.getByRole('button', { name: 'Create and launch' }).click();
  await expect(page).toHaveURL(/#\/swarms\/run-started001$/);
  expect(posts).toEqual([
    { path: '/api/experiments', body: { id: 'find-planted-token', goal: 'Find the planted token.', agents: 2, deadline: '20m', judging: 'automatic', check: { type: 'file', path: '/home/beams/swarm/work/result.txt', contains: 'FLAG{', nonempty: false }, stop_on_pass: true, artifacts: 'off' } },
    { path: '/api/runs', body: { experiment: 'find-planted-token' } },
  ]);
});

test('creates an experiment directly from the native YAML editor', async ({ page }) => {
  const workspace = demoWorkspace([]);
  await installFixture(page, [], [], workspace);
  let posted: { yaml: string } | undefined;
  await page.route('**/api/experiments/yaml', async route => {
    if (route.request().method() !== 'POST') return route.fallback();
    posted = route.request().postDataJSON();
    workspace.experiments.push({ id: 'yaml-study', name: 'yaml-study', goal: 'Inspect the evidence.', agents: 2, deadline: '20m', judging: 'review' });
    await route.fulfill({ status: 201, json: { id: 'yaml-study' } });
  });
  await page.route('**/api/experiments/yaml-study', route => route.fulfill({ json: demoExperiment('yaml-study') }));
  await page.goto('/#/experiments');
  await expect(page.getByRole('heading', { name: 'Create Your First Experiment' })).toBeVisible();
  await page.getByRole('button', { name: 'Use YAML' }).click();
  const dialog = page.getByRole('region', { name: 'Create experiment' });
  await expect(dialog.getByRole('button', { name: 'YAML editor', exact: true })).toHaveAttribute('aria-pressed', 'true');
  await expect(dialog.getByText(/Not all YAML edits can be represented/)).toBeVisible();
  await dialog.getByRole('textbox', { name: 'Experiment YAML' }).fill(`id: yaml-study
goal: Inspect the evidence.
limits:
  agents: 2
  deadline: 20m
review:
  required: true
`);
  await dialog.getByRole('button', { name: 'Create', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'yaml-study', exact: true })).toBeVisible();
  expect(posted?.yaml).toContain('id: yaml-study');
});

test('creator separates providers from models and keeps model IDs with their provider', async ({ page }, testInfo) => {
  await installFixture(page, [], [], demoWorkspace());
  let posted: Record<string, unknown> | undefined;
  await page.route('**/api/experiments', async route => {
    if (route.request().method() !== 'POST') return route.fallback();
    posted = route.request().postDataJSON();
    await route.fulfill({ status: 201, json: { id: 'model-study' } });
  });
  await page.route('**/api/experiments/model-study', route => route.fulfill({ json: demoExperiment('model-study') }));
  await page.goto('/#/experiments');
  await page.getByRole('button', { name: 'New experiment', exact: true }).click();
  const dialog = page.getByRole('region', { name: 'Create experiment' });
  await dialog.getByRole('textbox', { name: 'Goal', exact: true }).fill('Compare research results.');
  await dialog.getByRole('textbox', { name: 'Name', exact: true }).fill('model-study');
  await expect(dialog.getByText('Models', { exact: true })).toHaveCount(0);
  await dialog.getByRole('combobox', { name: 'Model', exact: true }).selectOption('claude-sonnet-4-6');
  const provider = dialog.getByRole('group', { name: 'Provider', exact: true });
  await provider.getByRole('tab', { name: 'Codex' }).click();
  await expect(dialog.getByRole('combobox', { name: 'Model', exact: true })).toHaveValue('');
  await expect(dialog.getByRole('combobox', { name: 'Fallback model', exact: true })).toHaveValue('claude-sonnet-4-6');
  await dialog.getByRole('combobox', { name: 'Model', exact: true }).selectOption('openai.gpt-5.6-terra');
  await provider.getByRole('tab', { name: 'Claude' }).click();
  await expect(dialog.getByRole('combobox', { name: 'Model', exact: true })).toHaveValue('claude-sonnet-4-6');
  await provider.getByRole('tab', { name: 'Codex' }).click();
  await page.screenshot({ path: testInfo.outputPath('create-provider-model.png'), animations: 'disabled' });
  await dialog.getByRole('button', { name: 'Create', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'model-study', exact: true })).toBeVisible();
  expect(posted).toMatchObject({ primary: 'codex', primary_model: 'openai.gpt-5.6-terra', fallback: 'claude', fallback_model: 'claude-sonnet-4-6' });
});

test('edits experiment settings, models and existing budgets without replacing unrelated fields', async ({ page }, testInfo) => {
  const policy = { agent_budget_usd: 5 };
  const summary = { enabled: true, master: 'first' };
  const workspace = { ...demoWorkspace(), experiments: [{ id: 'puffin', name: 'puffin', goal: 'Find a puffin photo.', agents: 2, deadline: '3m', budget: policy, final_summary: summary }] };
  const detail = { ...demoExperiment('puffin'), goal: 'Find a puffin photo.', agents: 2, deadline: '3m', runner: { primary: { provider: 'codex', model: 'gpt-5.4' }, fallback: [{ provider: 'claude', model: 'claude-opus-4-6' }] }, research: { budget: policy, final_summary: summary } };
  const details = { puffin: detail };
  await installFixture(page, [], [], workspace, true, { experiments: details });
  let posted: Record<string, unknown> | undefined;
  await page.route('**/api/experiments/puffin', async route => {
    if (route.request().method() !== 'PATCH') return route.fallback();
    posted = route.request().postDataJSON();
    expect(route.request().headers()['content-type']).toBe('application/json');
    details.puffin = { ...detail, goal: 'Find and compare puffin photos.', agents: 3, deadline: '4m', revision: 'updated-revision', runner: { ...detail.runner, fallback: [{ provider: 'claude', model: 'claude-sonnet-4-6' }] }, research: { budget: { ...policy, agent_budget_usd: 7 }, final_summary: summary } };
    workspace.experiments[0] = { ...workspace.experiments[0], goal: details.puffin.goal, agents: 3, deadline: '4m', budget: details.puffin.research.budget };
    await route.fulfill({ json: details.puffin });
  });
  await page.goto('/#/experiments/puffin');
  await expect(page.getByText('Stop threshold', { exact: true })).toHaveCount(0);
  await page.getByRole('button', { name: 'Edit experiment', exact: true }).click();
  const dialog = page.getByRole('dialog', { name: 'Edit experiment' });
  await expect(dialog.getByRole('spinbutton', { name: 'Stop at remaining (%)', exact: true })).toHaveCount(0);
  await expect(dialog.getByRole('spinbutton', { name: 'Total budget (USD)', exact: true })).toHaveCount(0);
  await expect(dialog.getByRole('spinbutton', { name: 'Summary budget (USD)', exact: true })).toHaveCount(0);
  await expect(dialog.getByRole('spinbutton', { name: 'Maximum output tokens', exact: true })).toHaveCount(0);
  await expect(dialog.getByRole('textbox', { name: 'Summary timeout', exact: true })).toHaveCount(0);
  await expect(dialog.getByRole('button', { name: 'Save changes', exact: true })).toBeDisabled();
  await expect(dialog.getByRole('combobox', { name: 'Model', exact: true })).toHaveValue('gpt-5.4');
  await dialog.getByRole('textbox', { name: 'Goal', exact: true }).fill('Find and compare puffin photos.');
  await dialog.getByRole('spinbutton', { name: 'Researchers', exact: true }).fill('3');
  await dialog.getByRole('textbox', { name: 'Deadline', exact: true }).fill('4m');
  await dialog.getByRole('combobox', { name: 'Fallback model', exact: true }).selectOption('claude-sonnet-4-6');
  await dialog.getByRole('spinbutton', { name: 'Budget per researcher (USD)', exact: true }).fill('7');
  await expect(dialog).toBeVisible();
  await page.screenshot({ path: testInfo.outputPath('edit-experiment.png'), animations: 'disabled' });
  await dialog.getByRole('button', { name: 'Save changes', exact: true }).click();
  await expect(dialog).not.toBeVisible();
  await expect(page.getByRole('paragraph').filter({ hasText: 'Find and compare puffin photos.' })).toBeVisible();
  await expect(page.getByText('$21.00', { exact: true })).toBeVisible();
  expect(posted).toEqual({ revision: 'fixture-revision', goal: 'Find and compare puffin photos.', agents: 3, deadline: '4m', fallback: [{ provider: 'claude', model: 'claude-sonnet-4-6' }], budget: { ...policy, agent_budget_usd: 7 } });
  await page.getByRole('button', { name: 'Edit experiment', exact: true }).click();
  await expect(dialog.getByRole('textbox', { name: 'Goal', exact: true })).toHaveValue('Find and compare puffin photos.');
  await expect(dialog.getByRole('button', { name: 'Save changes', exact: true })).toBeDisabled();
  await page.setViewportSize({ width: 390, height: 844 });
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  const saveBounds = await dialog.getByRole('button', { name: 'Save changes', exact: true }).boundingBox();
  expect(saveBounds).not.toBeNull();
  expect(saveBounds!.y + saveBounds!.height).toBeLessThanOrEqual(844);
  await page.screenshot({ path: testInfo.outputPath('edit-experiment-mobile.png'), animations: 'disabled' });
  await dialog.getByRole('button', { name: 'Cancel', exact: true }).click();
});

test('a conflicting experiment edit keeps typed changes and shows the server reason', async ({ page }) => {
  await installFixture(page);
  let latest = demoExperiment();
  let postedRevision: string | undefined;
  await page.route('**/api/experiments/deployment-readiness', route => {
    if (route.request().method() === 'GET') return route.fulfill({ json: latest });
    if (route.request().method() !== 'PATCH') return route.fallback();
    postedRevision = route.request().postDataJSON().revision;
    return route.fulfill({ status: 409, body: 'This experiment changed since you opened it. Close the editor and reopen it before saving.' });
  });
  await page.goto('/#/experiments/deployment-readiness');
  await page.getByRole('button', { name: 'Edit experiment', exact: true }).click();
  const dialog = page.getByRole('dialog', { name: 'Edit experiment' });
  await dialog.getByRole('textbox', { name: 'Goal', exact: true }).fill('My unsaved goal.');
  // Background catalog updates must not replace the editor's opening revision.
  latest = { ...latest, goal: 'Someone else updated the goal.', revision: 'external-revision' };
  const refreshed = page.waitForResponse(response => response.url().endsWith('/api/experiments/deployment-readiness') && response.request().method() === 'GET');
  await page.evaluate(workspace => (window as unknown as { emitWorkspace: (value: unknown) => void }).emitWorkspace(workspace), demoWorkspace([{ id: 'deployment-readiness', name: 'deployment-readiness', goal: latest.goal, agents: 20, deadline: '4h', judging: 'automatic' }]));
  await refreshed;
  await dialog.getByRole('button', { name: 'Save changes', exact: true }).click();
  await expect(dialog.getByText(/This experiment changed since you opened it/)).toBeVisible();
  await expect(dialog.getByRole('textbox', { name: 'Goal', exact: true })).toHaveValue('My unsaved goal.');
  expect(postedRevision).toBe('fixture-revision');
});

test('shows the server reason when an experiment cannot be created', async ({ page }) => {
  await installFixture(page, [], [], demoWorkspace());
  await page.route('**/api/experiments', route => {
    if (route.request().method() !== 'POST') return route.fallback();
    return route.fulfill({ status: 409, contentType: 'text/plain', body: 'An experiment with this name already exists.\n' });
  });
  await page.goto('/');
  await page.getByRole('navigation', { name: 'Product navigation' }).getByRole('button', { name: 'Add New' }).click();
  const dialog = page.getByRole('region', { name: 'Create experiment' });
  await dialog.getByRole('textbox', { name: 'Goal' }).fill('g');
  await dialog.getByRole('textbox', { name: 'Name' }).fill('taken');
  await dialog.getByRole('button', { name: 'Create', exact: true }).click();
  await expect(dialog.getByText('An experiment with this name already exists.')).toBeVisible();
});

test('uses native resource skeletons while data is pending', async ({ page }, testInfo) => {
  await installFixture(page, [], [], demoWorkspace(), false);
  let release!: () => void;
  const pending = new Promise<void>(resolve => { release = resolve; });
  await page.route('**/api/workspace', async route => {
    await pending;
    await route.fulfill({ json: demoWorkspace([{ id: 'documentation-review', name: 'documentation-review', goal: 'Review documents.' }]) });
  });
  await page.goto('/#/experiments');
  const skeleton = page.getByRole('status', { name: 'Loading experiments' });
  await expect(skeleton).toHaveAttribute('aria-busy', 'true');
  await expect(page.getByRole('heading', { name: 'Create your first experiment' })).not.toBeVisible();
  const capture = testInfo.outputPath('experiments-loading.png');
  await page.screenshot({ path: capture, animations: 'disabled' });
  await testInfo.attach('Native resource skeletons', { path: capture, contentType: 'image/png' });
  release();
  await expect(page.getByRole('link', { name: 'documentation-review', exact: true })).toBeVisible();
});

test('Beams lists live use and a failed launch appears under Active', async ({ page }) => {
  const launch = { id: 'l-failedfailedfail', experiment: 'deployment-readiness', started: new Date().toISOString(), state: 'failed' as const, error: 'the Teleport session has expired', login: 'tsh login --proxy=example', log: 'launches/l-failedfailedfail.log' };
  await installFixture(page, [], [], demoWorkspace(), true, { launches: [launch], beams: demoBeams() });
  await page.goto('/#/swarms');
  await expect(page.getByText('deployment-readiness did not launch')).toBeVisible();
  await expect(page.getByText('the Teleport session has expired')).toBeVisible();
  await page.getByRole('link', { name: 'Beams', exact: true }).click();
  await expect(page.getByRole('row', { name: /^mighty-vault/ }).getByText('Controller', { exact: true })).toBeVisible();
  await expect(page.getByText('In a swarm', { exact: true })).toBeVisible();
  await expect(page.getByText('Available', { exact: true }).first()).toBeVisible();
  await expect(page.getByRole('link', { name: 'run-demo001' })).toBeVisible();
});

test('a swarm whose supervisor exited is cleaned up automatically, with no button to press', async ({ page }, testInfo) => {
  const now = Date.now();
  const cleaning = {
    ...demoRun('run-cleanup001', 'zero'), state: 'quarantined', ended: new Date(now - 3 * 86400000).toISOString(),
    outcome: {
      key: 'cleaning_up', label: 'Cleaning up', tone: 'warning' as const,
      detail: "Swarm could not confirm that every researcher stopped, so the result is not valid. Swarm is stopping any researchers still running and removing the experiment's network rules, then it releases the Beams. The last attempt failed: tsh beams ls: connection refused.",
      next: 'Swarm retries automatically. To retry now, run swarm cleanup where swarm runs.',
      cleanup: { attempts: 2, last_attempt: new Date(now - 60000).toISOString(), next_attempt: new Date(now + 180000).toISOString(), last_error: 'tsh beams ls: connection refused' },
    },
  };
  const beams = demoBeams();
  beams.beams.push({ alias: 'amber-sphere', use: 'cleanup', run_id: 'run-cleanup001', owner: 'swarm', region: 'us-west-2' });
  await installFixture(page, [], [cleaning], demoWorkspace(), true, { beams });
  await page.goto('/#/swarms');
  const card = page.getByRole('article', { name: 'Cleaning up after zero' });
  await expect(card).toBeVisible();
  await expect(card.getByText('Cleaning up', { exact: true })).toBeVisible();
  await expect(card.getByText(/2 attempts so far, the last .* ago\. Next attempt in .*\./)).toBeVisible();
  await expect(page.getByRole('button', { name: /^(Stop|Clean up)$/ })).toHaveCount(0);
  await expect(page.getByText('No active swarms', { exact: true })).toHaveCount(0);
  await expect(page.getByText('No finished swarms yet')).toBeVisible();
  const capture = testInfo.outputPath('swarms-cleaning-up.png');
  await page.screenshot({ path: capture, animations: 'disabled' });
  await testInfo.attach('Swarms · automatic cleanup', { path: capture, contentType: 'image/png' });
  await card.getByRole('link', { name: 'Open swarm' }).click();
  await expect(page.getByText('No action needed.')).toHaveCount(0);
  await expect(page.getByText('Swarm retries automatically. To retry now, run swarm cleanup where swarm runs.')).toBeVisible();
  await expect(page.getByRole('button', { name: /^(Stop|Clean up)$/ })).toHaveCount(0);
  await page.getByRole('link', { name: 'Beams', exact: true }).click();
  await expect(page.getByText('1 being cleaned up')).toBeVisible();
  await expect(page.getByText('Cleaning up', { exact: true })).toBeVisible();
});

test('mobile view keeps navigation usable and an empty Active section offers experiments', async ({ page }, testInfo) => {
  await page.setViewportSize({ width: 390, height: 844 });
  await installFixture(page, [], [], demoWorkspace());
  await page.goto('/');
  await expect(page.getByRole('heading', { name: 'Start a swarm' }).first()).toBeVisible();
  await page.getByRole('link', { name: 'View experiments' }).first().click();
  await expect(page).toHaveURL(/#\/experiments/);
  await page.getByRole('navigation', { name: 'Product navigation' }).getByRole('button', { name: 'Add New' }).click();
  const create = page.getByRole('region', { name: 'Create experiment' });
  await expect(create.getByRole('heading', { name: 'Create a new Experiment', exact: true })).toBeVisible();
  await create.getByRole('textbox', { name: 'Goal' }).fill('Mobile experiment.');
  await expect(create.getByRole('tab', { name: 'Human', exact: true })).toBeVisible();
  await create.getByRole('button', { name: 'Close', exact: true }).click();
  await page.getByRole('button', { name: 'Discard Changes and Close' }).click();
  await page.getByRole('link', { name: 'Beams', exact: true }).click();
  await expect(page.getByRole('heading', { name: 'Beams', exact: true })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth + 1)).toBe(true);
  const mobile = testInfo.outputPath('beams-mobile.png');
  await page.screenshot({ path: mobile, animations: 'disabled' });
  await testInfo.attach('Beams · mobile', { path: mobile, contentType: 'image/png' });
});

test('the controller badge sits in the top bar, never shows its own URL, and pauses new swarms while draining', async ({ page }) => {
  const workspace = demoWorkspace();
  workspace.controller = {
    host: 'beam', writes: 'draining', beam: 'mighty-vault', remaining: '1h 40m', url: 'http://127.0.0.1:7780',
    detail: 'This controller Beam is near expiry, so new swarms are paused. It boots a successor and copies state here before the Beam is deleted.',
    next: 'Swarm starts a successor Beam automatically.',
  };
  await installFixture(page, [], [], workspace);
  await page.goto('/');
  const badge = page.getByRole('navigation', { name: 'Swarms toolbar' }).getByRole('button', { name: 'Controller mighty-vault, 1h 40m left, Handing over' });
  await expect(badge).toBeVisible();
  await expect(page.getByRole('heading', { name: 'Start a swarm' }).first()).toBeVisible();
  await page.getByRole('navigation', { name: 'Product navigation' }).getByRole('link', { name: 'Swarms', exact: true }).click();
  const host = page.getByRole('region', { name: 'Swarm controller' });
  await expect(host).toBeVisible();
  await expect(host.getByRole('heading', { name: 'mighty-vault' })).toBeVisible();
  await expect(host.getByText('This Beam hosts the dashboard. It is not a swarm.')).toBeVisible();
  await expect(page.getByRole('article', { name: 'Controller mighty-vault' })).toHaveCount(0);
  await expect(page.getByRole('navigation', { name: 'Swarms toolbar' }).getByText(/near expiry/)).toBeHidden();
  await badge.click();
  await expect(page.getByText(/near expiry, so new swarms are paused/)).toBeVisible();
  await expect(page.getByText('Handing over', { exact: true }).first()).toBeVisible();
  const dot = 'span[aria-hidden="true"]';
  const tagDot = await page.getByText('Handing over', { exact: true }).first().locator(dot).evaluate(e => getComputedStyle(e).backgroundColor);
  expect(tagDot).toBe(await badge.locator(dot).evaluate(e => getComputedStyle(e).backgroundColor));
  await expect(page.getByText(/127\.0\.0\.1/)).toHaveCount(0);
  await expect(page.getByRole('link', { name: /Open controller dashboard/ })).toHaveCount(0);
  await page.keyboard.press('Escape');
  await page.getByRole('link', { name: 'View experiments' }).first().click();
  await expect(page.getByRole('button', { name: 'Launch deployment-readiness' })).toBeDisabled();
  await page.getByRole('navigation', { name: 'Product navigation' }).getByRole('button', { name: 'Add New' }).click();
  const create = page.getByRole('region', { name: 'Create experiment' });
  await create.getByRole('textbox', { name: 'Goal' }).fill('Find the planted token.');
  await expect(create.getByRole('button', { name: 'Create', exact: true })).toBeEnabled();
  await expect(create.getByRole('button', { name: 'Create and launch' })).toBeDisabled();
});

test('creation budget is opt-in and selects configured models when enabled', async ({ page }) => {
  await installFixture(page, [], [], demoWorkspace());
  let posted: Record<string, unknown> | undefined;
  await page.route('**/api/experiments', async route => {
    if (route.request().method() !== 'POST') return route.fallback();
    posted = route.request().postDataJSON();
    await route.fulfill({ status: 201, json: { id: 'budget-study' } });
  });
  await page.route('**/api/experiments/budget-study', route => route.fulfill({ json: demoExperiment('budget-study') }));
  await page.goto('/#/experiments');
  await page.getByRole('button', { name: 'New experiment', exact: true }).click();
  const dialog = page.getByRole('region', { name: 'Create experiment' });
  const toggle = dialog.getByRole('checkbox', { name: 'Set an inference budget', exact: true });
  const amount = dialog.getByRole('spinbutton', { name: 'Budget per researcher (USD)', exact: true });
  await expect(toggle).not.toBeChecked();
  await expect(amount).toHaveCount(0);
  await dialog.getByRole('textbox', { name: 'Goal', exact: true }).fill('Research puffin photos');
  await dialog.getByRole('textbox', { name: 'Name', exact: true }).fill('budget-study');
  await dialog.getByText('Set an inference budget', { exact: true }).click();
  await expect(amount).toHaveValue('5');
  await expect(dialog.getByRole('combobox', { name: 'Model', exact: true })).toHaveValue('claude-sonnet-4-6');
  await expect(dialog.getByRole('combobox', { name: 'Fallback model', exact: true })).toHaveValue('gpt-5.4');
  await expect(dialog.getByRole('button', { name: 'Create', exact: true })).toBeEnabled();
  await dialog.getByText('Set an inference budget', { exact: true }).click();
  await expect(amount).toHaveCount(0);
  await expect(dialog.getByRole('button', { name: 'Create', exact: true })).toBeEnabled();
  await dialog.getByText('Set an inference budget', { exact: true }).click();
  await dialog.getByRole('combobox', { name: 'Model', exact: true }).selectOption('claude-opus-4-6');
  await dialog.getByRole('combobox', { name: 'Fallback model', exact: true }).selectOption('gpt-5.4');
  await amount.fill('6');
  await dialog.getByRole('button', { name: 'Create', exact: true }).click();
  expect(posted).toMatchObject({ budget: { agent_budget_usd: 6 }, primary: 'claude', primary_model: 'claude-opus-4-6', fallback: 'codex', fallback_model: 'gpt-5.4' });
});

for (const choice of [
  { provider: 'Claude', model: 'claude-opus-5[1m]' },
]) test(`unpriced ${choice.provider} choices are usable without a budget and cannot start budgeted work`, async ({ page }) => {
  await installFixture(page, [], [], demoWorkspace());
  await page.route('**/api/models', route => route.fulfill({ json: {
    models: { claude: ['claude-opus-5[1m]', 'claude-sonnet-4-6'], codex: ['gpt-5.4'] },
    budget_models: { claude: ['claude-sonnet-4-6'], codex: ['gpt-5.4'] },
  } }));
  let posted: Record<string, unknown> | undefined;
  await page.route('**/api/experiments', async route => {
    if (route.request().method() !== 'POST') return route.fallback();
    posted = route.request().postDataJSON();
    await route.fulfill({ status: 201, json: { id: 'opus-study' } });
  });
  await page.route('**/api/experiments/opus-study', route => route.fulfill({ json: demoExperiment('opus-study') }));
  await page.goto('/#/experiments');
  await page.getByRole('button', { name: 'New experiment', exact: true }).click();
  const dialog = page.getByRole('region', { name: 'Create experiment' });
  await dialog.getByRole('textbox', { name: 'Goal', exact: true }).fill('Research puffin photos with Opus');
  await dialog.getByRole('textbox', { name: 'Name', exact: true }).fill('opus-study');
  await dialog.getByRole('group', { name: 'Provider', exact: true }).getByRole('tab', { name: choice.provider }).click();
  const model = dialog.getByRole('combobox', { name: 'Model', exact: true });
  await model.selectOption(choice.model);
  await expect(dialog.getByRole('button', { name: 'Create', exact: true })).toBeEnabled();
  await dialog.getByText('Set an inference budget', { exact: true }).click();
  await expect(model).toHaveValue(choice.model);
  await expect(model.locator(`option[value="${choice.model}"]`)).toBeDisabled();
  await expect(dialog.getByRole('button', { name: 'Create', exact: true })).toBeDisabled();
  await dialog.getByText('Set an inference budget', { exact: true }).click();
  await dialog.getByRole('button', { name: 'Create', exact: true }).click();
  expect(posted?.primary_model).toBe(choice.model);
  expect(posted).not.toHaveProperty('budget');
});

for (const choice of [
  { provider: 'Claude', models: ['claude-sonnet-5', 'claude-haiku-4-5-20251001', 'claude-opus-4-6', 'claude-opus-4-6[1m]', 'claude-opus-5', 'claude-opus-5[1m]'] },
  { provider: 'Codex', models: ['openai.gpt-5.4', 'openai.gpt-5.5', 'openai.gpt-5.6-luna', 'openai.gpt-5.6-terra', 'openai.gpt-5.6-sol'] },
]) test(`priced ${choice.provider} models can be selected with a budget and retain their exact IDs`, async ({ page }) => {
  await installFixture(page, [], [], demoWorkspace());
  let posted: Record<string, unknown> | undefined;
  await page.route('**/api/experiments', async route => {
    if (route.request().method() !== 'POST') return route.fallback();
    posted = route.request().postDataJSON();
    await route.fulfill({ status: 201, json: { id: 'codex-study' } });
  });
  await page.route('**/api/experiments/codex-study', route => route.fulfill({ json: demoExperiment('codex-study') }));
  await page.goto('/#/experiments');
  await page.getByRole('button', { name: 'New experiment', exact: true }).click();
  const dialog = page.getByRole('region', { name: 'Create experiment' });
  await dialog.getByRole('textbox', { name: 'Goal', exact: true }).fill('Research puffin photos');
  await dialog.getByRole('textbox', { name: 'Name', exact: true }).fill('codex-study');
  await dialog.getByRole('group', { name: 'Provider', exact: true }).getByRole('tab', { name: choice.provider }).click();
  await dialog.getByText('Set an inference budget', { exact: true }).click();
  const model = dialog.getByRole('combobox', { name: 'Model', exact: true });
  for (const id of choice.models) {
    await model.selectOption(id);
    await expect(dialog.getByRole('button', { name: 'Create', exact: true })).toBeEnabled();
  }
  await dialog.getByRole('button', { name: 'Create', exact: true }).click();
  expect(posted).toMatchObject({ primary: choice.provider.toLowerCase(), primary_model: choice.models.at(-1), budget: { agent_budget_usd: 5 } });
});

test('editing can disable and reenable budgeting while keeping the final summary', async ({ page }) => {
  const summary = { enabled: true, master: 'first' };
  let detail = { ...demoExperiment('puffin'), runner: { primary: { provider: 'claude', model: 'claude-sonnet-4-6' }, fallback: [] }, research: { budget: { agent_budget_usd: 5 } as { agent_budget_usd: number } | undefined, final_summary: summary } };
  await installFixture(page, [], [], demoWorkspace(), true, { experiments: { puffin: detail } });
  const posts: Record<string, unknown>[] = [];
  await page.route('**/api/experiments/puffin', async route => {
    if (route.request().method() === 'PATCH') {
      const body = route.request().postDataJSON();
      posts.push(body);
      detail = { ...detail, revision: `revision-${posts.length}`, research: { ...detail.research, budget: body.budget_enabled === false ? undefined : body.budget } };
    }
    await route.fulfill({ json: detail });
  });
  await page.goto('/#/experiments/puffin');
  await page.getByRole('button', { name: 'Edit experiment', exact: true }).click();
  const dialog = page.getByRole('dialog', { name: 'Edit experiment' });
  const toggle = dialog.getByRole('checkbox', { name: 'Set an inference budget', exact: true });
  await expect(toggle).toBeChecked();
  await dialog.getByText('Set an inference budget', { exact: true }).click();
  await expect(dialog.getByRole('spinbutton', { name: 'Budget per researcher (USD)', exact: true })).toHaveCount(0);
  await dialog.getByRole('button', { name: 'Save changes', exact: true }).click();
  await expect(dialog).not.toBeVisible();
  expect(posts[0]).toEqual({ revision: 'fixture-revision', budget_enabled: false });
  expect(detail.research.final_summary).toEqual(summary);
  await page.getByRole('button', { name: 'Edit experiment', exact: true }).click();
  await expect(toggle).not.toBeChecked();
  await dialog.getByText('Set an inference budget', { exact: true }).click();
  await dialog.getByRole('spinbutton', { name: 'Budget per researcher (USD)', exact: true }).fill('8');
  await dialog.getByRole('button', { name: 'Save changes', exact: true }).click();
  await expect(dialog).not.toBeVisible();
  expect(posts[1]).toEqual({ revision: 'revision-1', budget_enabled: true, budget: { agent_budget_usd: 8 } });
  expect(detail.research.final_summary).toEqual(summary);
});

const livePolicy = { enabled: true, provider: 'claude', model: 'claude-sonnet-5', interval: '45s', budget_usd: 2 };

test('the live summary narrates a running swarm with cited evidence and follows live updates', async ({ page }, testInfo) => {
  const run = demoRun();
  const record = run.live_summary!;
  await installFixture(page, [run]);
  await page.goto(`/#/swarms/${run.id}`);
  const card = page.getByRole('region', { name: 'Live summary' });
  await expect(card.getByText(record.latest!.headline, { exact: true })).toBeVisible();
  await expect(card.getByText('Converging', { exact: true })).toBeVisible();
  await expect(card.getByTestId('live-summary-freshness')).toHaveText(/^1 newer event, next update (in about \d+s|shortly)$/);
  const stage = await page.getByRole('group', { name: /^Step 4 of 6/ }).boundingBox();
  const placed = await card.boundingBox();
  const metrics = await page.getByText('Elapsed', { exact: true }).first().boundingBox();
  expect(stage!.y).toBeLessThan(placed!.y);
  expect(placed!.y + placed!.height).toBeLessThanOrEqual(metrics!.y);

  await expect(card.getByRole('heading', { name: 'What changed', exact: true })).toBeVisible();
  await expect(card.getByRole('list', { name: 'Needs attention' }).getByText('quiet-cosmos stopped with an error and has not recovered.')).toBeVisible();
  const researcher = card.getByRole('listitem').filter({ hasText: 'Cross-checking the rollback path' });
  await expect(researcher.getByText('Working', { exact: true })).toBeVisible();
  await expect(card.getByRole('listitem').filter({ hasText: 'Its last turn failed' }).getByText('(from recent activity)')).toBeVisible();
  const finding = card.getByRole('listitem').filter({ hasText: 'The rollback runbook still points at a retired service.' });
  await expect(finding.getByText('Claimed', { exact: true })).toBeVisible();
  await expect(finding.getByText('From quiet-cosmos, warm-orbit', { exact: true })).toBeVisible();
  await finding.getByRole('button', { name: /^Evidence: Board post · warm-orbit · AGREE/ }).hover();
  await expect(page.getByRole('tooltip')).toContainText('Confirmed the retired service name in the rollback path.');
  await page.mouse.move(0, 0);
  await expect(page.getByRole('tooltip')).toHaveCount(0);
  await expect(card.getByText(/^Watch for: Whether a second researcher independently confirms the rollback gap\.$/)).toBeVisible();
  await expect(card.getByText(/^claude-sonnet-5 · updated just now · evidence to \d\d:\d\d:\d\d UTC · \$0\.071 of \$2\.00 · 3 updates$/)).toBeVisible();
  await page.screenshot({ path: testInfo.outputPath('live-summary.png'), fullPage: true });

  await card.getByRole('button', { name: 'Earlier updates', exact: true }).click();
  const earlier = card.getByRole('list', { name: 'Earlier updates' });
  await expect(earlier.getByRole('listitem')).toHaveCount(2);
  await expect(earlier.getByText('Twenty researchers started on their Beams.', { exact: true })).toBeVisible();

  const updating: Run = { ...run, live_summary: { ...record, updating: true, updated: new Date().toISOString() } };
  await emit(page, [updating]);
  await expect(card.getByTestId('live-summary-freshness')).toHaveText('Updating now');
  await expect(card.getByRole('button', { name: 'Updating…', exact: true })).toBeDisabled();
  const generated = new Date().toISOString();
  const next: LiveSummary = { ...record, updates: 4, updated: generated, latest: { ...record.latest!, sequence: 4, generated, status: 'verifying', headline: 'The verifier is checking the rollback claim from two researchers.' } };
  await emit(page, [{ ...run, live_summary: next }]);
  await expect(card.getByText('The verifier is checking the rollback claim from two researchers.', { exact: true })).toBeVisible();
  await expect(card.getByText('Verifying', { exact: true })).toBeVisible();
  await expect(card.getByTestId('live-summary-freshness')).toHaveText('Up to date');
  await expect(earlier.getByRole('listitem')).toHaveCount(3);

  await page.setViewportSize({ width: 390, height: 844 });
  await expect(card).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  await page.screenshot({ path: testInfo.outputPath('live-summary-mobile.png'), fullPage: true });
});

test('refresh asks the supervisor for an update and shows why the server refused', async ({ page }) => {
  const run = demoRun();
  const record = run.live_summary!;
  await installFixture(page, [run]);
  await page.goto(`/#/swarms/${run.id}`);
  const card = page.getByRole('region', { name: 'Live summary' });
  const posted = page.waitForRequest(r => r.url().endsWith(`/api/runs/${run.id}/live-summary/refresh`) && r.method() === 'POST');
  await card.getByRole('button', { name: 'Refresh now', exact: true }).click();
  expect((await posted).headers()['content-type']).toBe('application/json');
  await expect(card.getByRole('button', { name: 'Update requested', exact: true })).toBeDisabled();
  await emit(page, [{ ...run, live_summary: { ...record, updating: true, updated: new Date().toISOString() } }]);
  await expect(card.getByRole('button', { name: 'Updating…', exact: true })).toBeDisabled();
  await emit(page, [{ ...run, live_summary: { ...record, updated: new Date(Date.now() + 1000).toISOString() } }]);
  await expect(card.getByRole('button', { name: 'Refresh now', exact: true })).toBeEnabled();
  await page.route(`**/api/runs/${run.id}/live-summary/refresh`, route => route.fulfill({ status: 409, contentType: 'text/plain', body: 'Live summaries are not running for this swarm.\n' }));
  await card.getByRole('button', { name: 'Refresh now', exact: true }).click();
  await expect(card.getByRole('alert')).toHaveText('Live summaries are not running for this swarm.');
});

test('the live summary card explains waiting, unavailable, failing, paused and opted-out states', async ({ page }, testInfo) => {
  const run = demoRun();
  const record = run.live_summary!;
  const before: Run = { ...run, live_summary: undefined, stage: { key: 'setting_up', label: 'Setting up', step: 3, steps: 6 } };
  await installFixture(page, [before]);
  await page.goto(`/#/swarms/${run.id}`);
  const card = page.getByRole('region', { name: 'Live summary' });
  await expect(card.getByText('Live summaries start when research begins.', { exact: true })).toBeVisible();
  await emit(page, [{ ...run, live_summary: undefined }]);
  await expect(card.getByText('Waiting for the first update.', { exact: true })).toBeVisible();

  const starting: LiveSummary = { ...record, status: 'starting', updates: 0, latest: undefined, usage: undefined };
  await emit(page, [{ ...run, live_summary: starting }]);
  await expect(card.getByText('Starting', { exact: true })).toBeVisible();
  await expect(card.getByText('Waiting for the first update. Updates follow about every 45 seconds while there is news.', { exact: true })).toBeVisible();
  await expect(card.getByText(/\$0\.000/)).toHaveCount(0);
  await expect(card.getByText(/^claude-sonnet-5 · \$2\.00 cap, nothing spent yet · 0 updates$/)).toBeVisible();

  await emit(page, [{ ...run, live_summary: { ...starting, status: 'unavailable', detail: 'no inference endpoint: ANTHROPIC_BASE_URL is not set in this process' } }]);
  await expect(card.getByText('Live summaries are unavailable for this swarm', { exact: true })).toBeVisible();
  await expect(card.getByText(/ANTHROPIC_BASE_URL is not set/)).toBeVisible();
  await expect(card.getByRole('button', { name: 'Refresh now' })).toHaveCount(0);

  await emit(page, [{ ...run, live_summary: { ...record, status: 'error', failures: 2, detail: 'The model returned HTTP 529.', retry_at: new Date(Date.now() + 120000).toISOString() } }]);
  await expect(card.getByText('The last update failed', { exact: true })).toBeVisible();
  await expect(card.getByText('The model returned HTTP 529. Showing the update from just now.')).toBeVisible();
  await expect(card.getByTestId('live-summary-freshness')).toHaveText(/^Retrying in (2 minutes|a minute|1 minute)$/);
  await expect(card.getByText(record.latest!.headline, { exact: true })).toBeVisible();
  await page.screenshot({ path: testInfo.outputPath('live-summary-error.png'), fullPage: true });

  await emit(page, [{ ...run, live_summary: { ...record, status: 'paused', detail: "Paused at this run's $2.00 live summary cap." } }]);
  await expect(card.getByText('Paused', { exact: true })).toBeVisible();
  await expect(card.getByText("Paused at this run's $2.00 live summary cap.")).toBeVisible();
  await expect(card.getByRole('button', { name: 'Refresh now' })).toHaveCount(0);

  await emit(page, [{ ...run, live_summary: { ...record, priced: false, usage: { ...record.usage!, cost_usd: undefined, costed_attempts: 0, cost_reported: false } } }]);
  await expect(card.getByText(/· 16,500 tokens, cost not estimated ·/)).toBeVisible();

  await emit(page, [{ ...run, live_summary: undefined, experiment: { ...run.experiment, live_summary: { ...livePolicy, enabled: false } } }]);
  await expect(page.getByText('Live summaries are off for this experiment.', { exact: true })).toBeVisible();
  await expect(card).toHaveCount(0);
});

test('a finished swarm keeps its last live summary collapsed and points to the final summary', async ({ page }) => {
  const finished = { ...demoRun(), state: 'finished', ended: new Date().toISOString(), outcome: demoOutcome('finished') };
  const record = finished.live_summary!;
  finished.live_summary = { ...record, status: 'final', latest: { ...record.latest!, mode: 'closing', status: 'ended', headline: 'Research ended at the deadline with the rollback gap still unconfirmed.' } };
  await installFixture(page, [], [finished]);
  await page.goto(`/#/swarms/${finished.id}`);
  const last = page.getByRole('group', { name: 'Last live summary' });
  await expect(last).toBeVisible();
  await expect(page.getByRole('region', { name: 'Live summary' })).toHaveCount(0);
  await expect(last.getByText('Research ended at the deadline with the rollback gap still unconfirmed.', { exact: true })).toBeHidden();
  await last.getByText('Last live summary', { exact: true }).click();
  await expect(last.getByText('Research ended at the deadline with the rollback gap still unconfirmed.', { exact: true })).toBeVisible();
  await expect(last.getByText('· written as research ended', { exact: true })).toBeVisible();
  await expect(last.getByRole('button', { name: 'Refresh now' })).toHaveCount(0);
  await last.getByRole('button', { name: 'Final summary', exact: true }).click();
  await expect(page.getByRole('tab', { name: 'Final summary', exact: true })).toHaveAttribute('aria-selected', 'true');
});

test('swarm tiles and the experiment page show what each running swarm is doing', async ({ page }, testInfo) => {
  const run = demoRun();
  const headline = run.live_summary!.latest!.headline;
  const detail = { ...demoExperiment(), research: { ...demoExperiment().research, live_summary: livePolicy } };
  await installFixture(page, [run], [], demoWorkspace(), true, { experiments: { 'deployment-readiness': detail } });
  await page.goto('/#/swarms');
  const line = page.getByRole('article', { name: 'Swarm of deployment-readiness' }).getByTestId('live-summary-line');
  await expect(line).toContainText(headline);
  await expect(line).toContainText('Live summary, just now');
  await page.screenshot({ path: testInfo.outputPath('live-summary-tile.png'), fullPage: true });

  await page.goto('/#/experiments/deployment-readiness');
  await expect(page.getByRole('heading', { name: 'Live now', exact: true })).toBeVisible();
  const swarm = page.getByRole('article', { name: `Swarm ${run.id}` });
  await expect(swarm.getByRole('link', { name: run.id })).toHaveAttribute('href', `#/swarms/${run.id}`);
  await expect(swarm.getByText(/^Researching · launched 5 minutes ago$/)).toBeVisible();
  await expect(swarm.getByTestId('live-summary-line')).toContainText(headline);
  await expect(page.getByText('claude-sonnet-5, every 45s while there is news', { exact: true })).toBeVisible();
  await page.screenshot({ path: testInfo.outputPath('live-summary-experiment.png'), fullPage: true });
  await emit(page, [{ ...run, live_summary: undefined }]);
  await expect(swarm.getByTestId('live-summary-line')).toHaveText('Waiting for the first live update.');
});

test('editing an experiment turns live summaries off and back on', async ({ page }, testInfo) => {
  let detail = { ...demoExperiment('puffin'), research: { ...demoExperiment('puffin').research, live_summary: livePolicy } };
  await installFixture(page, [], [], demoWorkspace(), true, { experiments: { puffin: detail } });
  const posts: Record<string, unknown>[] = [];
  await page.route('**/api/experiments/puffin', async route => {
    if (route.request().method() === 'PATCH') {
      const body = route.request().postDataJSON();
      posts.push(body);
      detail = { ...detail, revision: `revision-${posts.length}`, research: { ...detail.research, live_summary: { ...livePolicy, enabled: body.live_summary } } };
    }
    await route.fulfill({ json: detail });
  });
  await page.goto('/#/experiments/puffin');
  await expect(page.getByText('claude-sonnet-5, every 45s while there is news', { exact: true })).toBeVisible();
  await page.getByRole('button', { name: 'Edit experiment', exact: true }).click();
  const dialog = page.getByRole('dialog', { name: 'Edit experiment' });
  const box = dialog.getByRole('checkbox', { name: 'Live summary while running', exact: true });
  await expect(box).toBeChecked();
  await expect(dialog.getByText('The controller asks claude-sonnet-5 to describe what the swarm is doing, about every 45s while there is news, up to $2.00 per swarm. This spend is additional to the research allowance.', { exact: true })).toBeVisible();
  await dialog.getByText('Live summary while running', { exact: true }).click();
  await expect(box).not.toBeChecked();
  await dialog.getByText('Live summary while running', { exact: true }).scrollIntoViewIfNeeded();
  await page.screenshot({ path: testInfo.outputPath('live-summary-edit.png'), animations: 'disabled' });
  await dialog.getByRole('button', { name: 'Save changes', exact: true }).click();
  await expect(dialog).not.toBeVisible();
  expect(posts[0]).toEqual({ revision: 'fixture-revision', live_summary: false });
  await expect(page.getByText('claude-sonnet-5, every 45s while there is news', { exact: true })).toHaveCount(0);
  await page.getByRole('button', { name: 'Edit experiment', exact: true }).click();
  await expect(box).not.toBeChecked();
  await dialog.getByText('Live summary while running', { exact: true }).click();
  await dialog.getByRole('button', { name: 'Save changes', exact: true }).click();
  await expect(dialog).not.toBeVisible();
  expect(posts[1]).toEqual({ revision: 'revision-1', live_summary: true });
});

test('live summary spend is listed separately and stays out of the research meter', async ({ page }) => {
  const run = demoRun();
  run.agents = 2;
  run.experiment = { ...run.experiment, budget: { agent_budget_usd: 5 }, live_summary: livePolicy };
  run.budget = { limit_usd: 10, estimated_usd: 4.5, live_summary_estimated_usd: 0.5, reserved_usd: 0, uncertain_usd: 0, remaining_usd: 6, requests: 9, denied: 0, observed_beams: 2, total_beams: 2 };
  await installFixture(page, [run]);
  await page.goto(`/#/swarms/${run.id}`);
  const overview = page.getByRole('region', { name: 'Inference budget' });
  await expect(overview.getByText('Live summary spend', { exact: true })).toBeVisible();
  await expect(overview.getByText('$0.50', { exact: true })).toBeVisible();
  await expect(overview.getByRole('meter')).toHaveAttribute('aria-valuenow', '40');
  await expect(overview.getByText('Live summary spend is additional to the research allowance.', { exact: true })).toBeVisible();
});
