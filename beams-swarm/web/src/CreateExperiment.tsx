import {
  Box, Button, ButtonSecondary, ButtonText, CaretDownIcon, CaretRightIcon, CodeIcon, ComposedDialog, ComposedField, ComposedToggle,
  Dialog, Flex, Input, PlayIcon, Text, XIcon,
} from '@gravitational/design-system';
import { useId, useState, useSyncExternalStore, type FormEvent, type ReactNode } from 'react';
import { useNavigate, useSearchParams } from 'react-router';
import { SlideTabs } from 'design/SlideTabs';
import { FeatureBox, FeatureHeader, FeatureHeaderTitle } from 'teleport/components/Layout/Layout';
import styled from 'styled-components';
import type { Observer } from './App';
import { launchSwarm, launchesPaused, swarmPath } from './Controls';
import { Notice, usePageTitle } from './ui';
import { ExperimentYamlEditor } from './ExperimentYamlEditor';
import { ModelField, ProviderModelFields, providers, providerName } from './ProviderModelFields';
import { BudgetSettings } from './BudgetSettings';
import { useModelCatalog } from './useModelCatalog';

const namePattern = /^[A-Za-z0-9_-]+$/;
const durationPattern = /^(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+$/;

type Judging = 'review' | 'automatic' | 'none';
const judgings: { value: Judging; title: string; short: string; help: string }[] = [
  { value: 'review', title: 'Human review', short: 'Human', help: 'A human reads the reports and evidence when the swarm ends. Nothing passes automatically.' },
  { value: 'automatic', title: 'Automatic check', short: 'Automatic', help: 'The verifier checks each reported result. The swarm passes once enough researchers are confirmed.' },
  { value: 'none', title: 'No pass condition', short: 'No verdict', help: 'Researchers work until the deadline. The work is recorded without a verdict.' },
];
// SlideTabs have a fixed height, so long titles cannot wrap on a phone.
const narrowQuery = '(max-width: 600px)';
function useNarrow() {
  return useSyncExternalStore(notify => {
    const media = window.matchMedia(narrowQuery);
    media.addEventListener('change', notify);
    return () => media.removeEventListener('change', notify);
  }, () => window.matchMedia(narrowQuery).matches);
}
const checkTypes = [{ value: 'file', title: 'File on the Beam' }, { value: 'http', title: 'HTTP response' }] as const;
const stopWords = new Set('a an the and or of to in on for with that this these those is are be been by it its as at from into than then so we you your our their what which who how why when where all any each every one some can should must will would could may might not no'.split(' '));

// slugFromGoal names an experiment after the first meaningful words of its goal.
export function slugFromGoal(goal: string, taken: string[]) {
  const words = goal.toLowerCase().replace(/[^a-z0-9\s-]/g, ' ').split(/\s+/).filter(word => word && !stopWords.has(word));
  let base = words.slice(0, 4).join('-').replace(/-+/g, '-').replace(/^-|-$/g, '').slice(0, 40).replace(/-$/, '');
  if (!base || base === 'experiment') base = 'my-experiment';
  const used = new Set(taken.map(name => name.toLowerCase()));
  let name = base;
  for (let n = 2; used.has(name.toLowerCase()); n++) name = `${base}-${n}`;
  return name;
}

export function CreateExperimentPage({ observer }: { observer: Observer }) {
  const navigate = useNavigate();
  const [params] = useSearchParams();
  return <CreateExperiment
    existing={observer.workspace.experiments.map(d => d.name)}
    launchBlocked={launchesPaused(observer) ? 'New swarms are paused on this controller.' : undefined}
    initialMode={params.get('editor') === 'yaml' ? 'yaml' : 'standard'}
    onClose={() => navigate('/experiments')}
    onCreated={async (name, launch) => {
      await observer.refreshWorkspace();
      if (!launch) {
        navigate(`/experiments/${encodeURIComponent(name)}`);
        return;
      }
      const result = await launchSwarm(observer, { id: name, name });
      if (result.launch && !result.failure) {
        navigate(swarmPath(result.launch));
        return;
      }
      navigate(`/swarms/new?experiment=${encodeURIComponent(name)}`, { state: { failure: result.failure } });
    }}
  />;
}

export function CreateExperiment({ existing, launchBlocked, initialMode = 'standard', onClose, onCreated }: {
  existing: string[];
  // launchBlocked says why a new swarm cannot launch right now.
  launchBlocked?: string;
  initialMode?: 'standard' | 'yaml';
  onClose: () => void;
  onCreated: (name: string, launch: boolean) => Promise<void> | void;
}) {
  usePageTitle('Create a new Experiment');
  const [goal, setGoal] = useState('');
  const [typedName, setTypedName] = useState('');
  const [agents, setAgents] = useState('2');
  const [deadline, setDeadline] = useState('20m');
  const [budgetEnabled, setBudgetEnabled] = useState(false);
  const [budgetAmount, setBudgetAmount] = useState('5');
  const [judging, setJudging] = useState<Judging>('review');
  const [checkType, setCheckType] = useState<'file' | 'http'>('file');
  const [checkPath, setCheckPath] = useState('/home/beams/swarm/work/result.txt');
  const [checkURL, setCheckURL] = useState('');
  const [checkContains, setCheckContains] = useState('');
  const [checkNonEmpty, setCheckNonEmpty] = useState(true);
  const [confirmations, setConfirmations] = useState('1');
  const [stopOnPass, setStopOnPass] = useState(true);
  const [advanced, setAdvanced] = useState(false);
  const [board, setBoard] = useState(true);
  const [sharedFiles, setSharedFiles] = useState(true);
  const [workers, setWorkers] = useState(false);
  const [workerConcurrent, setWorkerConcurrent] = useState('3');
  const [workerTotal, setWorkerTotal] = useState('12');
  const [workerDepth, setWorkerDepth] = useState('1');
  const [workerTimeout, setWorkerTimeout] = useState('5m');
  const [memory, setMemory] = useState(false);
  const [memoryNamespace, setMemoryNamespace] = useState('');
  const [primary, setPrimary] = useState<'claude' | 'codex'>('claude');
  const [modelIDs, setModelIDs] = useState({ claude: '', codex: '' });
  const catalog = useModelCatalog();
  const selectedModels = { ...modelIDs };
  if (budgetEnabled) for (const provider of providers) selectedModels[provider] ||= catalog.budgetModels[provider]?.[0] ?? '';
  const [fallbackOn, setFallbackOn] = useState(true);
  const [network, setNetwork] = useState(false);
  const [allowedDomains, setAllowedDomains] = useState('');
  const [deniedDomains, setDeniedDomains] = useState('');
  const [egress, setEgress] = useState(false);
  const [pace, setPace] = useState(false);
  const [turnTimeout, setTurnTimeout] = useState('');
  const [maxRounds, setMaxRounds] = useState('');
  const [setup, setSetup] = useState(false);
  const [setupPath, setSetupPath] = useState('');
  const [setupContents, setSetupContents] = useState('');
  const [error, setError] = useState('');
  const [phase, setPhase] = useState<'' | 'creating' | 'launching'>('');
  const [editorMode, setEditorMode] = useState<'standard' | 'yaml'>(initialMode);
  const [yamlSource, setYamlSource] = useState(() => starterYAML(existing));
  const [yamlTouched, setYamlTouched] = useState(false);
  const [confirmingExit, setConfirmingExit] = useState(false);
  const [guide, setGuide] = useState(true);
  const ids = useId();

  const name = (typedName || slugFromGoal(goal, existing)).trim();
  const fallback = providers.find(provider => provider !== primary)!;
  const agentCount = Number(agents);
  const confirmationCount = Number(confirmations);
  const automatic = judging === 'automatic';
  const nameError = typedName && (!namePattern.test(name) || name.toLowerCase() === 'experiment') ? 'Use letters, numbers, dashes or underscores. "experiment" is reserved.'
    : existing.some(other => other.toLowerCase() === name.toLowerCase()) ? 'An experiment with this name already exists.' : '';
  const agentsError = agents && (!Number.isInteger(agentCount) || agentCount < 1 || agentCount > 32) ? 'Choose between 1 and 32 researchers.' : '';
  const deadlineError = deadline.trim() && !durationPattern.test(deadline.trim()) ? 'Use a duration such as 20m, 2h or 1h30m.' : '';
  const confirmError = automatic && confirmations && (!Number.isInteger(confirmationCount) || confirmationCount < 1 || confirmationCount > 32) ? 'Need between 1 and 32 confirmations.' : '';
  const checkError = automatic && checkType === 'file' && !checkPath.trim() ? 'Give the file path to check.' : automatic && checkType === 'http' && !checkURL.trim() ? 'Give the URL to check.' : '';
  const workerTimeoutError = workers && workerTimeout.trim() && !durationPattern.test(workerTimeout.trim()) ? 'Use a duration such as 5m.' : '';
  const turnError = pace && turnTimeout.trim() && !durationPattern.test(turnTimeout.trim()) ? 'Use a duration such as 20m.' : '';
  const roundsError = pace && maxRounds.trim() && (!Number.isInteger(Number(maxRounds)) || Number(maxRounds) < 1) ? 'Use a whole number of rounds, or leave this blank.' : '';
  const setupError = setup && (!setupPath.trim() || !setupContents.trim()) ? 'Give a path and the file contents.' : '';
  const budgetError = budgetEnabled && (!Number.isFinite(Number(budgetAmount)) || Number(budgetAmount) < 0.000001 || Number(budgetAmount) > 1e6);
  const modelsError = budgetEnabled ? catalog.error || (![primary, ...(fallbackOn ? [fallback] : [])].every(provider => catalog.budgetModels[provider]?.includes(selectedModels[provider])) ? 'Choose a configured model for each enabled provider.' : '') : '';
  const advancedErrors = [workerTimeoutError, turnError, roundsError, setupError].filter(Boolean).length;
  const ready = Boolean(name && goal.trim()) && !nameError && !agentsError && !deadlineError && !confirmError && !checkError && !advancedErrors && !budgetError && !modelsError && !phase;
  const changed = [!board, !sharedFiles, workers, memory, network, pace, setup].filter(Boolean).length;

  const submit = async (launch: boolean, event?: FormEvent) => {
    event?.preventDefault();
    if (!ready) { if (advancedErrors) setAdvanced(true); return; }
    setPhase('creating'); setError('');
    const body: Record<string, unknown> = { id: name, goal, agents: agents ? agentCount : 0, deadline: deadline.trim() };
    if (budgetEnabled) body.budget = { agent_budget_usd: Number(budgetAmount) };
    if (judging !== 'review') body.judging = judging;
    if (automatic) {
      body.check = checkType === 'file'
        ? { type: 'file', path: checkPath.trim(), contains: checkContains, nonempty: !checkContains.trim() && checkNonEmpty }
        : { type: 'http', url: checkURL.trim(), contains: checkContains };
      if (confirmationCount > 1) body.confirmations = confirmationCount;
      if (stopOnPass) body.stop_on_pass = true;
    }
    if (!board) body.board = false;
    if (!sharedFiles) body.artifacts = 'off';
    if (workers) body.workers = { max_concurrent: Number(workerConcurrent) || 3, max_total: Number(workerTotal) || 12, max_depth: Number(workerDepth) || 1, timeout: workerTimeout.trim() || '5m' };
    if (memory) {
      body.memory = 'experiment';
      if (memoryNamespace.trim()) body.memory_namespace = memoryNamespace.trim();
    }
    if (primary !== 'claude' || !fallbackOn || selectedModels[primary].trim() || (fallbackOn && selectedModels[fallback].trim())) {
      body.primary = primary;
      if (selectedModels[primary].trim()) body.primary_model = selectedModels[primary].trim();
      if (fallbackOn) {
        body.fallback = fallback;
        if (selectedModels[fallback].trim()) body.fallback_model = selectedModels[fallback].trim();
      }
    }
    if (network) {
      const allowed = splitList(allowedDomains);
      const denied = splitList(deniedDomains);
      if (allowed.length) body.allowed_domains = allowed;
      if (denied.length) body.denied_domains = denied;
      if (egress) body.egress = true;
    }
    if (pace) {
      if (turnTimeout.trim()) body.turn_timeout = turnTimeout.trim();
      if (Number(maxRounds) > 0) body.max_rounds = Number(maxRounds);
    }
    if (setup) body.setup_file = { path: setupPath.trim(), contents: setupContents };
    try {
      const response = await fetch('/api/experiments', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
      if (!response.ok) throw new Error((await response.text()).trim() || `Could not create the experiment (${response.status}).`);
      if (launch) setPhase('launching');
      await onCreated(name, launch);
    } catch (failure) {
      setError(failure instanceof Error ? failure.message : 'Could not create the experiment.');
      setPhase('');
    }
  };

  const yamlReady = yamlTouched && yamlSource.trim().length > 0 && !phase;
  const switchEditor = (next: 'standard' | 'yaml') => {
    if (next === editorMode) return;
    if (next === 'yaml' && !yamlTouched && goal.trim()) {
      setYamlSource(starterYAML(existing, {
        id: name,
        goal,
        agents: agentCount || 2,
        deadline: deadline.trim() || '20m',
        primary,
        fallback: fallbackOn ? fallback : undefined,
        model: selectedModels[primary].trim(),
        fallbackModel: fallbackOn ? selectedModels[fallback].trim() : '',
      }));
      setYamlTouched(true);
    }
    setEditorMode(next);
    setError('');
  };
  const requestClose = () => {
    const dirty = editorMode === 'yaml'
      ? yamlTouched
      : Boolean(goal.trim() || typedName.trim() || advanced || changed);
    if (dirty && !phase) {
      setConfirmingExit(true);
      return;
    }
    onClose();
  };
  const submitYAML = async (launch: boolean) => {
    if (!yamlReady) return;
    setPhase('creating'); setError('');
    try {
      const response = await fetch('/api/experiments/yaml', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ yaml: yamlSource }),
      });
      if (!response.ok) throw new Error((await response.text()).trim() || `Could not create the experiment (${response.status}).`);
      const created = await response.json() as { id: string };
      if (launch) setPhase('launching');
      await onCreated(created.id, launch);
    } catch (failure) {
      setError(failure instanceof Error ? failure.message : 'Could not create the experiment.');
      setPhase('');
    }
  };

  const judgingIndex = judgings.findIndex(j => j.value === judging);
  const narrow = useNarrow();
  return <>
    <FeatureBox className="feature-box" unsetHeight as="section" aria-label="Create experiment">
      <FeatureHeader className="feature-header" justifyContent="space-between" gap={3}>
        <Flex alignItems="center" gap={3} minW={0}>
          <ButtonText type="button" size="sm" px={0} onClick={requestClose} aria-label="Close"><XIcon boxSize={5} /></ButtonText>
          <FeatureHeaderTitle>Create a new Experiment</FeatureHeaderTitle>
        </Flex>
        <Flex gap={2}>
          <ButtonSecondary size="sm" aria-label="Standard editor" aria-pressed={editorMode === 'standard'} onClick={() => switchEditor('standard')}><FormIcon /></ButtonSecondary>
          <ButtonSecondary size="sm" aria-label="YAML editor" aria-pressed={editorMode === 'yaml'} onClick={() => switchEditor('yaml')}><CodeIcon boxSize={5} /></ButtonSecondary>
        </Flex>
      </FeatureHeader>
      <Text textStyle="sm" color="text.slightlyMuted" mb={4}>Set the goal and how researchers pursue it. Every researcher sees the goal text.</Text>
      {error && <Notice kind="danger">{error}</Notice>}
      <PageSplit>
        <Box flex="1" minW={0}>
        {editorMode === 'standard' ? <form id="create-experiment" onSubmit={event => void submit(false, event)} noValidate aria-label="Experiment form">
              <NumberedSection n={1} title="Goal and name" help="The whole brief. Every researcher sees this text.">
                <Flex flexDirection="column" gap={5}>
                <ComposedField label="Goal" required id={`${ids}-goal`}>
                          <Input asChild height="auto" py={2}><textarea id={`${ids}-goal`} rows={5} value={goal} onChange={event => setGoal(event.target.value)} placeholder="Describe what the researchers should achieve and how they will know they are done." autoFocus /></Input>
                        </ComposedField>
                        <ComposedField label="Name" required invalid={Boolean(nameError)} errorMessage={nameError} helperText={typedName ? 'Letters, numbers, dashes or underscores.' : 'Generated from the goal. Edit it to choose your own.'}>
                          <Input value={typedName || (goal.trim() ? name : '')} onChange={event => setTypedName(event.target.value)} placeholder="my-experiment" autoComplete="off" spellCheck={false} />
                        </ComposedField>
                </Flex>
              </NumberedSection>
              <NumberedSection n={2} title="Swarm" help="How many researchers pursue the goal, which model they use, and how the result is judged.">
                <Flex flexDirection="column" gap={5}>
                <Flex gap={4} flexWrap="wrap">
                          <ComposedField label="Researchers" flex="1" minW="160px" invalid={Boolean(agentsError)} errorMessage={agentsError} helperText="Each one gets its own Beam.">
                            <Input type="number" inputMode="numeric" min={1} max={32} value={agents} onChange={event => setAgents(event.target.value)} />
                          </ComposedField>
                          <ComposedField label="Deadline" flex="1" minW="160px" invalid={Boolean(deadlineError)} errorMessage={deadlineError} helperText="The swarm stops here at the latest.">
                            <Input value={deadline} onChange={event => setDeadline(event.target.value)} placeholder="20m" autoComplete="off" spellCheck={false} />
                          </ComposedField>
                        </Flex>
                        <ProviderModelFields models={catalog.models[primary] ?? []} pricedModels={catalog.budgetModels[primary] ?? []} budgeted={budgetEnabled} provider={primary} model={selectedModels[primary]} onProvider={setPrimary} onModel={value => setModelIDs(current => ({ ...current, [primary]: value }))} />
                        <Box role="group" aria-label="Fallback provider">
                          <Text textStyle="body2" fontWeight="medium" mb={2}>Fallback provider</Text>
                          <SlideTabs size="small" intent="neutral" fitContent tabs={[{ key: fallback, title: providerName[fallback] }, { key: 'none', title: 'None' }]} activeIndex={fallbackOn ? 0 : 1} onChange={index => setFallbackOn(index === 0)} />
                          <Text textStyle="sm" color="text.slightlyMuted" mt={2}>{fallbackOn ? `${providerName[fallback]} takes over if the primary provider process fails.` : 'Only the primary provider runs.'}</Text>
                          {fallbackOn && <Box mt={3}><ModelField label="Fallback model" model={selectedModels[fallback]} models={catalog.models[fallback] ?? []} pricedModels={catalog.budgetModels[fallback] ?? []} budgeted={budgetEnabled} onModel={value => setModelIDs(current => ({ ...current, [fallback]: value }))} /></Box>}
                        </Box>
                        <BudgetSettings enabled={budgetEnabled} onEnabledChange={setBudgetEnabled} amount={budgetAmount} onAmountChange={setBudgetAmount} researchers={agentCount} modelsError={modelsError} />
                        <Box role="group" aria-labelledby={`${ids}-judging`}>
                          <Text id={`${ids}-judging`} textStyle="body2" fontWeight="medium" mb={2}>How the result is judged</Text>
                          <SlideTabs size="medium" appearance="square" tabs={judgings.map(j => ({ key: j.value, title: narrow ? j.short : j.title }))} activeIndex={judgingIndex} onChange={index => setJudging(judgings[index].value)} />
                          <Text textStyle="sm" color="text.slightlyMuted" mt={2}>{judgings[judgingIndex].help}</Text>
                        </Box>
                        {automatic && <Flex flexDirection="column" gap={4} p={4} bg="levels.sunken" borderRadius="md">
                          <Box role="group" aria-labelledby={`${ids}-check`}>
                            <Text id={`${ids}-check`} textStyle="body2" fontWeight="medium" mb={2}>Check</Text>
                            <SlideTabs size="small" appearance="square" intent="neutral" fitContent tabs={checkTypes.map(c => ({ key: c.value, title: c.title }))} activeIndex={checkType === 'file' ? 0 : 1} onChange={index => setCheckType(checkTypes[index].value)} />
                          </Box>
                          {checkType === 'file'
                            ? <ComposedField label="Path" required invalid={Boolean(checkError)} errorMessage={checkError} helperText="Read on each researcher's Beam."><Input value={checkPath} onChange={event => setCheckPath(event.target.value)} autoComplete="off" spellCheck={false} /></ComposedField>
                            : <ComposedField label="URL" required invalid={Boolean(checkError)} errorMessage={checkError}><Input value={checkURL} onChange={event => setCheckURL(event.target.value)} placeholder="https://example.com/health" autoComplete="off" spellCheck={false} /></ComposedField>}
                          <ComposedField label="Must contain" helperText={checkType === 'file' ? 'Leave blank to accept any content.' : 'Leave blank to accept any successful response.'}>
                            <Input value={checkContains} onChange={event => setCheckContains(event.target.value)} autoComplete="off" />
                          </ComposedField>
                          <ComposedField label="Confirmations" invalid={Boolean(confirmError)} errorMessage={confirmError} helperText="How many researchers must pass the check." maxW="240px">
                            <Input type="number" inputMode="numeric" min={1} max={32} value={confirmations} onChange={event => setConfirmations(event.target.value)} />
                          </ComposedField>
                          {checkType === 'file' && !checkContains.trim() && <ToggleRow on={checkNonEmpty} onToggle={() => setCheckNonEmpty(v => !v)} title="The file must not be empty" />}
                          <ToggleRow on={stopOnPass} onToggle={() => setStopOnPass(v => !v)} title="Stop the swarm once the check passes" help="Otherwise researchers keep working until the deadline." />
                        </Flex>}
                </Flex>
              </NumberedSection>
              <NumberedSection n={3} title="Advanced options" help="Optional. Defaults match a typical swarm. Open only if you need to change them.">
                <Box>
                          <ButtonText type="button" size="sm" px={0} textTransform="none" aria-expanded={advanced} aria-controls={`${ids}-advanced`} onClick={() => setAdvanced(v => !v)}>
                            {advanced ? <CaretDownIcon boxSize={4} /> : <CaretRightIcon boxSize={4} />}Advanced options
                            {changed > 0 && <Text as="span" color="text.muted" fontWeight="regular">({changed} changed)</Text>}
                          </ButtonText>
                          <Box id={`${ids}-advanced`} hidden={!advanced} mt={2}>
                            <Option on={board} onToggle={() => setBoard(v => !v)} title="Shared board" help="Researchers post findings, questions and hand-offs where the others can read them." />
                            <Option on={sharedFiles} onToggle={() => setSharedFiles(v => !v)} title="Shared files" help="Files a researcher publishes are copied to the others. Off keeps them on each Beam." />
                            <Option on={workers} onToggle={() => setWorkers(v => !v)} title="Local workers" help="Each researcher may start helper processes on its own Beam.">
                              <Flex gap={3} flexWrap="wrap">
                                <ComposedField label="At a time" flex="1" minW="110px"><Input type="number" min={1} value={workerConcurrent} onChange={event => setWorkerConcurrent(event.target.value)} /></ComposedField>
                                <ComposedField label="In total" flex="1" minW="110px"><Input type="number" min={1} value={workerTotal} onChange={event => setWorkerTotal(event.target.value)} /></ComposedField>
                                <ComposedField label="Depth" flex="1" minW="110px"><Input type="number" min={1} value={workerDepth} onChange={event => setWorkerDepth(event.target.value)} /></ComposedField>
                                <ComposedField label="Timeout" flex="1" minW="110px" invalid={Boolean(workerTimeoutError)} errorMessage={workerTimeoutError}><Input value={workerTimeout} onChange={event => setWorkerTimeout(event.target.value)} /></ComposedField>
                              </Flex>
                            </Option>
                            <Option on={memory} onToggle={() => setMemory(v => !v)} title="Shared memory" help="Researchers read and write one memory that lasts across swarms of this experiment.">
                              <ComposedField label="Namespace" helperText="Leave blank to use the experiment name.">
                                <Input value={memoryNamespace} onChange={event => setMemoryNamespace(event.target.value)} autoComplete="off" spellCheck={false} />
                              </ComposedField>
                            </Option>
                            <Option on={network} onToggle={() => setNetwork(v => !v)} title="Network boundary" help="Tell researchers which domains are in scope.">
                              <Flex flexDirection="column" gap={3}>
                                <ComposedField label="Allowed domains" helperText="Comma or line separated. Leave blank for any.">
                                  <Input asChild height="auto" py={2}><textarea rows={2} value={allowedDomains} onChange={event => setAllowedDomains(event.target.value)} /></Input>
                                </ComposedField>
                                <ComposedField label="Denied domains">
                                  <Input asChild height="auto" py={2}><textarea rows={2} value={deniedDomains} onChange={event => setDeniedDomains(event.target.value)} /></Input>
                                </ComposedField>
                                <ToggleRow on={egress} onToggle={() => setEgress(v => !v)} title="Enforce on each Beam" help="Installs a firewall that blocks traffic outside the boundary. Off, researchers are only told the boundary." />
                              </Flex>
                            </Option>
                            <Option on={pace} onToggle={() => setPace(v => !v)} title="Turn limits" help="Cap how long each turn lasts or how many turns a researcher takes.">
                              <Flex gap={3} flexWrap="wrap">
                                <ComposedField label="Turn timeout" flex="1" minW="160px" invalid={Boolean(turnError)} errorMessage={turnError} helperText="Default 20m.">
                                  <Input value={turnTimeout} onChange={event => setTurnTimeout(event.target.value)} placeholder="20m" autoComplete="off" />
                                </ComposedField>
                                <ComposedField label="Rounds" flex="1" minW="160px" invalid={Boolean(roundsError)} errorMessage={roundsError} helperText="Blank runs until the deadline.">
                                  <Input type="number" min={1} value={maxRounds} onChange={event => setMaxRounds(event.target.value)} placeholder="No limit" />
                                </ComposedField>
                              </Flex>
                            </Option>
                            <Option on={setup} onToggle={() => setSetup(v => !v)} title="Setup file" help="Place a file on each researcher's Beam before work starts.">
                              <Flex flexDirection="column" gap={3}>
                                <ComposedField label="Path" required invalid={Boolean(setupError)} errorMessage={setupError}><Input value={setupPath} onChange={event => setSetupPath(event.target.value)} placeholder="/home/beams/swarm/work/brief.md" autoComplete="off" spellCheck={false} /></ComposedField>
                                <ComposedField label="Contents">
                                  <Input asChild height="auto" py={2}><textarea rows={4} value={setupContents} onChange={event => setSetupContents(event.target.value)} /></Input>
                                </ComposedField>
                              </Flex>
                            </Option>
                          </Box>
                        </Box>
              </NumberedSection>
      </form> : <Box minH="520px">
        <ExperimentYamlEditor value={yamlSource} onChange={value => { setYamlSource(value); setYamlTouched(true); }} />
      </Box>}
      <Flex gap={2} flexWrap="wrap" mt={5} mb={6} pt={4} borderTop="1px solid" borderColor="interactive.tonal.neutral.2">
        {editorMode === 'standard' ? <>
          <Button type="submit" form="create-experiment" disabled={!ready} aria-busy={phase === 'creating'}>{phase === 'creating' ? 'Creating…' : 'Create'}</Button>
          <Box as="span" title={launchBlocked} display="inline-flex">
            <Button fill="border" type="button" disabled={!ready || Boolean(launchBlocked)} aria-busy={phase === 'launching'} onClick={() => void submit(true)}><PlayIcon boxSize={4} />{phase === 'launching' ? 'Launching…' : 'Create and launch'}</Button>
          </Box>
          <ButtonSecondary onClick={requestClose}>Back</ButtonSecondary>
        </> : <>
          <Button type="button" disabled={!yamlReady} aria-busy={phase === 'creating'} onClick={() => void submitYAML(false)}>{phase === 'creating' ? 'Creating…' : 'Create'}</Button>
          <Box as="span" title={launchBlocked} display="inline-flex">
            <Button fill="border" type="button" disabled={!yamlReady || Boolean(launchBlocked)} aria-busy={phase === 'launching'} onClick={() => void submitYAML(true)}><PlayIcon boxSize={4} />{phase === 'launching' ? 'Launching…' : 'Create and launch'}</Button>
          </Box>
          <ButtonSecondary onClick={requestClose}>Back</ButtonSecondary>
        </>}
      </Flex>
        </Box>
        {guide && <InfoPanel role="region" aria-label="Page info">
          <Flex justifyContent="space-between" alignItems="center" mb={4}>
            <Text fontWeight="medium">Page info</Text>
            <ButtonText type="button" size="sm" px={0} aria-label="Close page info" onClick={() => setGuide(false)}><XIcon boxSize={5} /></ButtonText>
          </Flex>
          <Text fontWeight="medium" mb={2}>What is an experiment?</Text>
          <Text textStyle="sm" color="text.slightlyMuted" mb={4}>An experiment is a saved definition: the goal, the researchers that pursue it, and how the result is judged.</Text>
          <Text fontWeight="medium" mb={2}>When to use an experiment</Text>
          <Text textStyle="sm" color="text.slightlyMuted" mb={4}>Use one experiment when you want the same goal, researcher count, and judging rules across many swarms.</Text>
          <Text fontWeight="medium" mb={2}>Before you start</Text>
          <Box as="ul" pl={4} mb={4}>
            <Text as="li" textStyle="sm" color="text.slightlyMuted" mb={2}>A Teleport login that can launch swarms.</Text>
            <Text as="li" textStyle="sm" color="text.slightlyMuted">Beams available in the swarm pool.</Text>
          </Box>
          <Text fontWeight="medium" mb={2}>How a swarm uses it</Text>
          <Text textStyle="sm" color="text.slightlyMuted">Launch the experiment to start a swarm. Each researcher gets its own Beam and works until a check passes, the deadline ends, or you stop them.</Text>
        </InfoPanel>}
      </PageSplit>
    </FeatureBox>
  <ComposedDialog open={confirmingExit} onOpenChange={details => !details.open && setConfirmingExit(false)} contentProps={{ maxW: '620px' }}>
    <Dialog.Header><Dialog.Title>Are you sure you want to close the editor?</Dialog.Title></Dialog.Header>
    <Dialog.Body><Text>The experiment you are editing contains unsaved changes. If you close the editor, these changes will be lost.</Text></Dialog.Body>
    <Dialog.Footer>
      <Button intent="danger" onClick={onClose}>Discard Changes and Close</Button>
      <ButtonSecondary autoFocus onClick={() => setConfirmingExit(false)}>Keep Editing</ButtonSecondary>
    </Dialog.Footer>
  </ComposedDialog>
  </>;
}

