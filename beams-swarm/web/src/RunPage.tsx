import {
  ArrowLeftIcon, Box, ButtonSecondary, ButtonText, ComposedAlert, ComposedCard, DataTable, Flex, PlayIcon,
  H2, SortableHeader, Text, XIcon, type ColumnDef,
} from '@gravitational/design-system';
import { useCallback, useEffect, useMemo, useRef, useState, type KeyboardEvent } from 'react';
import { Link, useParams, useSearchParams } from 'react-router';
import styled, { useTheme } from 'styled-components';
import { FeatureBox, FeatureHeader, FeatureHeaderTitle } from 'teleport/components/Layout/Layout';
import { SlidingSidePanel } from 'teleport/components/SlidingSidePanel/SlidingSidePanel';
import { marginTransitionCss, resourceStatusPanelWidth } from 'shared/components/SlidingSidePanel/InfoGuide/const';
import { zIndexMap } from 'teleport/Navigation/zIndexMap';
import type { Observer } from './App';
import type { Agent, Artifact, Run } from './types';
import {
  activeRun, clock, costLabel, dateTime, duration, elapsed, experimentName, freshness, harnessLabel, providerLabel,
  latestActivity, needsAttention, newResult, number, readSeen, resultKey, usageLabel,
} from './model';
import { useRun } from './useObserver';
import { CleanupSchedule, EvidenceLink, EvidencePreview, Fields, LoadingRun, Metrics, Mono, NotFound, Notice, Pre, ResourceSearch, RunID, StageSteps, State, TableSurface, Tabs, OutcomeTag, usePageTitle } from './ui';
import { BudgetDetail, ResearcherDetail, SummaryBeamBadge, UsageDetail } from './ResearcherDetail';
import { launchesPaused, RunControls } from './Controls';
import { BudgetCell, BudgetOverview } from './Budget';
import { ActivityExplorer, collectTrace } from './ActivityExplorer';
import { Board } from './Board';
import { goalProgress, researcherSummary, timeLeft } from './Runs';
import { LiveSummaryCard } from './LiveSummary';
import { useNow } from './useNow';
export function RunPage({ observer, onStart }: { observer: Observer; onStart: (experiment: string) => void }) {
  const { id = '' } = useParams();
  const { run, error, acceptSaved } = useRun(id, observer.live, observer.loaded);
  if (error === 'Not found.') return <NotFound title="Swarm not found" to="/swarms" label="View swarms">There is no swarm with the ID <Mono>{id}</Mono> on this controller.</NotFound>;
  if (error) return <FeatureBox className="feature-box" unsetHeight><ButtonText asChild my={4}><Link to="/swarms">Back to swarms</Link></ButtonText><Notice kind="danger">{error}</Notice></FeatureBox>;
  if (!run) return <LoadingRun />;
  const definition = observer.workspace.experiments.find(d => d.id === run.experiment_id);
  const rerunDisabled = definition?.error || (launchesPaused(observer) ? 'New swarms are paused on this controller.' : undefined);
  return <RunDetail key={run.id} run={run} definition={definition?.name} rerunDisabled={rerunDisabled} onStart={onStart} onReviewed={updated => { acceptSaved(updated); void observer.refreshHistory(); }} />;
}
function finishedIn(run: Run) {
  const ms = Date.parse(run.ended ?? '') - Date.parse(run.started ?? '');
  return Number.isFinite(ms) ? duration(ms) : run.elapsed || 'Not recorded';
}
const finalStates: Record<string, string> = { verified: 'Passed a check', finished: 'Finished', error: 'Error', idle: 'Did not run', running: 'Interrupted', hold: 'Interrupted' };
// Small parts so a clock tick re-renders only these figures, not the page.
function Elapsed({ run }: { run: Run }) { return <Mono>{elapsed(run, useNow())}</Mono>; }
function TimeLeft({ run }: { run: Run }) { return <>{timeLeft(run, useNow())}</>; }

