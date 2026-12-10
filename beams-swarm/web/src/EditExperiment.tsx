import { Box, Button, ButtonSecondary, ComposedCheckbox, ComposedDialog, ComposedField, Dialog, Flex, Input, Text } from '@gravitational/design-system';
import { useId, useState, type FormEvent } from 'react';
import { SlideTabs } from 'design/SlideTabs';
import type { ExperimentDetail, NativeRunner } from './types';
import { ProviderModelFields } from './ProviderModelFields';
import { Notice } from './ui';
import { BudgetSettings } from './BudgetSettings';
import { budgetMoney } from './Budget';
import { useModelCatalog } from './useModelCatalog';
import { ExperimentYamlEditor } from './ExperimentYamlEditor';

const durationPattern = /^(\d+(\.\d+)?(ns|us|µs|ms|s|m|h))+$/;

export function EditExperimentDialog({ detail, onClose, onSaved }: {
  detail: ExperimentDetail; onClose: () => void; onSaved: (value: ExperimentDetail) => void;
}) {
  const ids = useId();
  const [goal, setGoal] = useState(detail.goal ?? '');
  const [agents, setAgents] = useState(String(detail.agents || 2));
  const [deadline, setDeadline] = useState(detail.deadline);
  const [turnTimeout, setTurnTimeout] = useState(detail.turn_timeout ?? '');
  const [maxRounds, setMaxRounds] = useState(String(detail.max_rounds || 0));
  const initialPrimary = detail.runner?.primary ?? { provider: '', model: '' };
  const [primary, setPrimary] = useState<NativeRunner>({ ...initialPrimary, provider: initialPrimary.provider || 'claude' });
  const [fallback, setFallback] = useState(detail.runner?.fallback ?? []);
  const [budgetEnabled, setBudgetEnabled] = useState(Boolean(detail.research?.budget));
  const [budgetAmount, setBudgetAmount] = useState(String(detail.research?.budget?.agent_budget_usd ?? 5));
  const catalog = useModelCatalog(detail.name);
  const selectedPrimary = budgetEnabled && !primary.model && !primary.custom ? { ...primary, model: catalog.budgetModels[primary.provider]?.[0] ?? '' } : primary;
  const selectedFallback = fallback.map(p => budgetEnabled && !p.model && !p.custom ? { ...p, model: catalog.budgetModels[p.provider]?.[0] ?? '' } : p);
  const summary = detail.research?.final_summary;
  const live = detail.research?.live_summary;
  const [liveSummary, setLiveSummary] = useState(live?.enabled ?? true);
  const [error, setError] = useState('');
  const [saving, setSaving] = useState(false);
  const [editorMode, setEditorMode] = useState<'standard' | 'yaml'>('standard');
  const [yamlSource, setYamlSource] = useState('');
  const [yamlRevision, setYamlRevision] = useState('');
  const [yamlLoaded, setYamlLoaded] = useState(false);
  const [yamlDirty, setYamlDirty] = useState(false);
  const [confirmingExit, setConfirmingExit] = useState(false);
  const changed: Record<string, unknown> = {};
  if (goal !== (detail.goal ?? '')) changed.goal = goal;
  if (agents !== String(detail.agents || 2)) changed.agents = Number(agents);
  if (deadline !== detail.deadline) changed.deadline = deadline.trim();
  if (turnTimeout !== (detail.turn_timeout ?? '')) changed.turn_timeout = turnTimeout.trim();
  if (maxRounds !== String(detail.max_rounds || 0)) changed.max_rounds = Number(maxRounds);
  if (!selectedPrimary.custom && (selectedPrimary.provider !== (initialPrimary.provider || 'claude') || selectedPrimary.model !== initialPrimary.model)) changed.primary = { provider: selectedPrimary.provider, model: selectedPrimary.model.trim() };
  if (JSON.stringify(selectedFallback) !== JSON.stringify(detail.runner?.fallback ?? [])) changed.fallback = selectedFallback.map(p => ({ provider: p.provider, model: p.model.trim() }));
  if (budgetEnabled !== Boolean(detail.research?.budget)) changed.budget_enabled = budgetEnabled;
  if (budgetEnabled && Number(budgetAmount) !== detail.research?.budget?.agent_budget_usd) changed.budget = { agent_budget_usd: Number(budgetAmount) };
  if (liveSummary !== (live?.enabled ?? true)) changed.live_summary = liveSummary;
  const positiveDuration = (value: string) => durationPattern.test(value.trim()) && /[1-9]/.test(value);
  const agentsError = !Number.isInteger(Number(agents)) || Number(agents) < 1 || Number(agents) > 32 ? 'Choose between 1 and 32 researchers.' : '';
  const deadlineError = !positiveDuration(deadline) ? 'Use a positive duration such as 3m or 1h.' : '';
  const turnError = turnTimeout.trim() && !positiveDuration(turnTimeout) ? 'Use a positive duration, or leave blank for the default.' : '';
  const roundsError = !maxRounds.trim() || !Number.isInteger(Number(maxRounds)) || Number(maxRounds) < 0 ? 'Use a whole number; 0 runs until the deadline.' : '';
  const budgetError = budgetEnabled && (!Number.isFinite(Number(budgetAmount)) || Number(budgetAmount) < 0.000001 || Number(budgetAmount) > 1e6);
  const modelsError = budgetEnabled ? catalog.error || ([selectedPrimary, ...selectedFallback].some(p => p.custom || !catalog.budgetModels[p.provider]?.includes(p.model)) ? 'Choose a configured model for each provider. Budgeting does not support custom runners.' : '') : '';
  const ready = Boolean(detail.revision && goal.trim()) && !agentsError && !deadlineError && !turnError && !roundsError && !budgetError && !modelsError && Object.keys(changed).length > 0 && !saving;
  const save = async (event: FormEvent) => {
    event.preventDefault();
    if (!ready) return;
    setSaving(true); setError('');
    try {
      const response = await fetch(`/api/experiments/${encodeURIComponent(detail.name)}`, { method: 'PATCH', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ revision: detail.revision, ...changed }) });
      if (!response.ok) throw new Error((await response.text()).trim() || `Could not save the experiment (${response.status}).`);
      onSaved(await response.json() as ExperimentDetail);
    } catch (failure) {
      setError(failure instanceof Error ? failure.message : 'Could not save the experiment.'); setSaving(false);
    }
  };
  const loadYaml = async () => {
    if (yamlLoaded) return true;
    setSaving(true); setError('');
    try {
      const response = await fetch(`/api/experiments/${encodeURIComponent(detail.name)}/yaml`);
      if (!response.ok) throw new Error((await response.text()).trim() || `Could not load experiment YAML (${response.status}).`);
      const source = await response.json() as { revision: string; yaml: string };
      setYamlSource(source.yaml);
      setYamlRevision(source.revision);
      setYamlLoaded(true);
      setYamlDirty(false);
      return true;
    } catch (failure) {
      setError(failure instanceof Error ? failure.message : 'Could not load experiment YAML.');
      return false;
    } finally {
      setSaving(false);
    }
  };
  const switchEditor = async (next: 'standard' | 'yaml') => {
    if (next === editorMode) return;
    if (next === 'yaml' && !(await loadYaml())) return;
    setEditorMode(next);
    setError('');
  };
  const saveYaml = async () => {
    if (!yamlLoaded || !yamlDirty || saving) return;
    setSaving(true); setError('');
    try {
      const response = await fetch(`/api/experiments/${encodeURIComponent(detail.name)}/yaml`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ revision: yamlRevision, yaml: yamlSource }),
      });
      if (!response.ok) throw new Error((await response.text()).trim() || `Could not save experiment YAML (${response.status}).`);
      const saved = await response.json() as { revision: string; yaml: string };
      setYamlRevision(saved.revision);
      setYamlSource(saved.yaml);
      setYamlDirty(false);
      const detailResponse = await fetch(`/api/experiments/${encodeURIComponent(detail.name)}`);
      if (!detailResponse.ok) throw new Error((await detailResponse.text()).trim() || 'Experiment was saved, but the refreshed definition could not be loaded.');
      onSaved(await detailResponse.json() as ExperimentDetail);
    } catch (failure) {
      setError(failure instanceof Error ? failure.message : 'Could not save experiment YAML.');
      setSaving(false);
    }
  };
  const requestClose = () => {
    if ((editorMode === 'yaml' ? yamlDirty : Object.keys(changed).length > 0) && !saving) {
      setConfirmingExit(true);
      return;
    }
    onClose();
  };
  return <>
  <ComposedDialog open onOpenChange={event => !event.open && !saving && requestClose()} contentProps={{ 'aria-label': 'Edit experiment', maxW: editorMode === 'yaml' ? '980px' : '760px', maxH: 'calc(100dvh - 48px)', display: 'flex', flexDirection: 'column', overflow: 'hidden' }}>
    <Dialog.Header flexShrink={0}>
      <Flex alignItems="center" justifyContent="space-between" gap={4} width="100%">
        <Dialog.Title>Edit Experiment {detail.id}</Dialog.Title>
        <SlideTabs
          appearance="round"
          size="small"
          fitContent
          activeIndex={editorMode === 'standard' ? 0 : 1}
          disabled={saving}
          onChange={index => void switchEditor(index === 0 ? 'standard' : 'yaml')}
          tabs={[
            { key: 'standard', title: 'Form', controls: 'edit-experiment' },
            { key: 'yaml', title: 'YAML', controls: `${ids}-yaml` },
          ]}
        />
      </Flex>
    </Dialog.Header>
    <Dialog.Body overflowY="auto" minH={0} flex="1">
      {error && <Notice kind="danger">{error}</Notice>}
      {editorMode === 'standard' ? <>
      <Text textStyle="sm" color="text.slightlyMuted" mb={4}>Changes to {detail.id} apply to future launches. Running swarms keep their saved settings.</Text>
      <Flex asChild flexDirection="column" gap={5}><form id="edit-experiment" onSubmit={event => void save(event)} noValidate role="tabpanel" aria-label="Experiment form">
        <ComposedField label="Goal" required id={`${ids}-goal`}><Input asChild height="auto" py={2}><textarea id={`${ids}-goal`} rows={5} value={goal} onChange={event => setGoal(event.target.value)} autoFocus /></Input></ComposedField>
        <Flex gap={4} flexWrap="wrap">
          <ComposedField label="Researchers" flex="1" minW="160px" invalid={Boolean(agentsError)} errorMessage={agentsError}><Input type="number" min={1} max={32} value={agents} onChange={event => setAgents(event.target.value)} /></ComposedField>
          <ComposedField label="Deadline" flex="1" minW="160px" invalid={Boolean(deadlineError)} errorMessage={deadlineError}><Input value={deadline} onChange={event => setDeadline(event.target.value)} /></ComposedField>
        </Flex>
        <ProviderModelFields models={catalog.models[primary.provider] ?? []} pricedModels={catalog.budgetModels[primary.provider] ?? []} budgeted={budgetEnabled} provider={primary.provider} model={selectedPrimary.model} custom={primary.custom} onProvider={provider => setPrimary(current => ({ ...current, provider, model: '' }))} onModel={model => setPrimary(current => ({ ...current, model }))} />
        {selectedFallback.map((p, index) => <ProviderModelFields key={index} models={catalog.models[p.provider] ?? []} pricedModels={catalog.budgetModels[p.provider] ?? []} budgeted={budgetEnabled} provider={p.provider} model={p.model} custom={p.custom} title={fallback.length === 1 ? 'Fallback provider' : `Fallback provider ${index + 1}`} modelLabel={fallback.length === 1 ? 'Fallback model' : `Fallback model ${index + 1}`} onProvider={provider => setFallback(current => current.map((item, i) => i === index ? { ...item, provider, model: '' } : item))} onModel={model => setFallback(current => current.map((item, i) => i === index ? { ...item, model } : item))} />)}
        <Flex gap={4} flexWrap="wrap">
          <ComposedField label="Turn timeout" flex="1" minW="160px" helperText="Blank uses the default." invalid={Boolean(turnError)} errorMessage={turnError}><Input value={turnTimeout} onChange={event => setTurnTimeout(event.target.value)} /></ComposedField>
          <ComposedField label="Maximum rounds" flex="1" minW="160px" helperText="0 runs until the deadline." invalid={Boolean(roundsError)} errorMessage={roundsError}><Input type="number" min={0} value={maxRounds} onChange={event => setMaxRounds(event.target.value)} /></ComposedField>
        </Flex>
        <BudgetSettings enabled={budgetEnabled} onEnabledChange={setBudgetEnabled} amount={budgetAmount} onAmountChange={setBudgetAmount} researchers={Number(agents)} modelsError={modelsError} summary={summary?.enabled} />
        <Box borderTop="1px solid" borderColor="interactive.tonal.neutral.1" pt={4}>
          <ComposedCheckbox checked={liveSummary} onCheckedChange={event => setLiveSummary(event.checked === true)} label="Live summary while running" />
          <Text textStyle="xs" color="text.muted" mt={2}>
            The controller asks {live?.model || 'a model'} to describe what the swarm is doing{live?.interval ? `, about every ${live.interval} while there is news` : ''}{live?.budget_usd ? `, up to ${budgetMoney(live.budget_usd)} per swarm` : ''}. This spend is additional to the research allowance.
          </Text>
        </Box>
      </form></Flex></> : <Box role="tabpanel" id={`${ids}-yaml`} minH="520px">
        {yamlLoaded ? <ExperimentYamlEditor value={yamlSource} onChange={value => { setYamlSource(value); setYamlDirty(true); }} /> : <Text color="text.muted">Loading experiment YAML…</Text>}
      </Box>}
    </Dialog.Body>
    <Dialog.Footer flexShrink={0}>
      <ButtonSecondary disabled={saving} onClick={requestClose}>Cancel</ButtonSecondary>
      {editorMode === 'standard'
        ? <Button type="submit" form="edit-experiment" disabled={!ready} aria-busy={saving}>{saving ? 'Saving…' : 'Save changes'}</Button>
        : <Button type="button" disabled={!yamlLoaded || !yamlDirty || saving} aria-busy={saving} onClick={() => void saveYaml()}>{saving ? 'Saving…' : 'Save changes'}</Button>}
    </Dialog.Footer>
    <Dialog.CloseTrigger />
  </ComposedDialog>
  <ComposedDialog open={confirmingExit} onOpenChange={event => !event.open && setConfirmingExit(false)} contentProps={{ maxW: '620px' }}>
    <Dialog.Header><Dialog.Title>Are you sure you want to close the editor?</Dialog.Title></Dialog.Header>
    <Dialog.Body><Text>The experiment you are editing contains unsaved changes. If you close the editor, these changes will be lost.</Text></Dialog.Body>
    <Dialog.Footer><Button intent="danger" onClick={onClose}>Discard Changes and Close</Button><ButtonSecondary autoFocus onClick={() => setConfirmingExit(false)}>Keep Editing</ButtonSecondary></Dialog.Footer>
  </ComposedDialog>
  </>;
}
