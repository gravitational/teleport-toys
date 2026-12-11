import { Box, ButtonSecondary, ButtonText, Flex, Text } from '@gravitational/design-system';
import { useEffect, useMemo, useRef, useState, type PointerEvent as ReactPointerEvent } from 'react';
import styled, { useTheme } from 'styled-components';
import { clock, communicationKinds, findingKinds } from './model';
import { useNow } from './useNow';
import type { Run } from './types';
import { Mono, ResourceSearch } from './ui';

export type TraceChannel = 'talk' | 'finding' | 'work' | 'worker' | 'supervisor' | 'operator' | 'blocker' | 'delivery';
export type TraceEvent = {
  id: string;
  t: number;
  utc: string;
  actor: string;
  channel: TraceChannel;
  kind: string;
  text: string;
  to?: string;
};

const researcherPalette = [
  '#4C9AFF', '#36B37E', '#FF8B00', '#8777D9', '#00B8D9', '#FF5630', '#FFC400', '#6554C0',
  '#00C7E6', '#FF7452', '#57D9A3', '#2684FF', '#E774BB', '#79E2F2', '#FFAB00', '#998DD9',
];

export function researcherColor(alias: string) {
  let hash = 2166136261;
  for (let i = 0; i < alias.length; i++) hash = Math.imul(hash ^ alias.charCodeAt(i), 16777619);
  return researcherPalette[Math.abs(hash) % researcherPalette.length];
}

export function aliasOf(raw?: string) {
  return (raw ?? '').replace(/^RESEARCHER-/i, '').trim();
}

function channelOf(kind: string, source: TraceChannel): TraceChannel {
  const key = kind.toUpperCase();
  if (communicationKinds.has(key)) return 'talk';
  if (findingKinds.has(key)) return 'finding';
  if (source === 'work' && (key === 'TOOL' || key === 'OUTPUT' || key === 'FAILOVER')) return 'work';
  return source;
}

export function collectTrace(run: Run): TraceEvent[] {
  const events: TraceEvent[] = [];
  const push = (event: Omit<TraceEvent, 't' | 'utc'> & { utc?: string }) => {
    const utc = event.utc ?? '';
    const t = Date.parse(utc);
    if (!Number.isFinite(t)) return;
    events.push({ ...event, utc, t });
  };
  for (const message of run.messages ?? []) {
    push({
      id: `board:${message.id}`,
      utc: message.utc,
      actor: aliasOf(message.alias || message.from),
      channel: channelOf(message.kind, 'talk'),
      kind: message.kind,
      text: message.text,
      to: message.to ? aliasOf(message.to) : undefined,
    });
  }
  for (const agent of run.researchers ?? []) {
    (agent.activity ?? []).forEach((event, i) => {
      push({
        id: `activity:${agent.alias}:${event.utc}:${event.kind}:${i}`,
        utc: event.utc,
        actor: agent.alias,
        channel: channelOf(event.kind, 'work'),
        kind: event.kind,
        text: event.text ?? '',
      });
    });
    (agent.subagents ?? []).forEach(worker => {
      push({
        id: `worker-start:${agent.alias}:${worker.id}`,
        utc: worker.started,
        actor: agent.alias,
        channel: 'worker',
        kind: 'worker_started',
        text: worker.task || worker.id,
      });
      push({
        id: `worker-end:${agent.alias}:${worker.id}`,
        utc: worker.finished || worker.started,
        actor: agent.alias,
        channel: 'worker',
        kind: worker.state || 'worker',
        text: worker.result || worker.error || worker.task || worker.id,
      });
    });
  }
  (run.journal ?? []).forEach((event, i) => {
    const actor = aliasOf(event.beam) || (event.kind === 'operator' ? 'operator' : 'supervisor');
    push({
      id: `journal:${event.utc}:${event.kind}:${i}`,
      utc: event.utc,
      actor,
      channel: event.kind === 'operator' ? 'operator' : 'supervisor',
      kind: event.kind,
      text: event.text ?? '',
    });
  });
  (run.blockers ?? []).forEach((blocker, i) => {
    push({
      id: `blocker:${blocker.id || i}`,
      utc: blocker.utc,
      actor: aliasOf(blocker.researcher) || 'swarm',
      channel: 'blocker',
      kind: blocker.blocker || 'blocker',
      text: blocker.note || '',
    });
  });
  (run.deliveries ?? []).forEach((delivery, i) => {
    push({
      id: `delivery:${delivery.sha256}:${delivery.to}:${i}`,
      utc: delivery.utc,
      actor: aliasOf(delivery.from),
      channel: 'delivery',
      kind: delivery.status,
      text: `${delivery.from} → ${delivery.to || 'peers'}`,
      to: delivery.to ? aliasOf(delivery.to) : undefined,
    });
  });
  return events.sort((a, b) => a.t - b.t || a.id.localeCompare(b.id));
}

