import { Box, ButtonSecondary, Flex, H2, H3, Text } from '@gravitational/design-system';
import type { Agent, Budget, Run, Usage, Worker } from './types';
import { activeRun, clock, costLabel, freshness, newResult, number, providerLabel, seconds, usageLabel } from './model';
import { EvidenceLink, Fields, Mono, Notice, Pre, State, Tag } from './ui';
import { BudgetOverview, budgetMoney, budgetStopLabel } from './Budget';

export function SummaryBeamBadge({ run, alias }: { run: Run; alias: string }) {
  if (run.summary?.master !== alias) return null;
  return <Tag>Summary Beam</Tag>;
}

export function ResearcherDetail({ run, agent, seen, now, onViewed }: { run: Run; agent?: Agent; seen: Record<string, string>; now: number; onViewed: (agent: Agent) => void }) {
  if (!agent) return <Text color="text.muted">Select a researcher to inspect its activity.</Text>;
  const e = agent.execution ?? {};
  const files = (run.artifacts ?? []).filter(file => file.name.startsWith(`${agent.alias}/`));
  const phase = e.phase || 'unknown';
  return <Box>
    <Flex alignItems="center" justifyContent="space-between" gap={3} mb={3}><H2>{agent.alias}</H2>{newResult(run, agent, seen) && <ButtonSecondary size="sm" onClick={() => onViewed(agent)}>Mark viewed</ButtonSecondary>}</Flex>
    <Flex gap={2} flexWrap="wrap"><SummaryBeamBadge run={run} alias={agent.alias} /><State value={phase} /><State value={freshness(agent, activeRun(run), now)} />{agent.score?.startsWith('pass') && <State value="pass" label="Check passed" />}</Flex>
    <BudgetOverview budget={agent.budget} />
    <Fields items={[
      ['Provider', providerLabel(agent.provider || e.provider)],
      [e.model_source === 'reported' ? 'Reported model' : 'Model', agent.model || 'Provider default'],
      ['Configured effort', agent.effort || 'Not reported'], ['Round', agent.round ?? 'Not reported'],
      ['CLI version', e.cli_version || 'Not reported'], ['Elapsed', seconds(e.elapsed_seconds)],
      ['Tool time', e.timing_complete ? seconds(e.tool_seconds) : 'Incomplete timing'],
      ['Response throughput', e.response_tps ? e.response_tps.toFixed(1) + ' output tokens/s' : 'Not reported'],
      ['Last request', e.last_request_tokens ? number(e.last_request_tokens) + ' tokens' : 'Not reported'],
      ['Conversation', e.session_mode || 'Not reported'],
      ['Observed at', agent.connection?.observed ? clock(agent.connection.observed) + ' UTC' : 'Not reported'],
      ['Activity source', e.source || 'Not reported'],
    ]} />
    {e.native_session && <Text textStyle="xs" color="text.muted" mb={3}>Native session <Mono>{e.native_session}</Mono></Text>}
    {agent.connection?.error && <Notice>{agent.connection.error}</Notice>}
    {e.event_gap && <Notice>The event stream has a gap. Timing is incomplete.</Notice>}
    <H3 mb={3}>Reported usage</H3><UsageDetail usage={agent.usage} />
    {agent.budget && <Box as="details" mb={5}><Text as="summary" cursor="pointer" textStyle="sm">Budget accounting details</Text><BudgetDetail budget={agent.budget} /></Box>}
    <Text textStyle="xs" color="text.muted" mb={5}>Root {usageLabel(agent.root_usage)} · local workers {usageLabel(agent.worker_usage)}. The aggregate includes both.</Text>
    <H3 mb={3}>Researcher report</H3><Pre>{agent.report || 'No report has been published yet.'}</Pre>
    {agent.report_truncated && <Box mt={3}><Notice>This report preview exceeds the size limit.</Notice></Box>}
    {agent.report_sha256 && <Hash value={agent.report_sha256} />}
    {!!agent.subagents?.length && <Box mt={5}><H3 mb={3}>Local workers ({agent.subagents.length})</H3>{agent.subagents.map(worker => <WorkerDetail key={worker.id} run={run} agent={agent} worker={worker} />)}</Box>}
    {!!files.length && <Box mt={5}><H3 mb={2}>Evidence files</H3>{files.map(file => <EvidenceLink key={file.name} run={run} file={file} />)}</Box>}
    <Box as="details" mt={5}><Box as="summary" cursor="pointer" mb={3}><H3 as="span">Activity timeline</H3></Box>
      {(agent.activity ?? []).slice(-30).reverse().map((event, i) => <Box key={`${event.utc}:${event.kind}:${i}`} borderTop="1px solid" borderColor="interactive.tonal.neutral.2" py={3}><Flex gap={3}><Text textStyle="xs" color="text.muted">{clock(event.utc)}</Text><Text textStyle="xs" fontWeight="bold">{event.kind}</Text></Flex><Text textStyle="sm" mt={1} whiteSpace="pre-wrap" overflowWrap="anywhere">{event.text}</Text></Box>)}
      {!agent.activity?.length && <Text color="text.muted">No activity yet.</Text>}
    </Box>
  </Box>;
}
export function UsageDetail({ usage: u }: { usage?: Usage }) {
  if (!u || (!u.reported_attempts && !u.reported)) return <Text color="text.muted" mb={3}>Token usage has not been reported.</Text>;
  return <>
    {u.partial_tokens && <Notice>Some token categories were not reported. Totals contain the available counts.</Notice>}
    <Fields items={[
      ['Tokens', usageLabel(u)], ['Reported cost', costLabel(u)],
      ['Prompt tokens', u.accounting_version === 2 ? number((u.input_tokens ?? 0) + (u.cache_read_tokens ?? 0) + (u.cache_write_tokens ?? 0)) : 'Legacy accounting'],
      ['Output tokens', number(u.output_tokens)], ['Cache read', number(u.cache_read_tokens)], ['Cache write', number(u.cache_write_tokens)],
      ['Token coverage', `${number(u.reported_attempts)} / ${number(u.attempts)} attempts`], ['Cost coverage', `${number(u.costed_attempts)} / ${number(u.attempts)} attempts`],
    ]} />
    {u.accounting_version !== 2 && <Notice kind="info">Earlier accounting: cache fields may overlap input. Recorded totals are preserved.</Notice>}
  </>;
}
export function BudgetDetail({ budget: b }: { budget: Budget }) {
  const usd = budgetMoney;
  return <>
    <Fields items={[
      ['Allowance', usd(b.limit_usd)], ['Estimated spend', b.untracked_invocations && !b.requests && !b.estimated_usd ? 'Unknown' : usd(b.estimated_usd)],
      ...(b.reserved_usd > 0 ? [['Reserved', usd(b.reserved_usd)] as [string, string]] : []),
      ...(b.uncertain_usd > 0 ? [['Uncertain charges', usd(b.uncertain_usd)] as [string, string]] : []),
      ['Remaining', b.untracked_invocations ? 'Unknown' : usd(b.remaining_usd)], ['Requests / denied', `${b.requests} / ${b.denied}`],
      ['In-flight requests', String(b.pending_requests ?? 0)], ['Unmeasured requests', String(b.unmeasured_requests ?? 0)],
      ...(b.untracked_invocations ? [['Untracked invocations', String(b.untracked_invocations)] as [string, string]] : []),
      ...(b.total_beams ? [['Budget coverage', `${b.observed_beams ?? 0} / ${b.total_beams} Beams`] as [string, string]] : []),
      ...(b.stop_reason ? [['Stop reason', budgetStopLabel(b.stop_reason) ?? b.stop_reason] as [string, string]] : []),
    ]} />
    <Text textStyle="xs" color="text.muted">Best-effort inference cost from reported usage at configured rates. In-flight requests can exceed the allowance. Missing usage is recorded as unmeasured.</Text>
    {!!b.unmeasured_requests && <Notice kind="info">Spend and remaining allowance are incomplete because some requests have no usable usage report.</Notice>}
    {!!b.untracked_invocations && <Notice kind="info">Model invocations were not recorded by the budget gateway. Total spend and remaining allowance are unknown; harness-reported costs are shown separately.</Notice>}
  </>;
}
function WorkerDetail({ run, agent, worker: w }: { run: Run; agent: Agent; worker: Worker }) {
  return <Box as="details" key={w.id} border="1px solid" borderColor="interactive.tonal.neutral.2" borderRadius="md" p={3} mb={3}>
    <Flex as="summary" gap={2} alignItems="center" flexWrap="wrap" cursor="pointer"><Text textStyle="sm" fontWeight="bold">{w.id}</Text><State value={w.state} /><Text textStyle="xs" color="text.muted">{providerLabel(w.provider)}</Text></Flex>
    <Text mt={3} whiteSpace="pre-wrap" overflowWrap="anywhere">{w.task}</Text>
    <Fields items={[
      ['Provider', providerLabel(w.provider)], ['Model', w.model || 'Provider default'], ['Configured effort', w.effort || 'Not reported'],
      ['Parent worker', w.parent_worker || agent.alias], ['Started', clock(w.started)],
      ['Elapsed', seconds(w.execution?.elapsed_seconds)], ['Tokens', usageLabel(w.usage)], ['Cost', costLabel(w.usage)],
    ]} />
    <Pre>{w.result || w.error || 'No result reported yet.'}</Pre>
    {w.result && <EvidenceLink run={run} file={{ name: `${agent.alias}/subagents/${w.id}/result.md`, bytes: new TextEncoder().encode(w.result).byteLength }} />}
    {w.result_sha256 && <Hash value={w.result_sha256} />}
  </Box>;
}
function Hash({ value }: { value: string }) {
  return <Text textStyle="xs" color="text.muted" mt={2} title={value}>Source SHA256 <Mono>{value.slice(0, 16)}</Mono></Text>;
}
