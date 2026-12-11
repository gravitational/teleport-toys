import { Box, ButtonSecondary, ButtonText, Flex, H3, Text, Tooltip } from '@gravitational/design-system';
import { useEffect, useState, type ReactNode } from 'react';
import styled from 'styled-components';
import type { LiveAttention, LiveCitation, LiveSummary, LiveSummaryUpdate, Run } from './types';
import { clock, costLabel, relative, usageLabel } from './model';
import { useNow } from './useNow';
import { postJSON, readJSON } from './useObserver';
import { budgetMoney } from './Budget';
import { Notice, Tag } from './ui';

// The closed sets the narrator enforces in internal/swarm/live_summary_packet.go.
const statusLabels: Record<string, string> = {
  starting: 'Starting', exploring: 'Exploring', converging: 'Converging', verifying: 'Verifying', stalled: 'Stalled',
  wrapping_up: 'Wrapping up', hold: 'On hold', stopped: 'Stopping', ended: 'Ended',
};
const signalLabels: Record<string, string> = { working: 'Working', waiting: 'Waiting', stuck: 'Stuck', finished: 'Finished', failed: 'Failed' };
const signalColors: Record<string, string> = {
  working: 'interactive.solid.success.default', stuck: 'interactive.solid.alert.default',
  failed: 'interactive.solid.danger.default', finished: 'interactive.solid.primary.default',
};
const findingLabels: Record<string, string> = { confirmed: 'Confirmed', claimed: 'Claimed', disputed: 'Disputed', dead_end: 'Dead end' };
const levelColors: Record<string, string> = {
  critical: 'interactive.solid.danger.default', warning: 'interactive.solid.alert.default', info: 'interactive.solid.accent.default',
};
const levelLabels: Record<string, string> = { critical: 'Critical', warning: 'Warning', info: 'Note' };
const sourceLabels: Record<string, string> = { board: 'Board post', journal: 'Run journal', activity: 'Researcher activity', operator: 'Operator blocker' };
const researchStages = new Set(['researching', 'collecting', 'cleaning_up']);
const writing = (r: LiveSummary) => ['starting', 'ok', 'error'].includes(r.status);
const plural = (n: number, word: string) => `${n} ${word}${n === 1 ? '' : 's'}`;

// Board posts and researcher actions newer than the update, counted the way
// the narrator counts new evidence.
export function newerEvents(run: Run, since?: string) {
  const t = Date.parse(since ?? '');
  if (!Number.isFinite(t)) return 0;
  const after = (utc?: string) => Date.parse(utc ?? '') > t;
  const posts = (run.messages ?? []).filter(m => after(m.utc) && !/^(JOIN|RUNNER_FAILOVER|RESEARCHER_|ROUND_)/i.test(m.kind)).length;
  return (run.researchers ?? []).reduce((n, a) => n + (a.activity ?? []).filter(e => /^(tool|output|failover|subagent_)/.test(e.kind) && after(e.utc)).length, posts);
}

function interval(seconds: number) {
  return seconds < 90 ? `${Math.round(seconds)} seconds` : `${Math.round(seconds / 60)} minutes`;
}

function freshness(run: Run, r: LiveSummary, now: number) {
  if (r.updating) return 'Updating now';
  if (r.status === 'error') {
    const retry = Date.parse(r.retry_at ?? '');
    return Number.isFinite(retry) && retry > now ? `Retrying ${relative(r.retry_at, now)}` : 'Retrying shortly';
  }
  if (r.status !== 'ok' || !r.latest) return '';
  const newer = newerEvents(run, r.latest.generated);
  if (!newer) return 'Up to date';
  const due = Math.round((Date.parse(r.latest.generated) + r.interval_seconds * 1000 - now) / 1000);
  return `${plural(newer, 'newer event')}, next update ${due <= 10 ? 'shortly' : `in about ${due < 90 ? `${Math.ceil(due / 5) * 5}s` : `${Math.round(due / 60)} min`}`}`;
}

