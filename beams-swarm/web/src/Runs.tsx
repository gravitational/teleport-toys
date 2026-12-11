import { Box, Button, ButtonSecondary, ButtonText, DataTable, Flex, H2, PlayIcon, PlusIcon, SortableHeader, Text, type ColumnDef } from '@gravitational/design-system';
import { useMemo, useState, type ReactNode } from 'react';
import { Link, useNavigate } from 'react-router';
import { FeatureBox, FeatureHeader, FeatureHeaderTitle } from 'teleport/components/Layout/Layout';
import type { Observer } from './App';
import type { Agent, Controller, Definition, Launch, Run, RunSummary } from './types';
import { dateTime, duration, elapsed, experimentName, relative, remaining } from './model';
import { launchesPaused, RunControls } from './Controls';
import { controllerView } from './ControllerStatus';
import { BudgetCell, BudgetOverview } from './Budget';
import { CleanupSchedule, LoadingRows, Mono, NativeEmptyState, Notice, OutcomeTag, Pre, ResourceSearch, RunID, StageSteps, State, TableSurface, ToneTag, usePageTitle } from './ui';
import { LoadingTiles, ResourceGrid, ResourceTile, ResourceTileInner, TileFact } from './Tiles';
import { LiveSummaryLine } from './LiveSummary';

export function researcherCounts(agents: Agent[]) {
  const count = (states: string[]) => agents.filter(a => states.includes(a.state)).length;
  return { total: agents.length, working: count(['running', 'hold']), passed: count(['verified']), finished: count(['finished']), failed: count(['error']) };
}
export function researcherSummary(run: Run) {
  const c = researcherCounts(run.researchers ?? []);
  if (!c.total) return run.agents ? `${run.agents} planned` : 'None assigned yet';
  return [c.working && `${c.working} working`, c.passed && `${c.passed} passed`, c.finished && `${c.finished} finished`, c.failed && `${c.failed} failed`].filter(Boolean).join(' · ') || `${c.total} waiting`;
}
export function goalProgress(run: Run) {
  const v = run.verifier ?? {};
  if (v.reached) return 'Goal reached';
  if (!v.configured) return v.review_required ? 'Judged by human review' : 'No automatic check';
  return `${v.confirmations ?? 0} of ${v.needed || 1} confirmations`;
}
export function timeLeft(run: Run, now: number) {
  const left = remaining(run, now);
  if (left === undefined) return 'No deadline';
  return left <= 0 ? 'Deadline reached' : `${duration(left)} left`;
}
export function Fact({ label, value }: { label: string; value: ReactNode }) {
  return <Box minW={0}><Text as="dt" textStyle="xs" color="text.muted">{label}</Text><Text as="dd" m={0} textStyle="sm" fontWeight="bold" overflowWrap="anywhere">{value}</Text></Box>;
}

export function StartPage({ observer, onCreate }: { observer: Observer; onCreate: (mode?: 'standard' | 'yaml') => void }) {
  usePageTitle('Start a swarm');
  return <FeatureBox className="feature-box" unsetHeight>
    <FeatureHeader className="feature-header" justifyContent="space-between">
      <FeatureHeaderTitle>Start a swarm</FeatureHeaderTitle>
    </FeatureHeader>
    <Text textStyle="sm" color="text.slightlyMuted" mb={3}>Create an experiment or launch one you already have. The controller Beam hosts this dashboard. Running swarms are listed under Swarms.</Text>
    {!observer.workspaceLoaded ? <LoadingTiles label="Loading start options" count={1} /> : <StartSwarmEmpty observer={observer} onCreate={onCreate} />}
  </FeatureBox>;
}

