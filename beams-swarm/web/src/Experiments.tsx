import { ArrowLeftIcon, Box, Button, ButtonSecondary, ButtonText, CodeIcon, DataTable, Flex, H2, PlayIcon, PlusIcon, SortableHeader, Text, type ColumnDef } from '@gravitational/design-system';
import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { Link, Navigate, useNavigate, useParams } from 'react-router';
import styled from 'styled-components';
import { FeatureBox, FeatureHeader, FeatureHeaderTitle } from 'teleport/components/Layout/Layout';
import { ShimmerBox } from 'design/ShimmerBox';
import type { Observer } from './App';
import type { Definition, ExperimentDetail, Run, RunSummary } from './types';
import { relative } from './model';
import { judgingText, launchesPaused } from './Controls';
import { RunHistory } from './Runs';
import { BudgetPolicyDetail, budgetMoney } from './Budget';
import { Fields, LoadingCards, Metrics, NativeEmptyState, NotFound, Notice, OutcomeTag, PrimaryTag, ResourceSearch, RunID, Surface, TableSurface, Tag, usePageTitle } from './ui';
import { HTTPError, readJSON } from './useObserver';
import { EditExperimentDialog } from './EditExperiment';
import { LoadingTiles, ResourceGrid, ResourceTile, ResourceTileInner, TileFact } from './Tiles';
import { LiveSummaryLine } from './LiveSummary';

type Row = Definition & { running: number; swarms: Run[]; last?: RunSummary };
const runID = /^run-[0-9a-f]{16}$/;

