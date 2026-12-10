import {
  ArrowLeftIcon, Box, Button, ButtonSecondary, ButtonText, CheckIcon, ComposedDialog, Dialog, Flex, PauseIcon, PlayIcon, Text,
} from '@gravitational/design-system';
import { useEffect, useRef, useState } from 'react';
import { Navigate, useLocation, useNavigate, useSearchParams } from 'react-router';
import { FeatureBox, FeatureHeader, FeatureHeaderTitle } from 'teleport/components/Layout/Layout';
import type { Observer } from './App';
import type { BeamsView, Definition, Launch, Outcome, Run, RunAction } from './types';
import { HTTPError, postJSON, readJSON } from './useObserver';
import { Notice, Pre, State, usePageTitle } from './ui';
import { budgetMoney } from './Budget';
import { LoadingTiles, ResourceTile, ResourceTileInner, TileFact } from './Tiles';

const actionText: Record<RunAction, { label: string; pending: string; help: string }> = {
  hold: { label: 'Hold', pending: 'Holding…', help: 'Researchers pause after their current turn. The deadline keeps running.' },
  resume: { label: 'Resume', pending: 'Resuming…', help: 'Researchers continue from where they paused.' },
  stop: { label: 'Stop', pending: 'Stopping…', help: 'Ends the swarm. Results so far are kept and the Beams are released.' },
  review: { label: 'Mark reviewed', pending: 'Saving review…', help: 'Acknowledge that you have reviewed this swarm’s reports and evidence.' },
};

// RunControls offers only the actions the backend allows for the swarm's outcome.
export function RunControls({ run, size = 'sm', onReviewed }: { run: { id: string; experiment_id?: string; outcome?: Outcome }; size?: 'sm' | 'md'; onReviewed?: (run: Run) => void }) {
  const [pending, setPending] = useState<RunAction>();
  const [confirm, setConfirm] = useState(false);
  const [error, setError] = useState('');
  const actions = run.outcome?.actions ?? [];
  useEffect(() => { setPending(undefined); }, [run.outcome?.key]);
  if (!actions.length) return null;
  const send = async (action: RunAction) => {
    setError(''); setPending(action); setConfirm(false);
    try {
      const updated = await postJSON<Run>(`/api/runs/${encodeURIComponent(run.id)}/${action}`, {});
      if (action === 'review') onReviewed?.(updated);
    } catch (err) {
      setPending(undefined);
      setError(err instanceof HTTPError && err.status === 403 ? 'Only Teleport users with an operator role can control swarms.' : err instanceof Error ? err.message : `Could not ${action} the swarm.`);
    }
  };
  return <Box>
    <Flex gap={2} flexWrap="wrap" justifyContent="flex-end">
      {actions.includes('hold') && <ButtonSecondary size={size} disabled={!!pending} onClick={() => void send('hold')} title={actionText.hold.help}><PauseIcon boxSize={4} />{pending === 'hold' ? actionText.hold.pending : actionText.hold.label}</ButtonSecondary>}
      {actions.includes('resume') && <Button size={size} disabled={!!pending} onClick={() => void send('resume')} title={actionText.resume.help}><PlayIcon boxSize={4} />{pending === 'resume' ? actionText.resume.pending : actionText.resume.label}</Button>}
      {actions.includes('stop') && <Button size={size} intent="danger" fill="border" disabled={!!pending} onClick={() => setConfirm(true)} title={actionText.stop.help}>{pending === 'stop' ? actionText.stop.pending : actionText.stop.label}</Button>}
      {actions.includes('review') && <Button size={size} disabled={!!pending} onClick={() => void send('review')} title={actionText.review.help}><CheckIcon boxSize={4} />{pending === 'review' ? actionText.review.pending : actionText.review.label}</Button>}
    </Flex>
    {error && <Box mt={2}><Notice kind="danger">{error}</Notice></Box>}
    {confirm && <ComposedDialog open onOpenChange={d => !d.open && setConfirm(false)} contentProps={{ maxW: '480px' }} role="alertdialog">
      <Dialog.Header><Dialog.Title>Stop {run.experiment_id || 'this swarm'}?</Dialog.Title></Dialog.Header>
      <Dialog.Body>
        <Text mb={3}>Researchers stop working, the evidence collected so far is kept, and their Beams are released.</Text>
        <Text color="text.slightlyMuted">A stopped swarm cannot be resumed. Launch the experiment again to try again.</Text>
      </Dialog.Body>
      <Dialog.Footer><ButtonSecondary onClick={() => setConfirm(false)}>Cancel</ButtonSecondary><Button intent="danger" onClick={() => void send('stop')}>Stop swarm</Button></Dialog.Footer>
      <Dialog.CloseTrigger />
    </ComposedDialog>}
  </Box>;
}