export function RunsPage({ observer, now, onCreate, onLaunch }: { observer: Observer; now: number; onCreate: (mode?: 'standard' | 'yaml') => void; onLaunch: (experiment?: string) => void }) {
  usePageTitle('Swarms');
  const liveIDs = new Set(observer.live.map(r => r.id));
  const history = observer.history.filter(r => !liveIDs.has(r.id));
  const cleaning = history.filter(r => r.outcome?.key === 'cleaning_up');
  const past = history.filter(r => r.outcome?.key !== 'cleaning_up');
  const idle = observer.loaded && observer.historyLoaded && !observer.live.length && !observer.launches.length && !observer.history.length;
  return <FeatureBox className="feature-box" unsetHeight>
    <FeatureHeader className="feature-header" justifyContent="space-between">
      <FeatureHeaderTitle>Swarms</FeatureHeaderTitle>
      <ButtonSecondary asChild size="sm"><Link to="/experiments">View experiments</Link></ButtonSecondary>
    </FeatureHeader>
    <Text textStyle="sm" color="text.slightlyMuted" mb={3}>Running swarms grouped under the experiment that launched them. Finished swarms keep their outcome, board, evidence and audit journal under History. The controller Beam that hosts this dashboard is listed separately; it is not a swarm.</Text>
    {observer.workspace.controller && <ControllerHost controller={observer.workspace.controller} now={now} />}
    {idle
      ? <StartSwarmEmpty observer={observer} onCreate={onCreate} />
      : <>
        <H2 mb={3}>Active swarms</H2>
        <ActiveSection observer={observer} now={now} onLaunch={onLaunch} cleaning={cleaning} />
        <H2 mt={6} mb={3}>History</H2>
        {!observer.historyLoaded ? <LoadingRows label="Loading swarm history" count={5} /> : <HistorySection runs={past} experiments={observer.workspace.experiments} />}
      </>}
  </FeatureBox>;
}

function StartSwarmEmpty({ observer, onCreate }: { observer: Observer; onCreate: (mode?: 'standard' | 'yaml') => void }) {
  const hasExperiments = observer.workspace.experiments.length > 0;
  return <NativeEmptyState
    title="Start a swarm"
    icon={<Box width="112px" height="92px" display="grid" placeItems="center" bg="interactive.tonal.primary.0" border="2px solid" borderColor="interactive.tonal.primary.2" borderRadius="lg"><PlayIcon boxSize={12} /></Box>}
    primary={hasExperiments ? {
      title: 'Launch an experiment',
      text: 'A swarm is one attempt at a saved experiment. Open Experiments and launch the definition you want to run.',
      action: <Button asChild width="100%"><Link to="/experiments">View experiments</Link></Button>,
    } : {
      title: 'Create an experiment',
      text: 'Create the goal, researchers, provider, deadline and how the result is judged, then launch it as a swarm.',
      action: <Button width="100%" onClick={() => onCreate('standard')}><PlusIcon boxSize={4} />Create Experiment</Button>,
    }}
    secondary={hasExperiments ? {
      title: 'Create an experiment',
      text: 'Define a new goal and how it is judged, then launch it from Experiments.',
      action: <ButtonSecondary width="100%" onClick={() => onCreate('standard')}>New Experiment</ButtonSecondary>,
    } : {
      title: 'Define in YAML',
      text: 'Use the complete experiment YAML format when you need advanced configuration.',
      action: <ButtonSecondary width="100%" onClick={() => onCreate('yaml')}>Use YAML</ButtonSecondary>,
    }}
  />;
}

function experimentKey(id?: string) {
  return id && id !== '-' ? id : 'Unknown experiment';
}
function findDefinition(experiments: Definition[], id: string) {
  return experiments.find(d => !d.error && (d.id === id || d.name === id));
}
type SwarmGroup = { key: string; definition?: Definition; launches: Launch[]; live: Run[]; cleaning: RunSummary[] };
function takeGroup(map: Map<string, SwarmGroup>, key: string | undefined, experiments: Definition[]) {
  const id = experimentKey(key);
  const group = map.get(id) ?? { key: id, definition: findDefinition(experiments, id), launches: [], live: [], cleaning: [] };
  if (!group.definition) group.definition = findDefinition(experiments, id);
  map.set(id, group);
  return group;
}