function headerTag(r: LiveSummary) {
  if (r.status === 'paused') return 'Paused';
  if (r.status === 'unavailable') return 'Unavailable';
  if (r.status === 'stopped') return 'Stopped';
  if (!r.latest) return r.status === 'error' ? 'Failing' : 'Starting';
  return statusLabels[r.latest.status] ?? 'Live';
}

function spend(r: LiveSummary) {
  if (!r.usage?.attempts) return r.priced ? `${budgetMoney(r.budget_usd)} cap, nothing spent yet` : 'cost not estimated';
  if (!r.priced) return r.usage.reported_attempts ? `${usageLabel(r.usage)} tokens, cost not estimated` : 'usage not reported, cost not estimated';
  return `${costLabel(r.usage)} of ${budgetMoney(r.budget_usd)}`;
}

export function LiveSummaryCard({ run, onFinalSummary }: { run: Run; onFinalSummary?: () => void }) {
  const now = useNow();
  const record = run.live_summary;
  if (run.ended) return record?.latest ? <LastLiveSummary run={run} record={record} latest={record.latest} now={now} onFinalSummary={onFinalSummary} /> : null;
  if (!record) {
    if (run.experiment?.live_summary?.enabled === false) return <Text textStyle="xs" color="text.muted" mb={4}>Live summaries are off for this experiment.</Text>;
    return <Frame tag={<Tag>Waiting</Tag>}>
      <Text textStyle="sm" color="text.muted">{researchStages.has(run.stage?.key ?? '') ? 'Waiting for the first update.' : 'Live summaries start when research begins.'}</Text>
    </Frame>;
  }
  const latest = record.latest;
  const fresh = freshness(run, record, now);
  return <Frame tag={<Tag>{headerTag(record)}</Tag>} aside={<>
    {fresh && <Text textStyle="xs" color="text.muted" data-testid="live-summary-freshness">{fresh}</Text>}
    {writing(record) && <RefreshButton run={run} record={record} now={now} />}
  </>}>
    <Problem record={record} latest={latest} now={now} />
    {latest ? <UpdateBody update={latest} /> : record.status === 'starting' && <Text textStyle="sm" color="text.muted">
      {record.updating ? 'Writing the first update…' : `Waiting for the first update. Updates follow about every ${interval(record.interval_seconds)} while there is news.`}
    </Text>}
    <Footer run={run} record={record} latest={latest} now={now} />
  </Frame>;
}

function Frame({ tag, aside, children }: { tag: ReactNode; aside?: ReactNode; children: ReactNode }) {
  return <Box as="section" aria-label="Live summary" border="1px solid" borderColor="interactive.tonal.neutral.2" borderRadius="md" p={4} mb={4}>
    <Flex alignItems="center" justifyContent="space-between" gap={3} flexWrap="wrap" mb={3}>
      <Flex alignItems="center" gap={2}><H3>Live summary</H3>{tag}</Flex>
      {aside && <Flex alignItems="center" gap={3} flexWrap="wrap">{aside}</Flex>}
    </Flex>
    {children}
  </Box>;
}

function Problem({ record: r, latest, now }: { record: LiveSummary; latest?: LiveSummaryUpdate; now: number }) {
  const shown = latest ? ` Showing the update from ${relative(latest.generated, now)}.` : '';
  if (r.status === 'error') return <Notice kind="warning" title="The last update failed">{(r.detail || 'The model request failed.') + shown}</Notice>;
  if (r.status === 'paused') return <Notice kind="info" title="Live summaries are paused">{(r.detail || 'Paused for this run.') + shown}</Notice>;
  if (r.status === 'unavailable') return <Notice kind="warning" title="Live summaries are unavailable for this swarm">{r.detail || 'The controller has no inference endpoint.'}</Notice>;
  if (r.status === 'stopped') return <Notice kind="neutral">{(r.detail || 'Live summaries stopped.') + shown}</Notice>;
  return null;
}