const channels: { key: TraceChannel | 'all'; title: string }[] = [
  { key: 'all', title: 'All' },
  { key: 'talk', title: 'Talking' },
  { key: 'finding', title: 'Findings' },
  { key: 'work', title: 'Work' },
  { key: 'worker', title: 'Workers' },
  { key: 'supervisor', title: 'Supervisor' },
];

function spanOf(run: Run, events: TraceEvent[], now: number) {
  const start = Date.parse(run.started ?? '') || events[0]?.t || now;
  const end = Date.parse(run.ended ?? '') || Math.max(now, events.at(-1)?.t ?? now, start + 1000);
  return { start, end: end <= start ? start + 1000 : end };
}

function formatTick(ms: number, span: number) {
  const date = new Date(ms);
  return span >= 3_600_000
    ? date.toLocaleTimeString(undefined, { hour: '2-digit', minute: '2-digit' })
    : date.toISOString().slice(11, 19);
}

export function ActivityExplorer({ run }: { run: Run }) {
  // The time only moves a live run's right edge; every 10 s is enough.
  const now = useNow(10_000);
  const theme = useTheme();
  const host = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(960);
  const [query, setQuery] = useState('');
  const [channel, setChannel] = useState<TraceChannel | 'all'>('all');
  const [focus, setFocus] = useState<string>();
  const [range, setRange] = useState<{ start: number; end: number }>();
  const [draft, setDraft] = useState<{ start: number; end: number }>();
  const [hover, setHover] = useState<{ x: number; y: number; event: TraceEvent }>();
  const drag = useRef<{ origin: number; current: number } | null>(null);
  const events = useMemo(() => collectTrace(run), [run]);
  const { start, end } = useMemo(() => spanOf(run, events, now), [run, events, now]);
  useEffect(() => {
    const node = host.current;
    if (!node) return;
    const sync = () => setWidth(Math.max(320, node.clientWidth));
    sync();
    const observer = new ResizeObserver(sync);
    observer.observe(node);
    return () => observer.disconnect();
  }, []);

  const actors = useMemo(() => {
    const fromRun = (run.researchers ?? []).map(agent => agent.alias);
    const extra = events.map(event => event.actor).filter(actor => actor && actor !== 'supervisor' && actor !== 'operator' && actor !== 'swarm');
    return [...new Set([...fromRun, ...extra])];
  }, [run, events]);
  const actorRow = useMemo(() => new Map(actors.map((alias, i) => [alias, i])), [actors]);

  const scoped = useMemo(() => events.filter(event => {
    if (channel !== 'all' && event.channel !== channel) return false;
    if (focus && event.actor !== focus && event.to !== focus) return false;
    if (query && !`${event.actor} ${event.to ?? ''} ${event.kind} ${event.text}`.toLowerCase().includes(query.toLowerCase())) return false;
    return true;
  }), [events, channel, focus, query]);
  const streamEvents = useMemo(() => {
    const rows = range ? scoped.filter(event => event.t >= range.start && event.t <= range.end) : scoped;
    return rows.slice(-400).reverse();
  }, [scoped, range]);
  const byActor = useMemo(() => {
    const map = new Map<string, TraceEvent[]>();
    for (const event of scoped) {
      let list = map.get(event.actor);
      if (!list) { list = []; map.set(event.actor, list); }
      list.push(event);
      if (event.to && event.to !== event.actor) {
        let incoming = map.get(event.to);
        if (!incoming) { incoming = []; map.set(event.to, incoming); }
        incoming.push(event);
      }
    }
    return map;
  }, [scoped]);
  const talks = scoped.filter(event => event.channel === 'talk');

  const bins = Math.min(160, Math.max(48, Math.floor(width / 7)));
  const step = (end - start) / bins;
  const stacks = Array.from({ length: bins }, () => new Map<string, number>());
  for (const event of scoped) {
    const index = Math.min(bins - 1, Math.max(0, Math.floor((event.t - start) / step)));
    const key = event.actor || event.channel;
    stacks[index].set(key, (stacks[index].get(key) ?? 0) + 1);
  }
  const peak = Math.max(1, ...stacks.map(bin => [...bin.values()].reduce((sum, n) => sum + n, 0)));
  const chartH = 88;
  const laneH = actors.length > 14 ? 12 : 16;
  const labelW = 118;
  const plotW = Math.max(120, width - labelW);
  const xOf = (t: number) => ((t - start) / (end - start)) * plotW;
  const ticks = 6;
  const brush = draft ?? range;

  const onPlot = (event: ReactPointerEvent<SVGRectElement>) => {
    const box = event.currentTarget.getBoundingClientRect();
    if (!box.width) return start;
    const x = Math.min(box.width, Math.max(0, event.clientX - box.left));
    return start + (x / box.width) * (end - start);
  };
  const beginDrag = (event: ReactPointerEvent<SVGRectElement>) => {
    event.currentTarget.setPointerCapture(event.pointerId);
    const t = onPlot(event);
    drag.current = { origin: t, current: t };
    setDraft({ start: t, end: t });
  };
  const moveDrag = (event: ReactPointerEvent<SVGRectElement>) => {
    if (!drag.current) return;
    drag.current.current = onPlot(event);
    const a = drag.current.origin;
    const b = drag.current.current;
    setDraft({ start: Math.min(a, b), end: Math.max(a, b) });
  };
  const endDrag = () => {
    if (!drag.current) return;
    const span = Math.abs(drag.current.current - drag.current.origin);
    setRange(span < step ? undefined : { start: Math.min(drag.current.origin, drag.current.current), end: Math.max(drag.current.origin, drag.current.current) });
    setDraft(undefined);
    drag.current = null;
  };

  return <Explorer role="region" aria-label="Activity over time">
    <Flex justifyContent="space-between" alignItems="flex-start" gap={4} flexWrap="wrap" mb={3}>
      <Box>
        <Text fontWeight="medium">Activity over time</Text>
        <Text textStyle="sm" color="text.slightlyMuted">
          {scoped.length.toLocaleString()} events · {talks.length.toLocaleString()} talking · {actors.length} researchers
          {range ? ` · ${clock(new Date(range.start).toISOString())}–${clock(new Date(range.end).toISOString())}` : ''}
        </Text>
      </Box>
      <Flex gap={2} flexWrap="wrap">
        {channels.map(item => (
          <ButtonSecondary key={item.key} size="sm" textTransform="none" aria-pressed={channel === item.key} onClick={() => setChannel(item.key)}>{item.title}</ButtonSecondary>
        ))}
        <ButtonSecondary size="sm" textTransform="none" aria-pressed={!range} onClick={() => setRange(undefined)}>All time</ButtonSecondary>
        <ButtonSecondary size="sm" textTransform="none" aria-pressed={Boolean(range && end - range.start <= 60_000)} onClick={() => setRange({ start: Math.max(start, end - 60_000), end })}>Last minute</ButtonSecondary>
        {(range || focus) && <ButtonText size="sm" textTransform="none" onClick={() => { setRange(undefined); setDraft(undefined); setFocus(undefined); }}>Clear selection</ButtonText>}
      </Flex>
    </Flex>
    <ResourceSearch label="Search activity" placeholder="Search researchers, kinds, or message text..." value={query} onChange={setQuery} />
    <Flex gap={2} flexWrap="wrap" mb={3} aria-label="Researchers">
      {actors.map(alias => (
        <Chip key={alias} $on={focus === alias} $color={researcherColor(alias)} aria-pressed={focus === alias} onClick={() => setFocus(current => current === alias ? undefined : alias)} type="button">
          <Swatch style={{ background: researcherColor(alias) }} aria-hidden="true" />
          {alias}
        </Chip>
      ))}
    </Flex>
    <Box ref={host} bg="levels.sunken" borderRadius="md" px={2} py={2} mb={3} overflow="hidden">
      <svg width="100%" height={chartH + 22} viewBox={`0 0 ${width} ${chartH + 22}`} role="img" aria-label={`Event volume from ${formatTick(start, end - start)} to ${formatTick(end, end - start)}. ${scoped.length} events.`}>
        {Array.from({ length: 4 }, (_, i) => {
          const y = 4 + (chartH - 8) * (i / 3);
          return <line key={i} x1={labelW} x2={width} y1={y} y2={y} stroke={theme.colors.interactive.tonal.neutral[1]} strokeWidth={1} />;
        })}
        {stacks.map((bin, i) => {
          const x = labelW + (i / bins) * plotW;
          const w = Math.max(1, plotW / bins - 0.6);
          let y = chartH;
          const entries = [...bin.entries()].sort(([a], [b]) => a.localeCompare(b));
          return entries.map(([actor, count]) => {
            const h = (count / peak) * (chartH - 8);
            y -= h;
            return <rect key={`${i}:${actor}`} x={x} y={y} width={w} height={Math.max(1, h)} fill={researcherColor(actor)} />;
          });
        })}
        {brush && <rect x={labelW + xOf(brush.start)} y={2} width={Math.max(2, xOf(brush.end) - xOf(brush.start))} height={chartH} fill={theme.colors.brand} opacity={0.16} />}
        {Array.from({ length: ticks }, (_, i) => {
          const t = start + ((end - start) * i) / (ticks - 1);
          const x = labelW + (plotW * i) / (ticks - 1);
          return <text key={i} x={x} y={chartH + 16} fill={theme.colors.text.muted} fontSize={10} textAnchor={i === 0 ? 'start' : i === ticks - 1 ? 'end' : 'middle'}>{formatTick(t, end - start)}</text>;
        })}
        <rect x={labelW} y={0} width={plotW} height={chartH} fill="transparent" style={{ cursor: 'ew-resize', touchAction: 'none' }} onPointerDown={beginDrag} onPointerMove={moveDrag} onPointerUp={endDrag} onPointerCancel={endDrag} onLostPointerCapture={endDrag} />
      </svg>
      <LaneScroll>
        <svg width="100%" height={Math.max(laneH, actors.length * laneH + 4)} viewBox={`0 0 ${width} ${Math.max(laneH, actors.length * laneH + 4)}`} role="img" aria-label="Researcher activity lanes">
          {talks.filter(event => event.to).map(event => {
            const from = actorRow.get(event.actor);
            const to = actorRow.get(event.to!);
            if (from === undefined || to === undefined) return null;
            const x = labelW + xOf(event.t);
            return <line key={`link:${event.id}`} x1={x} x2={x} y1={2 + from * laneH + laneH / 2} y2={2 + to * laneH + laneH / 2} stroke={researcherColor(event.actor)} strokeWidth={1} opacity={0.35} pointerEvents="none" />;
          })}
          {actors.map((alias, row) => {
            const y = 2 + row * laneH;
            const color = researcherColor(alias);
            const marks = byActor.get(alias) ?? [];
            return <g key={alias}>
              {row % 2 === 0 && <rect x={0} y={y} width={width} height={laneH} fill={theme.colors.levels.surface} opacity={0.35} />}
              <text x={8} y={y + laneH / 2 + 3} fill={theme.colors.text.slightlyMuted} fontSize={10}>{alias}</text>
              <circle cx={labelW - 10} cy={y + laneH / 2} r={3} fill={color} />
              {marks.map(event => {
                const x = labelW + xOf(event.t);
                const talk = event.channel === 'talk';
                return <rect
                  key={`${alias}:${event.id}`}
                  x={x - (talk ? 2 : 1)}
                  y={y + (talk ? 2 : 4)}
                  width={talk ? 4 : 2}
                  height={talk ? laneH - 4 : laneH - 8}
                  rx={1}
                  fill={color}
                  opacity={event.to === alias && event.actor !== alias ? 0.55 : 1}
                  aria-label={`${clock(event.utc)} ${event.actor} ${event.kind} ${event.text}`.trim()}
                  onPointerEnter={pointer => setHover({ x: pointer.clientX, y: pointer.clientY, event })}
                  onPointerLeave={() => setHover(undefined)}
                />;
              })}
            </g>;
          })}
        </svg>
      </LaneScroll>
    </Box>
    {hover && <Tip style={{ left: hover.x + 12, top: hover.y + 12 }} role="tooltip">
      <Mono>{clock(hover.event.utc)}</Mono>
      <Text textStyle="sm" fontWeight="medium">{hover.event.actor}{hover.event.to ? ` → ${hover.event.to}` : ''}</Text>
      <Text textStyle="xs" color="text.slightlyMuted">{hover.event.kind}</Text>
      {hover.event.text && <Text textStyle="sm">{hover.event.text}</Text>}
    </Tip>}
    <Stream role="table" aria-label="Activity stream">
      <thead><tr><th>Time</th><th>Researcher</th><th>Kind</th><th>Detail</th></tr></thead>
    <tbody>
        {streamEvents.map(event => (
          <tr key={event.id}>
            <td><Mono>{clock(event.utc)}</Mono></td>
            <td>
              <Flex alignItems="center" gap={2}>
                <Dot $color={researcherColor(event.actor)} />
                <Text textStyle="sm">{event.actor}{event.to ? ` → ${event.to}` : ''}</Text>
              </Flex>
            </td>
            <td><Kind>{event.kind}</Kind></td>
            <td><Text textStyle="sm" whiteSpace="pre-wrap" overflowWrap="anywhere">{event.text || '—'}</Text></td>
          </tr>
        ))}
        {!streamEvents.length && <tr><td colSpan={4}><Text color="text.muted" textStyle="sm">No activity in this window yet.</Text></td></tr>}
      </tbody>
    </Stream>
    <Text textStyle="xs" color="text.muted" mt={2}>
      Showing {streamEvents.length} of {scoped.length} matching events. Use Last minute or drag the volume chart to isolate a time range. Talking is plotted as taller marks and vertical links between researchers.
    </Text>
  </Explorer>;
}