function ActiveSection({ observer, now, onLaunch, cleaning }: { observer: Observer; now: number; onLaunch: (experiment?: string) => void; cleaning: RunSummary[] }) {
  const [dismissed, setDismissed] = useState(readDismissed);
  const dismiss = (id: string) => {
    const next = [...dismissed, id]; setDismissed(next);
    try { sessionStorage.setItem('swarm-dismissed-launches', JSON.stringify(next)); } catch { /* Dismissal is a convenience. */ }
  };
  // A launch with a run id is represented by the swarm itself.
  const launches = observer.launches.filter(l => !l.run_id && (l.state === 'starting' || !dismissed.includes(l.id)));
  if (!observer.loaded) return <LoadingTiles label="Loading active swarms" count={3} />;
  if (!observer.live.length && !launches.length && !observer.historyLoaded) {
    return <LoadingTiles label="Loading active swarms" count={3} />;
  }
  const groups = (() => {
    const map = new Map<string, SwarmGroup>();
    for (const launch of launches) takeGroup(map, launch.experiment, observer.workspace.experiments).launches.push(launch);
    for (const run of observer.live) takeGroup(map, run.experiment_id, observer.workspace.experiments).live.push(run);
    for (const run of cleaning) takeGroup(map, run.experiment_id, observer.workspace.experiments).cleaning.push(run);
    return [...map.values()].sort((a, b) => a.key.localeCompare(b.key));
  })();
  return <>
    {groups.map(group => <ExperimentSwarmGroup key={group.key} group={group} observer={observer} now={now} onLaunch={onLaunch} onDismiss={dismiss} />)}
    {!groups.length && <Flex justifyContent="space-between" alignItems="center" gap={4} flexWrap="wrap">
      <Box><Text fontWeight="bold">No active swarms</Text><Text textStyle="sm" color="text.slightlyMuted">Launch an experiment from Experiments to put researchers to work, each on its own Beam.</Text></Box>
      <ButtonSecondary asChild size="sm"><Link to="/experiments">View experiments</Link></ButtonSecondary>
    </Flex>}
  </>;
}

function ExperimentSwarmGroup({ group, observer, now, onLaunch, onDismiss }: { group: SwarmGroup; observer: Observer; now: number; onLaunch: (experiment?: string) => void; onDismiss: (id: string) => void }) {
  const starting = group.launches.filter(l => l.state === 'starting').length;
  const status = [
    group.live.length && (group.live.length === 1 ? '1 running' : `${group.live.length} running`),
    starting && (starting === 1 ? '1 launching' : `${starting} launching`),
    group.cleaning.length && (group.cleaning.length === 1 ? '1 cleaning up' : `${group.cleaning.length} cleaning up`),
  ].filter(Boolean).join(' · ');
  const def = group.definition;
  return <Box as="section" aria-label={`Experiment ${group.key}`} mb={5}>
    <Flex justifyContent="space-between" alignItems="flex-start" gap={3} mb={3} flexWrap="wrap">
      <Box minW={0}>
        {def
          ? <ButtonText asChild px={0} textTransform="none" fontWeight="bold"><Link to={`/experiments/${encodeURIComponent(def.name)}`}>{def.id}</Link></ButtonText>
          : <Text fontWeight="bold">{group.key}</Text>}
        <Text textStyle="xs" color="text.muted" mt={1}>{status || 'No active swarms'}</Text>
      </Box>
      {def && <ButtonSecondary size="sm" disabled={launchesPaused(observer)} title={launchesPaused(observer) ? 'New swarms are paused on this controller.' : undefined} onClick={() => onLaunch(def.name)} aria-label={`Launch ${def.id}`}><PlayIcon boxSize={4} />Launch</ButtonSecondary>}
    </Flex>
    <ResourceGrid>
      {group.launches.map(l => <LaunchCard key={l.id} launch={l} now={now} onDismiss={() => onDismiss(l.id)} />)}
      {group.live.map(run => <LiveRunCard key={run.id} run={run} now={now} by={run.launched_by || observer.launches.find(l => l.run_id === run.id)?.by} />)}
      {group.cleaning.map(run => <CleanupCard key={run.id} run={run} now={now} />)}
    </ResourceGrid>
  </Box>;
}