function RefreshButton({ run, record, now }: { run: Run; record: LiveSummary; now: number }) {
  const [busy, setBusy] = useState(false);
  const [requested, setRequested] = useState<{ at: number; updated: string }>();
  const [error, setError] = useState('');
  const waiting = requested !== undefined && requested.updated === record.updated && now - requested.at < 60_000;
  const request = async () => {
    setBusy(true); setError('');
    try {
      await postJSON(`/api/runs/${encodeURIComponent(run.id)}/live-summary/refresh`, {});
      setRequested({ at: Date.now(), updated: record.updated });
    } catch (failure) {
      setError(failure instanceof Error ? failure.message : 'Could not request an update.');
    } finally {
      setBusy(false);
    }
  };
  return <>
    {error && <Text role="alert" textStyle="xs" color="interactive.solid.danger.default">{error}</Text>}
    <ButtonSecondary size="sm" disabled={busy || waiting || record.updating} aria-busy={busy} onClick={() => void request()}>
      {record.updating ? 'Updating…' : waiting ? 'Update requested' : 'Refresh now'}
    </ButtonSecondary>
  </>;
}

function UpdateBody({ update }: { update: LiveSummaryUpdate }) {
  return <>
    <Text textStyle="h2" aria-live="polite" mb={3}>{update.headline}</Text>
    {update.attention.length > 0 && <Box as="ul" listStyleType="none" p={0} m={0} mb={3} aria-label="Needs attention">{update.attention.map((a, i) => <Attention key={i} item={a} />)}</Box>}
    {update.since_last.length > 0 && <Part title="What changed">
      <Box as="ul" listStyleType="disc" pl={5} m={0}>{update.since_last.map((s, i) => <Text as="li" key={i} textStyle="sm" mb={1}>{s}</Text>)}</Box>
    </Part>}
    {update.researchers.length > 0 && <Part title="Researchers">
      <Box as="ul" listStyleType="none" p={0} m={0}>{update.researchers.map(r => <Row key={r.alias} evidence={r.evidence}>
        <Flex alignItems="center" gap={2} w={{ base: '100%', md: '200px' }} flexShrink={0}>
          <Box as="span" aria-hidden="true" w="8px" h="8px" borderRadius="full" flexShrink={0} bg={signalColors[r.signal] ?? 'interactive.tonal.neutral.2'} />
          <Text textStyle="sm" fontWeight="bold" overflowWrap="anywhere">{r.alias}</Text>
          <Text textStyle="xs" color="text.muted">{signalLabels[r.signal] ?? r.signal}</Text>
        </Flex>
        <Text textStyle="sm" flex="1" minW={0}>{r.focus}{r.filled && <Text as="span" color="text.muted"> (from recent activity)</Text>}</Text>
      </Row>)}</Box>
    </Part>}
    {update.findings.length > 0 && <Part title="Findings">
      <Box as="ul" listStyleType="none" p={0} m={0}>{update.findings.map((f, i) => <Row key={i} evidence={f.evidence}>
        <Box w={{ base: '100%', md: '200px' }} flexShrink={0}><Tag>{findingLabels[f.status] ?? f.status}</Tag></Box>
        <Box flex="1" minW={0}>
          <Text textStyle="sm">{f.text}</Text>
          {!!f.by?.length && <Text textStyle="xs" color="text.muted">From {f.by.join(', ')}</Text>}
        </Box>
      </Row>)}</Box>
    </Part>}
    {update.next && <Text textStyle="sm" mt={3}><Text as="span" fontWeight="bold">Watch for: </Text>{update.next}</Text>}
  </>;
}

function Part({ title, children }: { title: string; children: ReactNode }) {
  return <Box mt={3}><Text as="h4" textStyle="xs" color="text.muted" fontWeight="bold" textTransform="uppercase" letterSpacing="0.04em" m={0} mb={1}>{title}</Text>{children}</Box>;
}

function Row({ evidence, children }: { evidence?: LiveCitation[]; children: ReactNode }) {
  return <Flex as="li" gap={3} alignItems="flex-start" py={2} borderTop="1px solid" borderColor="interactive.tonal.neutral.1" flexWrap={{ base: 'wrap', md: 'nowrap' }}>
    {children}
    <Citations items={evidence} />
  </Flex>;
}

