import { Box, Flex, H2, Text } from '@gravitational/design-system';
import { useMemo, useState } from 'react';
import styled, { useTheme } from 'styled-components';
import { researcherColor } from './ActivityExplorer';
import { clock, communicationKinds, findingKinds, number } from './model';
import type { Message, Run } from './types';
import { ResourceSearch, Tabs } from './ui';

const acts: Record<string, { verb: string; hint: string }> = {
  ASK: { verb: 'asked', hint: 'Asked a named researcher a question' },
  ANSWER: { verb: 'answered', hint: 'Answered a question on the board' },
  REPLY: { verb: 'replied', hint: 'Replied on the board' },
  AGREE: { verb: 'agreed with', hint: 'Agreed with another researcher' },
  CHALLENGE: { verb: 'challenged', hint: 'Pushed back on a claim' },
  HANDOFF: { verb: 'handed work to', hint: 'Passed a task to another researcher' },
  BROADCAST: { verb: 'told everyone', hint: 'Posted for the whole swarm' },
  DISCOVERY: { verb: 'found', hint: 'Posted a finding the others can use' },
  HYPOTHESIS: { verb: 'proposed', hint: 'Offered an idea to test' },
  CANDIDATE: { verb: 'nominated', hint: 'Nominated a possible result' },
  CLAIM: { verb: 'claimed', hint: 'Claimed a result' },
  ALERT: { verb: 'flagged', hint: 'Raised a problem' },
  FAILED_ROUTE: { verb: 'could not reach', hint: 'A message did not reach its target' },
};

function aliasOf(raw?: string) {
  return (raw ?? '').replace(/^RESEARCHER-/i, '').trim();
}

function actOf(kind: string) {
  return acts[kind.toUpperCase()] ?? { verb: kind.toLowerCase().replaceAll('_', ' '), hint: kind };
}

export function Board({ run }: { run: Run }) {
  const [filter, setFilter] = useState(0);
  const [search, setSearch] = useState('');
  const [focus, setFocus] = useState<string>();
  const overview = run.overview ?? {};
  const conversations = (overview.questions ?? 0) + (overview.replies ?? 0) + (overview.challenges ?? 0) + (overview.handoffs ?? 0) + (overview.agreements ?? 0) + (overview.broadcasts ?? 0);
  const findings = (overview.discoveries ?? 0) + (overview.hypotheses ?? 0) + (overview.candidates ?? 0) + (overview.claims ?? 0);
  const matching = (run.messages ?? []).filter(message => {
    const kind = message.kind.toUpperCase();
    const actor = aliasOf(message.alias || message.from);
    const target = message.to ? aliasOf(message.to) : '';
    if (filter === 1 && !communicationKinds.has(kind)) return false;
    if (filter === 2 && !findingKinds.has(kind)) return false;
    if (focus && actor !== focus && target !== focus) return false;
    return `${message.alias} ${message.from} ${message.to ?? ''} ${message.kind} ${message.text}`.toLowerCase().includes(search.toLowerCase());
  }).slice().sort((a, b) => (Date.parse(a.utc) || 0) - (Date.parse(b.utc) || 0));
  const messages = matching.slice(-120);
  const researchers = useMemo(() => {
    const posted = messages.flatMap(message => [aliasOf(message.alias || message.from), message.to ? aliasOf(message.to) : '']).filter(Boolean);
    if (posted.length) return [...new Set(posted)];
    return (run.researchers ?? []).map(agent => agent.alias);
  }, [messages, run]);
  return <>
    <Flex alignItems="flex-start" justifyContent="space-between" gap={4} flexWrap="wrap" mb={3}>
      <Box maxW="720px">
        <H2 mb={1}>Board</H2>
        <Text textStyle="sm" color="text.slightlyMuted">Researchers post here so the others can read them. A named message is a question, answer, challenge or hand-off. A finding is something they want the swarm to know.</Text>
      </Box>
      <Text textStyle="sm" color="text.muted">Lifetime: {number(conversations)} peer posts · {number(findings)} findings</Text>
    </Flex>
    <ResourceSearch label="Search board" placeholder="Search for messages or researchers..." value={search} onChange={setSearch} />
    <Tabs id="board" values={['All', 'Conversation', 'Evidence']} active={filter} onChange={setFilter} />
    <BoardMap researchers={researchers} messages={messages} focus={focus} onFocus={setFocus} />
    <Text textStyle="xs" color="text.muted" mb={3}>Showing the latest {messages.length} matching posts from a {run.event_window?.shown ?? run.messages?.length ?? 0} message window. Click a researcher to keep only posts they sent or received.</Text>
    <Box id="board-panel" role="tabpanel">
      {messages.length === 0 ? <Text color="text.muted">No matching peer messages yet</Text> : <Thread>
        {messages.map(message => <Post key={message.id} message={message} />)}
      </Thread>}
    </Box>
  </>;
}