function HistorySection({ runs, experiments }: { runs: RunSummary[]; experiments: Definition[] }) {
  const [search, setSearch] = useState('');
  if (!runs.length) return <Text textStyle="sm" color="text.muted">No finished swarms yet. A swarm keeps its outcome, board and evidence here after it ends.</Text>;
  const filtered = runs.filter(r => `${experimentName(r)} ${r.id} ${r.outcome?.label ?? ''} ${r.outcome?.detail ?? ''}`.toLowerCase().includes(search.toLowerCase()));
  const groups = (() => {
    const map = new Map<string, { key: string; definition?: Definition; runs: RunSummary[] }>();
    for (const run of filtered) {
      const key = experimentKey(run.experiment_id || (typeof run.experiment === 'string' ? run.experiment : undefined));
      const group = map.get(key) ?? { key, definition: findDefinition(experiments, key), runs: [] };
      group.runs.push(run);
      map.set(key, group);
    }
    return [...map.values()].sort((a, b) => a.key.localeCompare(b.key));
  })();
  return <>
    <ResourceSearch label="Search swarms" placeholder="Search for swarms by experiment, ID or outcome..." value={search} onChange={setSearch} />
    {groups.length === 0 ? <Text textStyle="sm" color="text.muted" mt={3}>No swarms match your search</Text> : groups.map(group => <Box key={group.key} as="section" aria-label={`History of ${group.key}`} mt={4}>
      <Flex alignItems="baseline" gap={3} mb={2}>
        {group.definition
          ? <ButtonText asChild px={0} textTransform="none" fontWeight="bold"><Link to={`/experiments/${encodeURIComponent(group.definition.name)}`}>{group.definition.id}</Link></ButtonText>
          : <Text fontWeight="bold">{group.key}</Text>}
        <Text textStyle="xs" color="text.muted">{group.runs.length === 1 ? '1 finished swarm' : `${group.runs.length} finished swarms`}</Text>
      </Flex>
      <RunHistory runs={group.runs} hideExperiment hideSearch />
    </Box>)}
  </>;
}

function ControllerHost({ controller: c, now }: { controller: Controller; now: number }) {
  const { onBeam, state, name } = controllerView(c);
  const left = onBeam && c.remaining ? (c.remaining === 'expired' ? 'Expired' : `${c.remaining} left`) : 'Not on a Beam';
  return <Box as="section" role="region" aria-label="Swarm controller" mb={5} p={4} bg="levels.surface" border="1px solid" borderColor="interactive.tonal.neutral.2" borderRadius="md">
    <Flex justifyContent="space-between" alignItems="flex-start" gap={3} flexWrap="wrap">
      <Box minW={0} flex="1">
        <Text textStyle="xs" color="text.muted" fontWeight="bold">Swarm controller</Text>
        <H2 mt={1} mb={1}>{name}</H2>
        <Text textStyle="sm" color="text.slightlyMuted">{onBeam ? 'This Beam hosts the dashboard. It is not a swarm.' : 'This dashboard is not running on a controller Beam.'}</Text>
      </Box>
      <ToneTag tone={state.tone}>{state.label}</ToneTag>
    </Flex>
    <Box as="dl" display="grid" gridTemplateColumns="repeat(auto-fit,minmax(140px,1fr))" gap={3} mt={4}>
      <Fact label="Accepting swarms" value={state.label} />
      <Fact label="Time left" value={left} />
      <Fact label="Successor" value={c.successor || 'None'} />
    </Box>
    <Flex justifyContent="space-between" alignItems="center" gap={3} mt={4} flexWrap="wrap">
      <Text textStyle="xs" color="text.muted">{c.next || (onBeam ? `Checked ${relative(c.heartbeat, now) || 'just now'}` : 'Live state belongs on a controller Beam.')}</Text>
      <ButtonSecondary asChild size="sm"><Link to="/beams">View Beams</Link></ButtonSecondary>
    </Flex>
  </Box>;
}

// A swarm that ended without confirming cleanup. Swarm finishes it on its own.
function CleanupCard({ run, now }: { run: RunSummary; now: number }) {
  const outcome = run.outcome;
  return <ResourceTile as="article" aria-label={`Cleaning up after ${experimentName(run)}`}>
    <ResourceTileInner>
      <Flex justifyContent="space-between" alignItems="flex-start" gap={3}>
        <Box minW={0} flex="1">
          <ButtonText asChild px={0} textTransform="none" fontWeight="bold"><Link to={`/swarms/${run.id}`}>{experimentName(run)}</Link></ButtonText>
          <Text textStyle="sm" color="text.slightlyMuted" mt={1} lineClamp={2} minH="40px">{outcome?.detail || 'Swarm is releasing Beams left by an interrupted run.'}</Text>
        </Box>
        <OutcomeTag outcome={outcome} />
      </Flex>
      <Box as="dl" display="grid" gridTemplateColumns="repeat(2,minmax(0,1fr))" gap={2} mt={4}>
        <TileFact label="Ended" value={relative(run.ended, now) || 'Unknown'} />
        <TileFact label="Swarm" value={<RunID>{run.id}</RunID>} />
      </Box>
      <Box mt={3}><CleanupSchedule cleanup={outcome?.cleanup} now={now} /></Box>
      <Flex justifyContent="flex-end" mt={4}><ButtonSecondary asChild size="sm"><Link to={`/swarms/${run.id}`}>Open swarm</Link></ButtonSecondary></Flex>
    </ResourceTileInner>
  </ResourceTile>;
}