const Explorer = styled.section`
  margin: 0 0 ${p => p.theme.space[5]}px;
`;
const LaneScroll = styled.div`
  max-height: 280px;
  overflow: auto;
  border-top: 1px solid ${p => p.theme.colors.interactive.tonal.neutral[1]};
`;
const Chip = styled.button<{ $on: boolean; $color: string }>`
  display: inline-flex;
  align-items: center;
  gap: 6px;
  border: 1px solid ${p => p.$on ? p.$color : p.theme.colors.interactive.tonal.neutral[2]};
  background: ${p => p.$on ? p.theme.colors.levels.surface : 'transparent'};
  color: ${p => p.theme.colors.text.main};
  border-radius: 999px;
  padding: 2px 8px 2px 6px;
  font-size: 12px;
  cursor: pointer;
`;
const Swatch = styled.span`
  width: 8px; height: 8px; border-radius: 50%; display: inline-block;
`;
const Stream = styled.table`
  width: 100%;
  border-collapse: collapse;
  th, td { text-align: left; vertical-align: top; padding: 6px 8px; border-bottom: 1px solid ${p => p.theme.colors.interactive.tonal.neutral[1]}; }
  th { color: ${p => p.theme.colors.text.muted}; font-size: 11px; font-weight: 500; }
  td:nth-child(1) { width: 88px; white-space: nowrap; }
  td:nth-child(2) { width: 200px; }
  td:nth-child(3) { width: 140px; }
`;
const Kind = styled.span`
  font-size: 11px;
  letter-spacing: 0.02em;
  text-transform: uppercase;
  color: ${p => p.theme.colors.text.slightlyMuted};
`;
const Dot = styled.span<{ $color: string }>`
  width: 8px; height: 8px; border-radius: 50%; background: ${p => p.$color}; flex: 0 0 8px;
`;
const Tip = styled.div`
  position: fixed;
  z-index: 20;
  max-width: 360px;
  padding: 8px 10px;
  background: ${p => p.theme.colors.levels.surface};
  border: 1px solid ${p => p.theme.colors.interactive.tonal.neutral[2]};
  border-radius: 6px;
  pointer-events: none;
`;