export function ExperimentsPage({ observer, now, onCreate, onStart }: {
  observer: Observer;
  now: number;
  onCreate: (mode?: 'standard' | 'yaml') => void;
  onStart: (name: string) => void;
}) {
  usePageTitle('Experiments');
  const navigate = useNavigate();
  const [search, setSearch] = useState('');
  const [status, setStatus] = useState<'all' | 'running'>('all');
  const [kind, setKind] = useState<'all' | 'example' | 'yours'>('all');
  const [sort, setSort] = useState<'az' | 'za'>('az');
  const [view, setView] = useState<'tiles' | 'list'>('tiles');
  const paused = launchesPaused(observer);
  const rows: Row[] = observer.workspace.experiments.map(d => {
    const swarms = observer.live.filter(r => r.experiment_id === d.id);
    return {
      ...d,
      swarms,
      running: swarms.length,
      last: observer.history.find(r => (r.experiment_id || r.experiment) === d.id),
    };
  });
  const filtered = rows.filter(r => {
    if (status === 'running' && r.running === 0) return false;
    if (kind === 'example' && !r.example) return false;
    if (kind === 'yours' && r.example) return false;
    return `${r.id} ${r.goal ?? ''}`.toLowerCase().includes(search.toLowerCase());
  }).sort((a, b) => sort === 'az' ? a.id.localeCompare(b.id) : b.id.localeCompare(a.id));
  const columns = useMemo<ColumnDef<Row>[]>(() => [
    { accessorKey: 'id', header: ({ header }) => <SortableHeader header={header}>Name</SortableHeader>, cell: ({ row: { original: r } }) => <Box minW={0}><ButtonText asChild px={0} textTransform="none" fontWeight="bold"><Link to={`/experiments/${encodeURIComponent(r.name)}`}>{r.id}</Link></ButtonText>
        <Text textStyle="xs" color="text.muted" lineClamp={1}>{r.goal?.split('\n')[0] || 'No goal set'}</Text></Box> },
    { id: 'kind', header: 'Kind', cell: ({ row }) => row.original.example ? <PrimaryTag>Example</PrimaryTag> : <Text textStyle="sm">Yours</Text> },
    { id: 'status', header: 'Swarm', cell: ({ row }) => row.original.swarms.length ? <SwarmBadges swarms={row.original.swarms} /> : <Text textStyle="sm" color="text.muted">Idle</Text> },
    { accessorKey: 'agents', header: 'Researchers', cell: ({ row }) => <Text textStyle="sm">{row.original.agents || 'Not set'}</Text> },
    { id: 'judging', header: 'Judged by', cell: ({ row }) => <Text textStyle="sm">{row.original.judging ? judgingText[row.original.judging] : 'Not set'}</Text> },
    { id: 'open', header: '', cell: ({ row: { original: r } }) => <LaunchButton size="sm" disabled={Boolean(r.error) || paused} title={paused ? 'New swarms are paused on this controller.' : undefined} onClick={event => { event.stopPropagation(); onStart(r.name); }} aria-label={`Launch ${r.id}`}><PlayIcon boxSize={4} />Launch</LaunchButton> },
  ], [onStart, paused]);

  return <FeatureBox className="feature-box" unsetHeight>
    <FeatureHeader className="feature-header" justifyContent="space-between">
      <FeatureHeaderTitle>Experiments</FeatureHeaderTitle>
      <Button size="sm" onClick={() => onCreate('standard')}><PlusIcon boxSize={4} />New experiment</Button>
    </FeatureHeader>
    <Text textStyle="sm" color="text.slightlyMuted" mb={3}>An experiment is a saved definition: the goal, the researchers that pursue it and how the result is judged. Launch one to start a swarm.</Text>
    {!observer.workspaceLoaded || !observer.historyLoaded ? <ExperimentCatalogSkeleton /> :
      rows.length === 0 ? <NativeEmptyState
        title="Create Your First Experiment"
        icon={<ExperimentEmptyVisual><CodeIcon boxSize={12} /></ExperimentEmptyVisual>}
        primary={{
          title: 'Guided Setup',
          text: 'Use the guided editor to set the goal, researchers, model, deadline and how the result is judged.',
          action: <Button width="100%" onClick={() => onCreate('standard')}><PlusIcon boxSize={4} />Create Experiment</Button>,
        }}
        secondary={{
          title: 'Define in YAML',
          text: 'Open the native YAML editor for the complete experiment format, including advanced fields that are not represented by the guided form.',
          action: <ButtonSecondary width="100%" onClick={() => onCreate('yaml')}>Use YAML</ButtonSecondary>,
        }}
      /> : <>
        <Box mb={3}><ResourceSearch label="Search experiments" placeholder="Search for an experiment" value={search} onChange={setSearch} /></Box>
        <Flex justifyContent="space-between" alignItems="center" gap={3} mb={4} flexWrap="wrap">
          <Flex gap={2} flexWrap="wrap" alignItems="center">
            <ButtonSecondary size="sm" textTransform="none" aria-pressed={status === 'all'} onClick={() => setStatus('all')}>All</ButtonSecondary>
            <ButtonSecondary size="sm" textTransform="none" aria-pressed={status === 'running'} onClick={() => setStatus('running')}>Running</ButtonSecondary>
            <ButtonSecondary size="sm" textTransform="none" aria-pressed={kind === 'example'} onClick={() => setKind(k => k === 'example' ? 'all' : 'example')}>Examples</ButtonSecondary>
            <ButtonSecondary size="sm" textTransform="none" aria-pressed={kind === 'yours'} onClick={() => setKind(k => k === 'yours' ? 'all' : 'yours')}>Yours</ButtonSecondary>
          </Flex>
          <Flex gap={2} alignItems="center">
            <ButtonSecondary size="sm" textTransform="none" onClick={() => setSort(s => s === 'az' ? 'za' : 'az')} aria-label={sort === 'az' ? 'Sort name Z to A' : 'Sort name A to Z'}>{sort === 'az' ? 'Name A-Z' : 'Name Z-A'}</ButtonSecondary>
            <ViewSwitch role="radiogroup" aria-label="View">
              <ViewSwitchButton type="button" role="radio" aria-label="Tiles" aria-checked={view === 'tiles'} $active={view === 'tiles'} onClick={() => setView('tiles')}><TilesIcon /></ViewSwitchButton>
              <ViewSwitchButton type="button" role="radio" aria-label="List" aria-checked={view === 'list'} $active={view === 'list'} onClick={() => setView('list')}><ListIcon /></ViewSwitchButton>
            </ViewSwitch>
          </Flex>
        </Flex>
        {filtered.length === 0 ? <Text textStyle="sm" color="text.muted">No experiments match your filters.</Text> :
          view === 'list' ? <TableSurface><DataTable data={filtered} columns={columns} emptyText="No experiments match your filters" getRowId={r => r.name} autoResetPageIndex={false} row={{ onClick: r => navigate(`/experiments/${encodeURIComponent(r.name)}`), getStyle: () => ({ cursor: 'pointer' }) }} /></TableSurface> :
          <ResourceGrid role="list">
            {filtered.map(row => <ResourceTile key={row.name} as="article" role="listitem" aria-label={row.running ? `${row.id}, running` : row.id} data-live={row.running > 0 ? 'true' : undefined} $live={row.running > 0}>
              <ResourceTileInner>
                <Flex justifyContent="space-between" alignItems="flex-start" gap={3}>
                  <Box minW={0} flex="1">
                    <Flex alignItems="center" gap={2} flexWrap="wrap">
                      <ExperimentName asChild><Link to={`/experiments/${encodeURIComponent(row.name)}`}>{row.id}</Link></ExperimentName>
                    </Flex>
                    <Text textStyle="sm" color={row.error ? 'interactive.solid.danger.default' : 'text.slightlyMuted'} mt={1} lineClamp={2} title={row.error || row.goal}>
                      {row.error ? 'This experiment has an error. Open it for details.' : row.goal?.split('\n')[0] || 'No goal set'}
                    </Text>
                  </Box>
                </Flex>
                <Box as="dl" display="grid" gridTemplateColumns="repeat(2,minmax(0,1fr))" gap={2} mt={3}>
                  <TileFact label="Researchers" value={row.agents || 'Not set'} />
                  <TileFact label="Deadline" value={row.deadline || 'Not set'} />
                  <TileFact label="Judged by" value={row.judging ? judgingText[row.judging] : 'Not set'} />
                  <TileFact label="Budget" value={row.budget ? `${budgetMoney(row.budget.agent_budget_usd)} / researcher` : 'Not configured'} />
                </Box>
                {row.swarms.length > 0 && <Box mt={3}><Text as="p" textStyle="xs" color="text.muted" mb={1}>Running on</Text><SwarmBadges swarms={row.swarms} /></Box>}
                <Flex justifyContent="space-between" alignItems="center" gap={3} mt={3}>
                  <Box minW={0}>
                    {row.last ? <><OutcomeTag outcome={row.last.outcome} /><Text textStyle="xs" color="text.muted" mt={1}>{relative(row.last.started, now)}</Text></> : <Text textStyle="xs" color="text.muted">Never launched</Text>}
                  </Box>
                  <Flex gap={2} alignItems="center" flexShrink={0}>
                    {row.example && <PrimaryTag>Example</PrimaryTag>}
                    <LaunchButton size="sm" textTransform="none" disabled={Boolean(row.error) || paused} title={paused ? 'New swarms are paused on this controller.' : undefined} onClick={() => onStart(row.name)} aria-label={`Launch ${row.id}`}><PlayIcon boxSize={4} />Launch</LaunchButton>
                  </Flex>
                </Flex>
              </ResourceTileInner>
            </ResourceTile>)}
          </ResourceGrid>}
      </>}
  </FeatureBox>;
}