function readDismissed(): string[] {
  try {
    const value: unknown = JSON.parse(sessionStorage.getItem('swarm-dismissed-launches') ?? '[]');
    return Array.isArray(value) ? value.filter((v): v is string => typeof v === 'string') : [];
  } catch { return []; }
}

function LaunchCard({ launch, now, onDismiss }: { launch: Launch; now: number; onDismiss: () => void }) {
  if (launch.state === 'starting') {
    return <ResourceTile as="article" aria-label={`Launching ${launch.experiment}`}>
      <ResourceTileInner>
        <Flex justifyContent="space-between" alignItems="flex-start" gap={3}>
          <Box minW={0} flex="1">
            <Text fontWeight="bold">{launch.experiment}</Text>
            <Text textStyle="sm" color="text.slightlyMuted" mt={1} lineClamp={2} minH="40px">Its progress appears here once the swarm is recorded.</Text>
          </Box>
          <State value="starting" label="Launching" />
        </Flex>
        <Box as="dl" display="grid" gridTemplateColumns="repeat(2,minmax(0,1fr))" gap={2} mt={4}>
          <TileFact label="Launched" value={relative(launch.started, now) || 'Just now'} />
          <TileFact label="By" value={launch.by || 'Not recorded'} />
        </Box>
      </ResourceTileInner>
    </ResourceTile>;
  }
  return <Notice kind={launch.state === 'failed' ? 'danger' : 'warning'} title={`${launch.experiment} did not launch`}>
    <Text textStyle="sm">{launch.error || 'The supervisor exited before it recorded the swarm.'}</Text>
    {launch.login && <><Text textStyle="sm" mt={2}>Log in on the swarm host, then launch it again:</Text><Pre style={{ marginTop: 4 }}>{launch.login}</Pre></>}
    <Text textStyle="xs" color="text.muted" mt={2}>Full output: <Mono>{launch.log}</Mono></Text>
    <ButtonSecondary size="sm" mt={3} onClick={onDismiss}>Dismiss</ButtonSecondary>
  </Notice>;
}

function LiveRunCard({ run, now, by }: { run: Run; now: number; by?: string }) {
  const outcome = run.outcome;
  const name = experimentName(run);
  return <ResourceTile as="article" aria-label={`Swarm of ${name}`}>
    <ResourceTileInner>
      <Flex justifyContent="space-between" alignItems="flex-start" gap={3}>
        <Box minW={0} flex="1">
          <ButtonText asChild px={0} textTransform="none" fontWeight="bold"><Link to={`/swarms/${run.id}`}>{name}</Link></ButtonText>
          <Text textStyle="xs" color="text.muted" mt={1}>Launched {relative(run.started, now)}{by ? ` by ${by}` : ''}</Text>
        </Box>
        <OutcomeTag outcome={outcome} />
      </Flex>
      {run.stage && <Box mt={3}><StageSteps stage={run.stage} held={run.state === 'hold'} /></Box>}
      <LiveSummaryLine run={run} now={now} />
      <Box as="dl" display="grid" gridTemplateColumns="repeat(2,minmax(0,1fr))" gap={2} mt={4}>
        <TileFact label="Elapsed" value={<Mono>{elapsed(run, now)}</Mono>} />
        <TileFact label="Deadline" value={timeLeft(run, now)} />
        <TileFact label="Researchers" value={researcherSummary(run)} />
        <TileFact label="Goal" value={goalProgress(run)} />
      </Box>
      <BudgetOverview budget={run.budget} policy={run.experiment?.budget} summary={run.experiment?.final_summary} live={run.experiment?.live_summary?.enabled} />
      <Flex justifyContent="space-between" alignItems="center" gap={3} mt={4} flexWrap="wrap">
        <RunControls run={run} />
        <ButtonSecondary asChild size="sm"><Link to={`/swarms/${run.id}`}>Open swarm</Link></ButtonSecondary>
      </Flex>
    </ResourceTileInner>
  </ResourceTile>;
}