function BoardMap({ researchers, messages, focus, onFocus }: {
  researchers: string[];
  messages: Message[];
  focus?: string;
  onFocus: (alias?: string) => void;
}) {
  const theme = useTheme();
  const width = 720;
  const height = researchers.length > 10 ? 280 : 220;
  const cx = width / 2;
  const cy = height / 2;
  const radius = Math.min(width, height) / 2 - 36;
  const point = (alias: string) => {
    const i = researchers.indexOf(alias);
    const angle = (Math.PI * 2 * i) / Math.max(researchers.length, 1) - Math.PI / 2;
    return { x: cx + Math.cos(angle) * radius, y: cy + Math.sin(angle) * radius };
  };
  const links = messages.filter(message => message.to && aliasOf(message.to) !== aliasOf(message.alias || message.from)).slice(-24);
  if (!researchers.length) return null;
  return <MapWrap>
    <svg width="100%" height={height} viewBox={`0 0 ${width} ${height}`} role="img" aria-label="Who posted to whom on the shared board">
      <circle cx={cx} cy={cy} r={radius} fill="none" stroke={theme.colors.interactive.tonal.neutral[1]} strokeWidth={1} />
      {links.map(message => {
        const from = point(aliasOf(message.alias || message.from));
        const to = point(aliasOf(message.to));
        const mx = (from.x + to.x) / 2;
        const my = (from.y + to.y) / 2;
        const pull = 0.28;
        const qx = mx + (cx - mx) * pull;
        const qy = my + (cy - my) * pull;
        return <path key={message.id} d={`M ${from.x} ${from.y} Q ${qx} ${qy} ${to.x} ${to.y}`} fill="none" stroke={researcherColor(aliasOf(message.alias || message.from))} strokeWidth={1.5} opacity={0.55} />;
      })}
      {researchers.map(alias => {
        const { x, y } = point(alias);
        const on = focus === alias;
        return <g key={alias} style={{ cursor: 'pointer' }} onClick={() => onFocus(on ? undefined : alias)}>
          <title>{alias}</title>
          <circle cx={x} cy={y} r={on ? 11 : 8} fill={researcherColor(alias)} stroke={on ? theme.colors.text.main : theme.colors.levels.sunken} strokeWidth={on ? 2 : 1} />
          <text x={x} y={y + 22} textAnchor="middle" fill={theme.colors.text.slightlyMuted} fontSize={10}>{alias.length > 14 ? `${alias.slice(0, 12)}…` : alias}</text>
        </g>;
      })}
      <text x={cx} y={cy + 4} textAnchor="middle" fill={theme.colors.text.muted} fontSize={12}>Shared board</text>
    </svg>
  </MapWrap>;
}

function Post({ message }: { message: Message }) {
  const actor = aliasOf(message.alias || message.from);
  const target = message.to ? aliasOf(message.to) : '';
  const act = actOf(message.kind);
  const finding = findingKinds.has(message.kind.toUpperCase());
  return <PostCard $color={researcherColor(actor)} $finding={finding}>
    <Flex alignItems="baseline" justifyContent="space-between" gap={3} mb={1}>
      <Text textStyle="sm">
        <Text as="span" fontWeight="bold">{actor}</Text>
        {' '}{act.verb}{target ? <> <Text as="span" fontWeight="bold">{target}</Text></> : null}
      </Text>
      <Text textStyle="xs" color="text.muted" title={act.hint}><MonoTime>{clock(message.utc)}</MonoTime></Text>
    </Flex>
    <Text textStyle="sm" whiteSpace="pre-wrap" overflowWrap="anywhere">{message.text}</Text>
  </PostCard>;
}

const MapWrap = styled.div`
  background: ${p => p.theme.colors.levels.sunken};
  border: 1px solid ${p => p.theme.colors.interactive.tonal.neutral[2]};
  border-radius: ${p => p.theme.radii[2]}px;
  margin: 0 0 ${p => p.theme.space[3]}px;
  overflow: hidden;
`;
const Thread = styled.div`
  display: flex;
  flex-direction: column;
  gap: ${p => p.theme.space[2]}px;
`;
const PostCard = styled.article<{ $color: string; $finding: boolean }>`
  border: 1px solid ${p => p.theme.colors.interactive.tonal.neutral[2]};
  border-left: 3px solid ${p => p.$color};
  background: ${p => p.$finding ? p.theme.colors.levels.surface : 'transparent'};
  border-radius: ${p => p.theme.radii[2]}px;
  padding: ${p => p.theme.space[3]}px;
`;
const MonoTime = styled.span`
  font-family: ${p => p.theme.fonts.mono};
  font-size: 11px;
`;