function RunDetail({ run, definition, rerunDisabled, onStart, onReviewed }: { run: Run; definition?: string; rerunDisabled?: string; onStart: (experiment: string) => void; onReviewed: (run: Run) => void }) {
  usePageTitle(experimentName(run));
  const [params] = useSearchParams();
  const [tab, setTab] = useState(() => params.get('researcher') ? 1 : 0);
  const [seen, setSeen] = useState(readSeen);
  const [preview, setPreview] = useState<Artifact>();
  const agents = run.researchers ?? [];
  const events = collectTrace(run).length;
  const inspectorOpen = tab === 1 && agents.some(agent => agent.alias === params.get('researcher'));
  const workers = agents.flatMap(a => a.subagents ?? []);
  const markViewed = (agent: Agent) => {
    if (!agent.result_sequence) return;
    const next = { ...seen, [resultKey(run, agent)]: agent.result_sequence }; setSeen(next);
    try { sessionStorage.setItem('beam-observer-seen', JSON.stringify(next)); } catch { /* Viewing remains available. */ }
  };
  const outcome = run.outcome;
  const open = !run.ended;
  return <PageWithInspector $open={inspectorOpen}><FeatureBox className="feature-box" unsetHeight>
    <FeatureHeader className="feature-header" justifyContent="space-between" gap={3}>
      <Flex alignItems="center" gap={3} minW={0}>
        <ButtonText asChild size="sm" px={0}><Link to="/swarms" aria-label="Back to swarms"><ArrowLeftIcon boxSize={5} /></Link></ButtonText>
        <FeatureHeaderTitle style={{ overflow: 'hidden', textOverflow: 'ellipsis' }}>{experimentName(run)}</FeatureHeaderTitle>
        <OutcomeTag outcome={outcome} />
      </Flex>
      <Flex gap={2} flexShrink={0}>
        <RunControls run={run} onReviewed={onReviewed} />
        {run.ended && definition && <Box as="span" title={rerunDisabled} display="inline-flex">
          <ButtonSecondary size="sm" disabled={Boolean(rerunDisabled)} onClick={() => onStart(definition)}><PlayIcon boxSize={4} />Rerun experiment</ButtonSecondary>
        </Box>}
      </Flex>
    </FeatureHeader>
    <Text textStyle="xs" color="text.muted" mb={3}>
      Swarm <RunID>{run.id}</RunID> · Launched {dateTime(run.started)}{run.launched_by ? ` by ${run.launched_by}` : ''}{run.ended ? ` · Ended ${dateTime(run.ended)}` : ''}
      {definition && <> · <Link to={`/experiments/${encodeURIComponent(definition)}`}>View experiment</Link></>}
    </Text>
    {outcome && <ComposedAlert kind={outcome.tone} mb={4} title={outcome.label} description={<>
      <Text as="span" display="block">{outcome.detail}</Text>
      {outcome.next && <Text as="span" display="block" mt={1} fontWeight="bold">{outcome.next}</Text>}
      <CleanupSchedule cleanup={outcome.cleanup} />
      {run.failure && <Pre style={{ marginTop: 8 }}>{run.failure}</Pre>}
    </>} />}
    {open && run.stage && <Box mb={4} maxW="640px"><StageSteps stage={run.stage} held={run.state === 'hold'} /></Box>}
    <LiveSummaryCard run={run} onFinalSummary={() => setTab(5)} />
    <Metrics items={[
      { label: open ? 'Elapsed' : 'Duration', value: open ? <Elapsed run={run} /> : finishedIn(run), note: run.limit ? `Deadline: ${run.limit}` : undefined },
      open ? { label: 'Deadline', value: <TimeLeft run={run} /> } : { label: 'Local workers', value: `${workers.length} recorded` },
      { label: 'Researchers', value: researcherSummary(run), note: 'Researchers on Beams' },
      { label: 'Goal', value: goalProgress(run), note: run.verifier?.review_required ? 'This experiment is judged by human review' : undefined },
      { label: 'Reported usage', value: `${usageLabel(run.usage)} · ${costLabel(run.usage)}`, note: 'Reported tokens and cost. Partial or unavailable accounting stays labelled.' },
    ]} />
    <BudgetOverview budget={run.budget} policy={run.experiment?.budget} summary={run.experiment?.final_summary} live={run.experiment?.live_summary?.enabled} researchers={run.agents} />
    {(run.blockers ?? []).map((blocker, i) => <Notice key={blocker.id || i}>{blocker.researcher || 'Whole swarm'}: {blocker.blocker} {blocker.note}</Notice>)}
    <ViewTabs>
      <Tabs id="run" active={tab} onChange={setTab} values={[`Events (${events})`, `Researchers (${agents.length})`, 'Board', `Evidence (${run.artifacts?.length ?? 0})`, 'Details', 'Final summary']} />
    </ViewTabs>
    <Box id="run-panel" role="tabpanel" aria-labelledby={`run-tab-${tab}`}>
      {/* Keep inactive sections mounted so live snapshots and tab changes preserve
          scroll, selection, expanded worker results, and filter state. */}
      <Box hidden={tab !== 0}><ActivityExplorer run={run} /></Box>
      <Box hidden={tab !== 1}><ResearcherWorkspace run={run} seen={seen} active={tab === 1} markViewed={markViewed} /></Box>
      <Box hidden={tab !== 2}><Board run={run} /></Box>
      <Box hidden={tab !== 3}><ComposedCard title="Evidence files">
        <Text color="text.muted" textStyle="sm" mb={4}>Reports, published artifacts, and local worker results retained for this swarm.</Text>
        {(run.artifacts ?? []).map(file => <EvidenceLink key={file.name} run={run} file={file} onPreview={setPreview} />)}
        {!run.artifacts?.length && <Text color="text.muted">No evidence files have been published yet.</Text>}
        {!!run.deliveries?.length && <Box as="details" mt={5}><Text as="summary" cursor="pointer" fontWeight="bold">Artifact delivery</Text><Text color="text.muted" textStyle="xs" mt={3}>These statuses describe transport. Copied bytes do not establish that a researcher used them.</Text>
          {run.deliveries.slice(-20).map((delivery, i) => <Flex key={`${delivery.sha256}:${delivery.to}:${i}`} gap={3} flexWrap="wrap" py={2}><Text>{delivery.from} → {delivery.to || 'peers'}</Text><State value={delivery.status} /><Mono title={delivery.sha256}>{delivery.sha256?.slice(0, 12)}</Mono></Flex>)}
        </Box>}
      </ComposedCard></Box>
      <Box hidden={tab !== 4}><RunDetails run={run} /></Box>
      <Box hidden={tab !== 5}><ComposedCard title="Final experiment summary">
        {run.summary ? <>
          <Fields items={[["Master Beam", run.summary.master], ["Status", run.summary.status]]} />
          <BudgetOverview budget={run.summary.budget} />
          {run.summary.error && <Notice>{run.summary.error}</Notice>}
          <Pre>{run.summary.report || 'The master Beam summarizes the collected results after research stops.'}</Pre>
        </> : <Text color="text.muted">{run.experiment?.final_summary?.enabled ? 'The master Beam will summarize the collected results after research stops.' : 'No final summary was configured for this swarm.'}</Text>}
      </ComposedCard></Box>
    </Box>
    {preview && <EvidencePreview run={run} file={preview} onClose={() => setPreview(undefined)} />}
  </FeatureBox></PageWithInspector>;
}
type ResearcherTableMeta = {
  run: Run; seen: Record<string, string>; now: number; selectedAlias?: string;
  choose: (agent: Agent) => void; onKeyDown: (event: KeyboardEvent<HTMLButtonElement>) => void;
};
function ResearcherWorkspace({ run, seen, active, markViewed }: { run: Run; seen: Record<string, string>; active: boolean; markViewed: (agent: Agent) => void }) {
  // The time only marks researchers stale after 15 s; every 5 s is enough.
  const now = useNow(5_000);
  const [params, setParams] = useSearchParams();
  const [attention, setAttention] = useState(false);
  const [search, setSearch] = useState('');
  const [lastAlias, setLastAlias] = useState(params.get('researcher'));
  const tableRef = useRef<HTMLDivElement>(null);
  const theme = useTheme();
  const agents = run.researchers ?? [];
  const requested = agents.find(a => a.alias === params.get('researcher'));
  const selected = requested ?? agents.find(a => a.alias === lastAlias) ?? agents[0];
  const inspectorOpen = active && Boolean(requested);
  const visible = agents.filter(a => (!attention || !activeRun(run) || needsAttention(run, a, seen, now)) && `${a.alias} ${a.provider ?? ''} ${harnessLabel(a.provider)} ${a.model ?? ''}`.toLowerCase().includes(search.toLowerCase()));
  const choose = (agent: Agent) => {
    setLastAlias(agent.alias);
    setParams(previous => { const next = new URLSearchParams(previous); next.set('researcher', agent.alias); return next; }, { replace: true }); markViewed(agent);
  };
  const selectedAlias = selected?.alias;
  const closeInspector = useCallback(() => {
    setLastAlias(selectedAlias ?? null);
    setParams(previous => { const next = new URLSearchParams(previous); next.delete('researcher'); return next; }, { replace: true });
    Array.from(tableRef.current?.querySelectorAll<HTMLButtonElement>('button[data-researcher]') ?? []).find(button => button.dataset.researcher === selectedAlias)?.focus({ preventScroll: true });
  }, [selectedAlias, setParams]);
  useEffect(() => {
    if (!inspectorOpen) return;
    const dismiss = (event: globalThis.KeyboardEvent) => {
      if (event.key === 'Escape' && !event.defaultPrevented) { event.preventDefault(); closeInspector(); }
    };
    document.addEventListener('keydown', dismiss);
    return () => document.removeEventListener('keydown', dismiss);
  }, [inspectorOpen, closeInspector]);
  const onKeyDown = (event: KeyboardEvent<HTMLButtonElement>) => {
    if (!['ArrowDown', 'ArrowUp'].includes(event.key)) return;
    const buttons = Array.from(event.currentTarget.closest('table')?.querySelectorAll<HTMLButtonElement>('button[data-researcher]') ?? []);
    const index = buttons.indexOf(event.currentTarget);
    const next = buttons[index + (event.key === 'ArrowDown' ? 1 : -1)];
    if (next) { event.preventDefault(); next.focus({ preventScroll: true }); next.click(); }
  };
  const columns = useMemo<ColumnDef<Agent>[]>(() => [
    { accessorKey: 'alias', header: ({ header }) => <SortableHeader header={header}>Beam</SortableHeader>, cell: ({ row: { original: a }, table }) => {
      const { run, seen, selectedAlias, choose, onKeyDown } = table.options.meta as ResearcherTableMeta;
      return <Box>
        <Flex alignItems="center" gap={2} flexWrap="wrap"><ButtonText size="md" textTransform="none" fontWeight="bold" px={0} onClick={() => choose(a)} onKeyDown={onKeyDown} data-researcher={a.alias} aria-label={`Select researcher ${a.alias}`} aria-pressed={selectedAlias === a.alias}>{a.alias}</ButtonText><SummaryBeamBadge run={run} alias={a.alias} /></Flex>
        <Text textStyle="xs" color="text.muted" lineClamp={1} title={[harnessLabel(a.provider), a.model].filter(Boolean).join(' · ')}>{[harnessLabel(a.provider), a.model].filter(Boolean).join(' · ')}</Text>
        {newResult(run, a, seen) && <State value="observed" label="New result" />}
      </Box>;
    } },
    { id: 'execution', header: 'State', cell: ({ row: { original: a }, table }) => {
      const { run, now } = table.options.meta as ResearcherTableMeta;
      if (!activeRun(run)) return <Flex flexDirection="column" alignItems="flex-start" gap={1}><State value={a.state === 'verified' ? 'pass' : a.state === 'error' ? 'error' : 'finished'} label={finalStates[a.state] ?? a.state} /></Flex>;
      return <Flex flexDirection="column" alignItems="flex-start" gap={1}><State value={a.execution?.phase} />{['stale', 'unreachable'].includes(freshness(a, activeRun(run), now)) && <State value={freshness(a, activeRun(run), now)} />}{a.score?.startsWith('pass') && <State value="pass" label="Check passed" />}</Flex>;
    } },
    { id: 'activity', header: 'Latest activity', cell: ({ row }) => <Text textStyle="xs" lineClamp={2} overflowWrap="anywhere">{latestActivity(row.original)}</Text> },
    { id: 'usage', header: 'Reported usage', cell: ({ row }) => <Box><Mono>{usageLabel(row.original.usage)}</Mono><Text textStyle="xs" color="text.muted" mt={1}>{costLabel(row.original.usage)}</Text></Box> },
    { id: 'budget', header: 'Inference budget', cell: ({ row, table }) => <BudgetCell budget={row.original.budget} pending={Boolean((table.options.meta as ResearcherTableMeta).run.budget || (table.options.meta as ResearcherTableMeta).run.experiment?.budget)} /> },
  ], []);
  return <>
    <Box minW={0}>
      <ResourceSearch label="Filter researchers" placeholder="Search for researchers by Beam, harness, or model..." value={search} onChange={setSearch} />
      {activeRun(run) && <Tabs id="researchers" values={[`All researchers (${agents.length})`, `Needs attention (${agents.filter(a => needsAttention(run, a, seen, now)).length})`]} active={attention ? 1 : 0} onChange={index => setAttention(Boolean(index))} />}
      <ResearcherTable ref={tableRef} id="researchers-panel" role={activeRun(run) ? 'tabpanel' : undefined} aria-labelledby={activeRun(run) ? `researchers-tab-${attention ? 1 : 0}` : undefined}><DataTable data={visible} columns={columns} meta={{ run, seen, now, selectedAlias: requested?.alias, choose, onKeyDown } satisfies ResearcherTableMeta} emptyText={attention ? 'No researchers need attention' : 'No researchers found'} getRowId={a => a.alias} autoResetPageIndex={false} row={{ onClick: choose, getStyle: a => ({ cursor: 'pointer', backgroundColor: requested?.alias === a.alias ? theme.colors.interactive.tonal.primary[2] : undefined }) }} /></ResearcherTable>
      <Text textStyle="xs" color="text.muted" mt={3}>Select a Beam to inspect its report and local workers. Use ↑ and ↓ to move between researchers.</Text>
    </Box>
    <SlidingSidePanel as="aside" aria-label="Researcher detail" hidden={!inspectorOpen} aria-hidden={!inspectorOpen} inert={!inspectorOpen} isVisible={inspectorOpen} skipAnimation={false} slideFrom="right" panelWidth={resourceStatusPanelWidth} maxWidth="calc(100vw - var(--sidenav-width))" zIndex={zIndexMap.infoGuideSidePanel} overflow="auto">
      <Flex position="sticky" top={0} zIndex={1} bg="levels.surface" alignItems="center" justifyContent="space-between" px={3} py={2} borderBottom="1px solid" borderColor="interactive.tonal.neutral.2"><H2>Researcher detail</H2><ButtonText size="sm" onClick={closeInspector} aria-label="Close researcher detail"><XIcon boxSize={5} /></ButtonText></Flex>
      <Box p={3}><ResearcherDetail key={selected?.alias || 'empty'} run={run} agent={selected} now={now} seen={seen} onViewed={markViewed} /></Box>
    </SlidingSidePanel>
  </>;
}
const ViewTabs = styled.div`
  position: sticky;
  top: 0;
  z-index: 3;
  background: ${p => p.theme.colors.levels.sunken};
  padding: ${p => p.theme.space[2]}px 0 ${p => p.theme.space[1]}px;
  margin: 0 0 ${p => p.theme.space[3]}px;
  border-bottom: 1px solid ${p => p.theme.colors.interactive.tonal.neutral[2]};
`;
function RunDetails({ run }: { run: Run }) {
  const experiment = run.experiment ?? {};
  const verifier = run.verifier ?? {};
  const operatorEvents = (run.journal ?? []).filter(event => event.kind === 'operator');
  return <>
    <ComposedCard title="Experiment goal" mb={5}><Pre>{run.goal || 'No goal recorded.'}</Pre><Fields items={[
      ['Deadline', experiment.deadline || run.limit || 'Not recorded'], ['Turn timeout', experiment.turn_timeout || 'Not recorded'],
      ['Communication', experiment.communication || 'Not recorded'], ['Artifacts', experiment.artifacts || 'Not recorded'],
      ['Memory', [experiment.memory, experiment.memory_namespace].filter(Boolean).join(' / ') || 'Not recorded'],
      ['Provider', experiment.provider ? providerLabel(experiment.provider) : 'Not recorded'],
      ['Model', experiment.model || (experiment.provider ? 'Provider default' : 'Not recorded')],
      ['Fallback provider', experiment.fallback_provider ? providerLabel(experiment.fallback_provider) : 'None'],
      ['Fallback model', experiment.fallback_provider ? (experiment.fallback_model || 'Provider default') : 'None'],
      ['Version', experiment.version || 'Not recorded'], ['Seed', experiment.seed ?? 'Not recorded'],
      ['Local teams', experiment.subagents ? `${experiment.subagent_concurrent} concurrent / ${experiment.subagent_total} total / depth ${experiment.subagent_depth}` : 'Disabled'],
      ['In scope', experiment.allowed_domains?.join(', ') || 'Not recorded'], ['Out of scope', experiment.denied_domains?.join(', ') || 'Not recorded'],
      ['Context', experiment.context || 'Not recorded'],
    ]} /></ComposedCard>
    <ComposedCard title="Verification and findings" mb={5}>
      <Text mb={4}>{run.overview?.headline || 'No verification summary recorded.'}</Text>
      <Fields items={[
        ['Verifier', [verifier.scope, verifier.mode].filter(Boolean).join(' / ') || 'Not configured'],
        ['Goal reached', verifier.reached ? 'Yes' : 'No'],
        ['Confirmations', `${verifier.confirmations ?? 0} / ${verifier.needed || 1}`],
        ['Independent verification', verifier.require_independent ? 'Required' : 'Not required'],
        ['First confirmation', verifier.first_agent || 'None'], ['Review', verifier.review_required ? 'Required' : 'Not required'],
        ['Discoveries', number(run.overview?.discoveries)], ['Hypotheses', number(run.overview?.hypotheses)],
        ['Candidates', number(run.overview?.candidates)], ['Claims', number(run.overview?.claims)],
      ]} />
      {(run.overview?.findings ?? []).map(message => <Box key={message.id} borderTop="1px solid" borderColor="interactive.tonal.neutral.2" py={3}><Text fontWeight="bold" mb={1}>{message.kind} · {message.alias || message.from}</Text><Text whiteSpace="pre-wrap" overflowWrap="anywhere">{message.text}</Text></Box>)}
    </ComposedCard>
    <ComposedCard title="Swarm usage" mb={5}><UsageDetail usage={run.usage} /></ComposedCard>
    {run.budget && <ComposedCard title="Inference budget" mb={5}><BudgetDetail budget={run.budget} /></ComposedCard>}
    <ComposedCard title="Operator actions" mb={5}>
      <Text color="text.muted" textStyle="sm" mb={2}>Who launched and controlled this swarm from the dashboard, as recorded in its journal. Teleport operators appear under their Teleport user.</Text>
      {operatorEvents.map((event, i) => <Flex key={`${event.utc}:${i}`} gap={3} py={2} borderBottom="1px solid" borderColor="interactive.tonal.neutral.2" alignItems="baseline"><Mono>{dateTime(event.utc)}</Mono><Text textStyle="sm" overflowWrap="anywhere">{event.text}</Text></Flex>)}
      {!operatorEvents.length && <Text color="text.muted" textStyle="sm">No dashboard actions recorded. A swarm launched from the CLI records none.</Text>}
    </ComposedCard>
    <ComposedCard title="Supervisor timeline" mb={5}>
      {(run.journal ?? []).slice(-50).reverse().map((event, i) => <Box key={`${event.utc}:${event.kind}:${i}`} py={3} borderBottom="1px solid" borderColor="interactive.tonal.neutral.2"><Flex gap={3}><Mono>{clock(event.utc)}</Mono><Text fontWeight="bold">{event.kind}</Text></Flex><Text textStyle="sm" mt={1} overflowWrap="anywhere" whiteSpace="pre-wrap">{event.text}</Text></Box>)}
      {!run.journal?.length && <Text color="text.muted">No supervisor events yet.</Text>}
    </ComposedCard>
    {run.fingerprint && <ComposedCard title="Swarm fingerprints"><Fields items={Object.entries(run.fingerprint).map(([key, value]) => [key, <Mono>{value}</Mono>])} /></ComposedCard>}
  </>;
}
const PageWithInspector = styled.div<{ $open: boolean }>`
  min-width: 0;
  ${p => marginTransitionCss({ sidePanelOpened: p.$open, panelWidth: resourceStatusPanelWidth })}
  @media (max-width: ${p => p.theme.breakpoints.large}) { margin-right: 0; }
`;
const ResearcherTable = styled(TableSurface)`
  table { table-layout: fixed; min-width: 800px; }
  table th:nth-child(1) { width: 24%; }
  table th:nth-child(2) { width: 17%; }
  table th:nth-child(3) { width: 23%; }
  table th:nth-child(4) { width: 16%; }
  table th:nth-child(5) { width: 20%; }
`;