function SwarmBadges({ swarms }: { swarms: Run[] }) {
  return <Flex gap={1} flexWrap="wrap" role="list" aria-label="Running swarms">
    {swarms.map(swarm => <ButtonSecondary key={swarm.id} asChild size="sm" textTransform="none">
      <Link to={`/swarms/${encodeURIComponent(swarm.id)}`} aria-label={`Open swarm ${swarm.id}`} onClick={event => event.stopPropagation()}>
        <RunID>{swarm.id}</RunID>
      </Link>
    </ButtonSecondary>)}
  </Flex>;
}

function ExperimentCatalogSkeleton() {
  return <Box role="status" aria-label="Loading experiments" aria-busy="true">
    <ShimmerBox width="100%" height="36px" mb={3} />
    <Flex justifyContent="space-between" gap={3} mb={4} flexWrap="wrap">
      <Flex gap={2}>{[72, 88, 96, 70].map(w => <ShimmerBox key={w} width={`${w}px`} height="28px" />)}</Flex>
      <Flex gap={2}>{[92, 64, 56].map(w => <ShimmerBox key={w} width={`${w}px`} height="28px" />)}</Flex>
    </Flex>
    <LoadingTiles count={4} />
  </Box>;
}

const LaunchButton = styled(Button)`
  && {
    height: 24px;
    min-height: 24px;
    max-height: 24px;
    box-sizing: border-box;
    line-height: 1;
  }
`;