function NumberedSection({ n, title, help, children }: { n: number; title: string; help?: string; children: ReactNode }) {
  return <Box mb={6}>
    <Flex gap={3} alignItems="flex-start" mb={3}>
      <SectionNumber aria-hidden="true">{n}</SectionNumber>
      <Box minW={0} pt="2px">
        <Text as="h2" textStyle="body2" fontWeight="medium">{title}</Text>
        {help && <Text textStyle="sm" color="text.slightlyMuted" mt={1}>{help}</Text>}
      </Box>
    </Flex>
    <Box pl="40px">{children}</Box>
  </Box>;
}

function FormIcon() {
  return <svg width={20} height={20} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth={1.5} aria-hidden="true"><rect x="4.5" y="5" width="15" height="14" rx="2" /><path d="M8 9h8M8 12h8M8 15h5" /></svg>;
}

const PageSplit = styled(Flex)`
  align-items: flex-start;
  gap: ${p => p.theme.space[6]}px;
  @media (max-width: 960px) { flex-direction: column; }
`;
const InfoPanel = styled.aside`
  box-sizing: border-box;
  width: 300px;
  flex: 0 0 300px;
  padding-left: ${p => p.theme.space[5]}px;
  border-left: 1px solid ${p => p.theme.colors.interactive.tonal.neutral[2]};
  @media (max-width: 960px) {
    width: 100%;
    flex-basis: auto;
    padding: ${p => p.theme.space[4]}px 0 0;
    border-left: 0;
    border-top: 1px solid ${p => p.theme.colors.interactive.tonal.neutral[2]};
  }
`;
const SectionNumber = styled.span`
  box-sizing: border-box;
  width: 28px;
  height: 28px;
  flex: 0 0 28px;
  display: inline-flex;
  align-items: center;
  justify-content: center;
  border-radius: 50%;
  line-height: 1;
  font-size: 14px;
  font-variant-numeric: tabular-nums;
  text-align: center;
  color: ${p => p.theme.colors.text.main};
  border: 1px solid ${p => p.theme.colors.text.slightlyMuted};
  background: transparent;
`;