function Attention({ item }: { item: LiveAttention }) {
  return <Flex as="li" gap={3} alignItems="flex-start" flexWrap={{ base: 'wrap', md: 'nowrap' }} borderLeft="3px solid" borderColor={levelColors[item.level] ?? levelColors.info} bg="interactive.tonal.neutral.0" borderRadius="sm" px={3} py={2} mb={2}>
    <Text textStyle="sm" flex="1" minW={0}><Text as="span" fontWeight="bold">{levelLabels[item.level] ?? 'Note'}: </Text>{item.text}</Text>
    <Citations items={item.evidence} />
  </Flex>;
}

function Citations({ items = [] }: { items?: LiveCitation[] }) {
  if (!items.length) return null;
  return <Flex gap={1} flexWrap="wrap" justifyContent={{ base: 'flex-start', md: 'flex-end' }} w={{ base: '100%', md: 'auto' }} maxW={{ base: '100%', md: '40%' }} flexShrink={0}>
    {items.map(c => <Citation key={c.id} citation={c} />)}
  </Flex>;
}

const kindText = (kind?: string) => !kind ? '' : kind.startsWith('blocker:') ? 'blocker' : kind.toLowerCase().replace(/[_-]+/g, ' ');

function Citation({ citation: c }: { citation: LiveCitation }) {
  const label = [c.who || sourceLabels[c.source] || c.source, kindText(c.kind)].filter(Boolean).join(' ');
  const where = [sourceLabels[c.source] ?? c.source, c.who, c.kind, c.utc && `${clock(c.utc)} UTC`].filter(Boolean).join(' · ');
  return <Tooltip content={<Box maxW="360px"><Text textStyle="xs" fontWeight="bold">{where}</Text><Text textStyle="xs" whiteSpace="pre-wrap" overflowWrap="anywhere">{c.text}</Text></Box>}>
    <Chip type="button" aria-label={`Evidence: ${where}. ${c.text}`}>{label}</Chip>
  </Tooltip>;
}

const Chip = styled.button`
  display: inline-block;
  max-width: 200px;
  height: 20px;
  margin: 0;
  padding: 0 6px;
  border: 1px solid ${({ theme }) => theme.colors.interactive.tonal.neutral[2]};
  border-radius: ${({ theme }) => theme.radii[2]}px;
  background: ${({ theme }) => theme.colors.interactive.tonal.neutral[0]};
  color: ${({ theme }) => theme.colors.text.slightlyMuted};
  font: inherit;
  font-size: 11px;
  line-height: 18px;
  white-space: nowrap;
  overflow: hidden;
  text-overflow: ellipsis;
  cursor: help;
  &:hover { border-color: ${({ theme }) => theme.colors.text.muted}; }
  &:focus-visible { outline: 2px solid ${({ theme }) => theme.colors.brand}; outline-offset: 1px; }
`;

function Footer({ run, record, latest, now }: { run: Run; record: LiveSummary; latest?: LiveSummaryUpdate; now: number }) {
  const [open, setOpen] = useState(false);
  const facts = [
    record.model,
    latest && `updated ${relative(latest.generated, now)}`,
    latest?.evidence_through && `evidence to ${clock(latest.evidence_through)} UTC`,
    spend(record),
    plural(record.updates, 'update'),
  ].filter(Boolean).join(' · ');
  return <Box mt={4} pt={2} borderTop="1px solid" borderColor="interactive.tonal.neutral.1">
    <Flex alignItems="center" justifyContent="space-between" gap={3} flexWrap="wrap">
      <Text textStyle="xs" color="text.muted">{facts}</Text>
      {record.updates > 1 && <ButtonText size="sm" px={0} textTransform="none" aria-expanded={open} onClick={() => setOpen(!open)}>{open ? 'Hide earlier updates' : 'Earlier updates'}</ButtonText>}
    </Flex>
    {open && <EarlierUpdates run={run} current={latest?.sequence} />}
  </Box>;
}