export const judgingText = { automatic: 'Automatic checks', review: 'Human review', none: 'No pass condition' };

export type LaunchFailure = { message: string; login?: string };

// launchSwarm starts one swarm of an experiment. A failure comes back as a
// message for the operator, never as a thrown error.
export async function launchSwarm(observer: Observer, experiment: Pick<Definition, 'id' | 'name'>): Promise<{ launch?: Launch; failure?: LaunchFailure }> {
  try {
    const launch = await postJSON<Launch>('/api/runs', { experiment: experiment.name });
    observer.acceptLaunch(launch);
    return { launch };
  } catch (err) {
    const launch = err instanceof HTTPError && err.body && typeof err.body === 'object' ? err.body as Launch : undefined;
    if (launch?.id) observer.acceptLaunch(launch);
    if (err instanceof HTTPError && err.status === 409 && launch?.id) return { failure: { message: `${experiment.id} is already launching. It appears under Active on the Swarms page once its Beams are ready.` } };
    if (err instanceof HTTPError && err.status === 403) return { failure: { message: 'Only Teleport users with an operator role can launch swarms.' } };
    return { failure: { message: launch?.error || (err instanceof Error ? err.message : 'The swarm could not be launched.'), login: launch?.login } };
  }
}
export const swarmPath = (launch: Launch) => launch.run_id ? `/swarms/${launch.run_id}` : '/swarms';
export const launchesPaused = (observer: Observer) => (observer.workspace.controller?.writes ?? 'allowed') !== 'allowed';

const pendingLaunch = new Set<string>();

// beginLaunch starts a swarm of an experiment on the first click. Failures
// and a paused controller open the launch status page instead of a confirm step.
export async function beginLaunch(observer: Observer, experiment: string, navigate: (to: string, opts?: { state?: { failure?: LaunchFailure } }) => void) {
  const chosen = observer.workspace.experiments.find(d => !d.error && (d.name === experiment || d.id === experiment));
  if (!chosen) { navigate('/experiments'); return; }
  const status = `/swarms/new?experiment=${encodeURIComponent(chosen.name)}`;
  if (launchesPaused(observer)) { navigate(status); return; }
  if (pendingLaunch.has(chosen.name)) return;
  pendingLaunch.add(chosen.name);
  try {
    const { launch, failure } = await launchSwarm(observer, chosen);
    if (failure || !launch) { navigate(status, { state: { failure } }); return; }
    navigate(swarmPath(launch));
  } finally {
    pendingLaunch.delete(chosen.name);
  }
}

export function LaunchSwarmPage({ observer }: { observer: Observer }) {
  const navigate = useNavigate();
  const [params] = useSearchParams();
  const location = useLocation();
  const experiment = params.get('experiment') || undefined;
  const failure = (location.state as { failure?: LaunchFailure } | null)?.failure;
  return <LaunchSwarm observer={observer} experiment={experiment} failure={failure} onClose={() => navigate(-1)} />;
}