function runMillis(r: RunSummary) {
  const ms = Date.parse(r.ended ?? '') - Date.parse(r.started ?? '');
  return Number.isFinite(ms) ? ms : -1;
}
function runDuration(r: RunSummary) {
  const ms = runMillis(r);
  return ms >= 0 ? duration(ms) : r.duration || 'Not recorded';
}
export function RunHistory({ runs, hideExperiment, hideSearch }: { runs: RunSummary[]; hideExperiment?: boolean; hideSearch?: boolean }) {
  const navigate = useNavigate();
  const [search, setSearch] = useState('');
  const filtered = hideSearch ? runs : runs.filter(r => `${experimentName(r)} ${r.id} ${r.outcome?.label ?? ''} ${r.outcome?.detail ?? ''}`.toLowerCase().includes(search.toLowerCase()));
  const columns = useMemo<ColumnDef<RunSummary>[]>(() => {
    const experiment: ColumnDef<RunSummary> = { id: 'experiment', accessorFn: r => experimentName(r), header: ({ header }) => <SortableHeader header={header}>Experiment</SortableHeader>, cell: ({ row: { original: r } }) => <Box><ButtonText asChild px={0} textTransform="none" fontWeight="bold"><Link to={`/swarms/${r.id}`}>{experimentName(r)}</Link></ButtonText><Text textStyle="xs" color="text.muted"><RunID>{r.id}</RunID></Text></Box> };
    return [
      ...(hideExperiment ? [] : [experiment]),
      { accessorKey: 'started', header: ({ header }) => <SortableHeader header={header}>Launched</SortableHeader>, cell: ({ row: { original: r } }) => <Box><Text textStyle="sm">{dateTime(r.started)}</Text>{hideExperiment && <Text textStyle="xs" color="text.muted"><RunID>{r.id}</RunID></Text>}</Box> },
      { id: 'duration', accessorFn: r => runMillis(r), header: ({ header }) => <SortableHeader header={header}>Duration</SortableHeader>, cell: ({ row }) => <Text textStyle="sm" whiteSpace="nowrap">{row.original.ended ? runDuration(row.original) : 'In progress'}</Text> },
      { id: 'outcome', accessorFn: r => r.outcome?.label ?? '', header: ({ header }) => <SortableHeader header={header}>Outcome</SortableHeader>, cell: ({ row: { original: r } }) => <Box maxW="520px"><OutcomeTag outcome={r.outcome} />{r.outcome?.detail && <Text textStyle="xs" color="text.slightlyMuted" mt={1} lineClamp={2} title={r.outcome.detail}>{r.outcome.detail}</Text>}</Box> },
      { id: 'budget', header: 'Inference budget', cell: ({ row }) => <BudgetCell budget={row.original.budget} /> },
      { id: 'open', header: '', cell: ({ row }) => <ButtonSecondary asChild size="sm"><Link to={`/swarms/${row.original.id}`} aria-label={`Open swarm ${row.original.id}`}>Open</Link></ButtonSecondary> },
    ];
  }, [hideExperiment]);
  if (!runs.length) return hideSearch ? null : <Text textStyle="sm" color="text.muted">No finished swarms yet. A swarm keeps its outcome, board and evidence here after it ends.</Text>;
  return <>
    {!hideSearch && <ResourceSearch label="Search swarms" placeholder="Search for swarms by experiment, ID or outcome..." value={search} onChange={setSearch} />}
    <TableSurface><DataTable data={filtered} columns={columns} emptyText="No swarms match your search" getRowId={r => r.id} autoResetPageIndex={false} clientSidePagination={{ pageSize: 20, pagerPosition: 'bottom' }} row={{ onClick: r => navigate(`/swarms/${r.id}`), getStyle: () => ({ cursor: 'pointer' }) }} /></TableSurface>
  </>;
}