function EarlierUpdates({ run, current }: { run: Run; current?: number }) {
  const [rows, setRows] = useState<LiveSummaryUpdate[]>();
  const [error, setError] = useState('');
  useEffect(() => {
    const controller = new AbortController();
    readJSON<{ history?: LiveSummaryUpdate[] }>(`/api/runs/${encodeURIComponent(run.id)}/live-summary`, controller.signal).then(v => {
      if (!controller.signal.aborted) { setRows(v.history ?? []); setError(''); }
    }).catch(failure => {
      if (!controller.signal.aborted) setError(failure instanceof Error ? failure.message : 'Could not load earlier updates.');
    });
    return () => controller.abort();
  }, [run.id, current]);
  if (error) return <Text role="alert" textStyle="xs" color="interactive.solid.danger.default" mt={2}>{error}</Text>;
  if (!rows) return <Text textStyle="xs" color="text.muted" mt={2}>Loading earlier updates…</Text>;
  const earlier = rows.filter(u => u.sequence !== current);
  if (!earlier.length) return <Text textStyle="xs" color="text.muted" mt={2}>No earlier updates.</Text>;
  return <Box as="ol" listStyleType="none" p={0} m={0} mt={2} aria-label="Earlier updates">
    {earlier.map(u => <Box as="li" key={u.sequence} py={2} borderTop="1px solid" borderColor="interactive.tonal.neutral.1">
      <Box as="details">
        <Box as="summary" cursor="pointer">
          <Text as="span" textStyle="xs" color="text.muted">{clock(u.generated)} UTC · {statusLabels[u.status] ?? u.status} · </Text>
          <Text as="span" textStyle="sm">{u.headline}</Text>
        </Box>
        <Box pl={4} mt={2}>
          {u.since_last.length > 0 && <Box as="ul" listStyleType="disc" pl={4} m={0} mb={2}>{u.since_last.map((s, i) => <Text as="li" key={i} textStyle="sm">{s}</Text>)}</Box>}
          {u.findings.map((f, i) => <Text key={i} textStyle="xs" color="text.slightlyMuted">{findingLabels[f.status] ?? f.status}: {f.text}</Text>)}
        </Box>
      </Box>
    </Box>)}
  </Box>;
}

function LastLiveSummary({ run, record, latest, now, onFinalSummary }: { run: Run; record: LiveSummary; latest: LiveSummaryUpdate; now: number; onFinalSummary?: () => void }) {
  return <Box as="details" border="1px solid" borderColor="interactive.tonal.neutral.2" borderRadius="md" p={3} mb={4} aria-label="Last live summary">
    <Box as="summary" cursor="pointer">
      <Text as="span" fontWeight="bold">Last live summary</Text>
      <Text as="span" textStyle="xs" color="text.muted"> · {latest.mode === 'closing' ? 'written as research ended' : `written ${relative(latest.generated, now)}`}</Text>
    </Box>
    <Box mt={3}>
      {onFinalSummary && <Text textStyle="sm" color="text.slightlyMuted" mb={3}>
        This is the narrator's last account while the swarm ran. The <ButtonText size="sm" px={0} textTransform="none" verticalAlign="baseline" onClick={onFinalSummary}>Final summary</ButtonText> tab has the full write-up.
      </Text>}
      <UpdateBody update={latest} />
      <Footer run={run} record={record} latest={latest} now={now} />
    </Box>
  </Box>;
}

// One line for tiles and lists: the headline when there is one, otherwise the
// state of the narrator.
export function LiveSummaryLine({ run }: { run: Run }) {
  const now = useNow();
  const record = run.live_summary;
  const latest = record?.latest;
  let note: string;
  if (!record) {
    if (run.experiment?.live_summary?.enabled === false || !researchStages.has(run.stage?.key ?? '')) return null;
    note = 'Waiting for the first live update.';
  } else if (record.status === 'unavailable') {
    note = 'Live summary unavailable.';
  } else if (latest) {
    note = `Live summary, ${relative(latest.generated, now)}${record.status === 'paused' ? ', paused' : record.status === 'error' ? ', retrying' : ''}`;
  } else {
    note = record.status === 'error' ? 'Live summary failed; retrying.' : record.status === 'paused' ? 'Live summary paused.' : 'Waiting for the first live update.';
  }
  return <Box mt={3} data-testid="live-summary-line">
    {latest && <Text textStyle="sm" lineClamp={2}>{latest.headline}</Text>}
    <Text textStyle="xs" color="text.muted" mt={latest ? 1 : 0}>{note}</Text>
  </Box>;
}