const ExperimentName = styled(ButtonText)`
  padding: 0;
  text-transform: none;
  font-size: ${p => p.theme.fontSizes[4]}px;
  font-weight: ${p => p.theme.fontWeights.bold};
  line-height: 1.25;
`;

function TilesIcon() {
  return <svg width={16} height={16} viewBox="0 0 16 16" fill="currentColor" aria-hidden="true"><rect x="1.5" y="1.5" width="5.5" height="5.5" rx="1" /><rect x="9" y="1.5" width="5.5" height="5.5" rx="1" /><rect x="1.5" y="9" width="5.5" height="5.5" rx="1" /><rect x="9" y="9" width="5.5" height="5.5" rx="1" /></svg>;
}
function ListIcon() {
  return <svg width={16} height={16} viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth={1.5} aria-hidden="true"><path d="M2 3.5h12M2 8h12M2 12.5h12" /></svg>;
}
const ViewSwitch = styled.div`
  display: inline-flex;
  align-items: center;
  padding: 2px;
  border-radius: ${p => p.theme.radii[2]}px;
  background: ${p => p.theme.colors.spotBackground[0]};
`;
const ViewSwitchButton = styled.button<{ $active?: boolean }>`
  display: inline-flex;
  align-items: center;
  justify-content: center;
  width: 32px;
  height: 28px;
  padding: 0;
  border: 0;
  border-radius: ${p => p.theme.radii[2]}px;
  background: ${p => p.$active ? p.theme.colors.levels.surface : 'transparent'};
  color: ${p => p.$active ? p.theme.colors.text.main : p.theme.colors.text.slightlyMuted};
  box-shadow: ${p => p.$active ? p.theme.boxShadow[1] : 'none'};
  cursor: pointer;
  &:hover { color: ${p => p.theme.colors.text.main}; }
  &:focus-visible { outline: 2px solid ${p => p.theme.colors.brand}; outline-offset: 1px; }
`;

const ExperimentEmptyVisual = styled.div`
  width: 112px;
  height: 92px;
  display: grid;
  place-items: center;
  color: ${p => p.theme.colors.brand};
  background: ${p => p.theme.colors.interactive.tonal.primary[0]};
  border: ${p => p.theme.borders[2]} ${p => p.theme.colors.interactive.tonal.primary[2]};
  border-radius: ${p => p.theme.radii[3]}px;
`;