export function LaunchSwarm({ observer, experiment, failure: initialFailure, onClose }: { observer: Observer; experiment?: string; failure?: LaunchFailure; onClose: () => void }) {
  usePageTitle(experiment ? `Launch ${experiment}` : 'Launch experiment');
  const navigate = useNavigate();
  const ready = observer.workspace.experiments.filter(d => !d.error);
  const chosen = ready.find(d => d.name === experiment);
  const [beams, setBeams] = useState<BeamsView>();
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState(initialFailure);
  const paused = launchesPaused(observer);
  const started = useRef(false);
  useEffect(() => {
    const controller = new AbortController();
    void readJSON<BeamsView>('/api/beams', controller.signal).then(setBeams).catch(() => {});
    return () => controller.abort();
  }, []);
  useEffect(() => {
    if (started.current || !observer.workspaceLoaded || !experiment || initialFailure || paused) return;
    started.current = true;
    void beginLaunch(observer, experiment, navigate);
  }, [observer.workspaceLoaded, experiment, initialFailure, paused, observer, navigate]);
  if (observer.workspaceLoaded && !experiment) return <Navigate to="/experiments" replace />;
  const running = observer.live.filter(r => r.experiment_id === chosen?.id).length;
  const retry = async () => {
    if (!chosen || paused) return;
    setBusy(true); setFailure(undefined);
    await beginLaunch(observer, chosen.name, navigate);
    setBusy(false);
  };
  return <FeatureBox className="feature-box" unsetHeight as="section" aria-label="Launch experiment">
    <FeatureHeader className="feature-header" justifyContent="space-between" gap={3}>
      <Flex alignItems="center" gap={3} minW={0}>
        <ButtonText type="button" size="sm" px={0} onClick={onClose} aria-label="Back"><ArrowLeftIcon boxSize={5} /></ButtonText>
        <FeatureHeaderTitle>Launch {chosen?.id || experiment || 'experiment'}</FeatureHeaderTitle>
      </Flex>
    </FeatureHeader>
    <Text mb={4} color="text.slightlyMuted">A swarm of this experiment is starting, or the last attempt did not start.</Text>
    {!observer.workspaceLoaded ? <LoadingTiles label="Loading experiment" count={1} /> : observer.workspaceLoaded && !chosen ? <Notice kind="info" title="That experiment is not available">Open Experiments and launch from the definition you want to run.</Notice> : chosen && <Box maxW="320px" mb={4}>
      <ResourceTile>
        <ResourceTileInner>
          <ExperimentOption definition={chosen} running={running} />
        </ResourceTileInner>
      </ResourceTile>
    </Box>}
    {paused && observer.workspace.controller && <Box mt={4}><Notice kind="warning" title="New swarms are paused">{observer.workspace.controller.detail} {observer.workspace.controller.next}</Notice></Box>}
    {beams?.state === 'login_required' && <Box mt={4}><Notice kind="warning" title="Beams need a Teleport login">The swarm on {beams.host} cannot reach Beams until it logs in again. Run this there, then launch the experiment:<Pre style={{ marginTop: 8 }}>{beams.login}</Pre></Notice></Box>}
    {beams?.state === 'unavailable' && <Box mt={4}><Notice kind="warning" title="Beams could not be listed">{beams.message}</Notice></Box>}
    {failure && <Box mt={4}><Notice kind="danger" title="The swarm did not launch">{failure.message}{failure.login && <Pre style={{ marginTop: 8 }}>{failure.login}</Pre>}</Notice></Box>}
    <Flex gap={2} flexWrap="wrap" mt={5} mb={6}>
      <ButtonSecondary onClick={onClose}>Cancel</ButtonSecondary>
      {chosen && failure && !paused && <Button disabled={busy} onClick={() => void retry()}>{busy ? 'Launching…' : 'Try again'}</Button>}
    </Flex>
  </FeatureBox>;
}
function ExperimentOption({ definition: d, running }: { definition: Definition; running: number }) {
  return <>
    <Flex justifyContent="space-between" alignItems="flex-start" gap={3}>
      <Box minW={0} flex="1">
        <Text fontWeight="bold">{d.id}</Text>
        <Text textStyle="sm" color="text.slightlyMuted" mt={1} lineClamp={2} minH="40px">{d.goal?.split('\n')[0] || 'No goal set'}</Text>
      </Box>
      {running > 0 && <State value="running" label={running === 1 ? 'Active' : `${running} active`} />}
    </Flex>
    <Box as="dl" display="grid" gridTemplateColumns="repeat(2,minmax(0,1fr))" gap={2} mt={4}>
      <TileFact label="Researchers" value={d.agents || 'Not set'} />
      <TileFact label="Deadline" value={d.deadline || 'Not set'} />
      <TileFact label="Judged by" value={d.judging ? judgingText[d.judging] : 'Not set'} />
      <TileFact label="Budget" value={d.budget ? `${budgetMoney(d.budget.agent_budget_usd)} / researcher` : 'Not configured'} />
    </Box>
  </>;
}