function starterYAML(existing: string[], values?: {
  id?: string; goal?: string; agents?: number; deadline?: string;
  primary?: 'claude' | 'codex'; fallback?: 'claude' | 'codex';
  model?: string; fallbackModel?: string;
}) {
  const used = new Set(existing.map(name => name.toLowerCase()));
  let id = values?.id?.trim() || 'my-experiment';
  if (!values?.id) {
    for (let n = 2; used.has(id.toLowerCase()); n++) id = `my-experiment-${n}`;
  }
  const goal = values?.goal?.trim() || 'Describe what you want the researchers to achieve.';
  const primary = values?.primary || 'claude';
  const fallback = values?.fallback;
  const primaryModel = values?.model ? `\n    model: ${values.model}` : '';
  const fallbackBlock = fallback ? `\n  fallback:\n    - provider: ${fallback}${values?.fallbackModel ? `\n      model: ${values.fallbackModel}` : ''}` : '';
  const goalLines = goal.split('\n').map(line => `  ${line}`).join('\n');
  return `# One file. Put the whole brief in goal.
id: ${id}

goal: |
${goalLines}

research:
  diversity: soft
  communication: board
  artifacts: shared
  subagents:
    enabled: true
    max_concurrent: 3
    max_total: 12
    max_depth: 1
    timeout: 5m

runner:
  primary:
    provider: ${primary}${primaryModel}${fallbackBlock}

completion:
  confirmations: 1
  action: continue

limits:
  deadline: ${values?.deadline || '20m'}
  max_rounds: 0
  agents: ${values?.agents || 2}

review:
  required: true
`;
}

function splitList(raw: string) {
  return raw.split(/[\n,]/).map(part => part.trim()).filter(Boolean);
}

// ToggleRow is a Teleport toggle whose whole row, title and help included, is the label.
function ToggleRow({ on, onToggle, title, help }: { on: boolean; onToggle: () => void; title: string; help?: string }) {
  return <ComposedToggle isToggled={on} onToggle={onToggle} w="full" flexDirection="row-reverse" justifyContent="space-between" alignItems="flex-start" gap={4} label={<>
    <Text as="span" display="block">{title}</Text>
    {help && <Text as="span" display="block" textStyle="sm" color="text.slightlyMuted" mt="2px">{help}</Text>}
  </>} />;
}
function Option({ on, onToggle, title, help, children }: { on: boolean; onToggle: () => void; title: string; help: string; children?: ReactNode }) {
  return <Box py={3} borderTop="1px solid" borderColor="interactive.tonal.neutral.1">
    <ToggleRow on={on} onToggle={onToggle} title={title} help={help} />
    {on && children && <Box mt={3}>{children}</Box>}
  </Box>;
}