export function ExperimentPage({ observer, now, onStart }: { observer: Observer; now: number; onStart: (name: string) => void }) {
  const { name = '' } = useParams();
  const [detail, setDetail] = useState<ExperimentDetail>();
  const [editing, setEditing] = useState<ExperimentDetail>();
  const [refresh, setRefresh] = useState(0);
  const [error, setError] = useState<{ status?: number; message: string }>();
  // Refetch when the catalog entry changes so a new save shows up.
  const entry = observer.workspace.experiments.find(d => d.name === name);
  const stamp = JSON.stringify(entry ?? null);
  useEffect(() => {
    if (runID.test(name)) return;
    const controller = new AbortController();
    void readJSON<ExperimentDetail>(`/api/experiments/${encodeURIComponent(name)}`, controller.signal).then(v => { if (!controller.signal.aborted) { setDetail(v); setError(undefined); } }).catch(err => {
      if (!controller.signal.aborted) setError({ status: err instanceof HTTPError ? err.status : undefined, message: err instanceof Error ? err.message : 'Could not load the experiment.' });
    });
    return () => controller.abort();
  }, [name, stamp, refresh]);
  usePageTitle(detail?.id || name);
  // Links from the original observer used /experiments/<run id>.
  if (runID.test(name)) return <Navigate to={`/swarms/${name}`} replace />;
  if (error?.status === 404) return <NotFound title="Experiment not found" to="/experiments" label="View experiments">There is no experiment named {name}. It may have been renamed or removed. Swarms that used it are still listed on the Swarms page.</NotFound>;
  if (error) return <FeatureBox className="feature-box" unsetHeight><Notice kind="danger">{error.message}</Notice></FeatureBox>;
  if (!detail) return <FeatureBox className="feature-box" unsetHeight><LoadingCards label="Loading experiment" count={4} /></FeatureBox>;
  const runs: RunSummary[] = [
    ...observer.live.filter(r => r.experiment_id === detail.id).map(r => ({ id: r.id, experiment: r.experiment_id ?? '', experiment_id: r.experiment_id, agents: r.agents, state: r.state, duration: '', started: r.started, outcome: r.outcome, budget: r.budget })),
    ...observer.history.filter(r => (r.experiment_id || r.experiment) === detail.id && r.outcome?.key !== 'cleaning_up' && !observer.live.some(l => l.id === r.id)),
  ];
  const research = detail.research ?? {};
  const judging = detail.judging;
  const checks = judging.checks ?? [];
  const setup = detail.setup ?? [];
  const liveSwarms = observer.live.filter(r => r.experiment_id === detail.id);
  const running = liveSwarms.length;
  const runner = detail.runner?.primary
    ? [detail.runner.primary.provider, detail.runner.primary.model].filter(Boolean).join(' / ')
    : research.runner || 'Default';
  const judgedBy = judgingText[judging.kind] || judging.kind;
  return <FeatureBox className="feature-box" unsetHeight>
    <FeatureHeader className="feature-header" justifyContent="space-between" gap={3}>
      <Flex alignItems="center" gap={3} minW={0}><ButtonText asChild size="sm" px={0}><Link to="/experiments" aria-label="Back to experiments"><ArrowLeftIcon boxSize={5} /></Link></ButtonText><FeatureHeaderTitle style={{ overflow: 'hidden', textOverflow: 'ellipsis' }}>{detail.id}</FeatureHeaderTitle>{entry?.example && <PrimaryTag>Example</PrimaryTag>}{liveSwarms.length > 0 && <SwarmBadges swarms={liveSwarms} />}</Flex>
      <Flex gap={2} flexShrink={0} flexWrap="wrap"><ButtonSecondary size="sm" disabled={!!detail.error} onClick={() => setEditing(detail)}>Edit experiment</ButtonSecondary><Button size="sm" disabled={!!detail.error || launchesPaused(observer)} title={launchesPaused(observer) ? 'New swarms are paused on this controller.' : undefined} onClick={() => onStart(detail.name)}><PlayIcon boxSize={4} />Launch</Button></Flex>
    </FeatureHeader>
    {detail.error && <Notice kind="danger" title="This experiment cannot be launched">{detail.error}</Notice>}
    <Text textStyle="sm" color="text.slightlyMuted" mb={4}>This experiment is the saved definition a swarm runs: the goal, the researchers that pursue it, how long they have, and how the result is judged.</Text>
    <Metrics items={[
      { label: 'Researchers', value: detail.agents || 'Not set', note: 'How many researcher Beams a launch starts' },
      { label: 'Deadline', value: detail.deadline || 'Not set' },
      { label: 'Judged by', value: judgedBy },
      { label: 'Swarms', value: running ? (running === 1 ? '1 running' : `${running} running`) : runs.length ? `${runs.length} recorded` : 'Never launched' },
    ]} />
    <ExperimentLayout>
      <Box minW={0}>
        {liveSwarms.length > 0 && <Section title="Live now" help="Swarms of this experiment that are running, and what each is doing.">
          <DetailPane>
            {liveSwarms.map((swarm, i) => <Box key={swarm.id} as="article" aria-label={`Swarm ${swarm.id}`} pt={i ? 3 : 0} mt={i ? 3 : 0} borderTop={i ? '1px solid' : undefined} borderColor="interactive.tonal.neutral.1">
              <Flex alignItems="center" justifyContent="space-between" gap={3} flexWrap="wrap">
                <ButtonText asChild px={0} textTransform="none"><Link to={`/swarms/${encodeURIComponent(swarm.id)}`}><RunID>{swarm.id}</RunID></Link></ButtonText>
                <Text textStyle="xs" color="text.muted">{[swarm.stage?.label, swarm.started && `launched ${relative(swarm.started, now)}`].filter(Boolean).join(' · ')}</Text>
              </Flex>
              <LiveSummaryLine run={swarm} now={now} />
            </Box>)}
          </DetailPane>
        </Section>}
        <Section title="Goal" help="What every researcher is asked to accomplish when this experiment launches.">
          <DetailPane>
            <Text whiteSpace="pre-wrap" overflowWrap="anywhere">{detail.goal || 'No goal set.'}</Text>
            {research.context && <Text textStyle="sm" color="text.slightlyMuted" mt={3} whiteSpace="pre-wrap">{research.context}</Text>}
          </DetailPane>
        </Section>
        <Section title="How the result is judged" help="The pass condition for a swarm of this experiment. Launching starts an attempt; this section says when that attempt succeeds.">
          <DetailPane>
            <Flex alignItems="center" gap={2} mb={3} flexWrap="wrap"><Tag>{judgedBy}</Tag></Flex>
            <Text mb={checks.length ? 3 : 0}>{judging.summary}</Text>
            {checks.length > 0 && <Box as="ul" pl={5} mb={3}>{checks.map((check, i) => <Text as="li" key={i} textStyle="sm" mb={1}>{check}</Text>)}</Box>}
            {judging.kind === 'automatic' && <Fields items={[
              ['Confirmations needed', judging.confirmations || 1],
              ['When a check passes', judging.stop_on_pass ? 'The swarm stops' : 'The swarm continues to the deadline'],
              ['Independent confirmation', judging.independent ? 'Required from a different researcher' : 'Not required'],
            ]} />}
          </DetailPane>
        </Section>
        <Section title="Swarms of this experiment" help="Each launch is one attempt at this definition. Finished swarms keep their outcome and evidence here.">
          <RunHistory runs={runs} hideExperiment />
        </Section>
      </Box>
      <DetailColumn aria-label="Experiment details">
        <Section title="What this experiment consists of" help={`The pieces that make up a launch of ${detail.id}.`}>
          <DetailPane>
            <Box as="dl" m={0}>
              {([
                ['Goal', detail.goal?.split('\n')[0] || 'Not set'],
                ['Researchers', detail.agents || 'Not set'],
                ['Judged by', judgedBy],
                ['Deadline', detail.deadline || 'Not set'],
                ['Runner', runner],
                ['Inference budget', research.budget ? `${budgetMoney(research.budget.agent_budget_usd)} / researcher` : 'Not configured'],
                ['Live summary', research.live_summary?.enabled === false ? 'Off' : research.live_summary ? `${research.live_summary.model}, every ${research.live_summary.interval} while there is news` : 'On'],
                ['Communication', research.communication || 'Default'],
                ['Lab', detail.containment || 'Not set'],
              ] as [string, ReactNode][]).map(([label, value]) => <CompositionRow key={label} label={label} value={value} />)}
            </Box>
          </DetailPane>
        </Section>
        <Section title="Researchers and limits" help="How many researcher Beams launch, how long they work, and how they talk.">
          <DetailPane>
            <Fields items={[
              ['Researchers', detail.agents || 'Not set'], ['Deadline', detail.deadline || 'Not set'],
              ['Turn timeout', detail.turn_timeout || 'Default'], ['Rounds', detail.max_rounds || 'Until the deadline'],
              ['Runner', runner], ['Local workers', research.subagents ? `${research.subagent_concurrent} at a time, ${research.subagent_total} in total` : 'Off'],
              ['Communication', research.communication || 'Default'], ['Artifacts', research.artifacts || 'Default'],
              ['Memory', [research.memory, research.memory_namespace].filter(Boolean).join(' / ') || 'Off'],
            ]} />
          </DetailPane>
        </Section>
        <Section title="Inference budget" help="The allowance a launch may spend on model inference.">
          <DetailPane><BudgetPolicyDetail policy={research.budget} summary={research.final_summary} researchers={detail.agents} /></DetailPane>
        </Section>
        <Section title="Lab and network" help="Where researchers run and what they can reach.">
          <DetailPane>
            <Fields items={[
              ['Containment', detail.containment], ['Allowed domains', research.allowed_domains?.join(', ') || 'Any'],
              ['Denied domains', research.denied_domains?.join(', ') || 'None'], ['Teardown steps', detail.teardown || 'None'],
            ]} />
            <Text textStyle="xs" color="text.muted" mb={1}>Setup before researchers start</Text>
            {setup.length ? <Box as="ol" pl={5}>{setup.map((step, i) => <Text as="li" key={i} textStyle="sm" mb={1}>{step}</Text>)}</Box> : <Text textStyle="sm">None</Text>}
          </DetailPane>
        </Section>
      </DetailColumn>
    </ExperimentLayout>
    {editing && <EditExperimentDialog detail={editing} onClose={() => { setEditing(undefined); setRefresh(current => current + 1); }} onSaved={value => { setDetail(value); setEditing(undefined); void observer.refreshWorkspace(); }} />}
  </FeatureBox>;
}

function Section({ title, help, children }: { title: string; help?: string; children: ReactNode }) {
  return <Box as="section" mb={6}>
    <H2 mb={1}>{title}</H2>
    {help && <Text textStyle="sm" color="text.slightlyMuted" mb={3}>{help}</Text>}
    {children}
  </Box>;
}
function CompositionRow({ label, value }: { label: string; value: ReactNode }) {
  return <Box display="grid" gridTemplateColumns="120px minmax(0,1fr)" gap={3} py={2} borderBottom="1px solid" borderColor="interactive.tonal.neutral.1">
    <Text as="dt" textStyle="xs" color="text.muted">{label}</Text>
    <Text as="dd" m={0} textStyle="sm" overflowWrap="anywhere">{value}</Text>
  </Box>;
}
const ExperimentLayout = styled.div`
  display: grid;
  gap: 24px;
  align-items: start;
  grid-template-columns: minmax(0, 1fr);
  @media (min-width: 1100px) {
    grid-template-columns: minmax(0, 1fr) minmax(280px, 360px);
  }
`;
const DetailColumn = styled.aside`
  display: flex;
  flex-direction: column;
  gap: 16px;
  min-width: 0;
  @media (min-width: 1100px) {
    position: sticky;
    top: 16px;
  }
`;
const DetailPane = styled(Surface)`
  padding: 16px 18px;
`;

export function LegacyDefinitionRedirect() {
  const { name = '' } = useParams();
  return <Navigate to={`/experiments/${encodeURIComponent(name)}`} replace />;
}
