import { ArrowSquareOutIcon, Box, ButtonSecondary, ComposedPopover, Flex, Popover, Text } from '@gravitational/design-system';
import type { ReactNode } from 'react';
import type { Controller, Tone } from './types';
import { dateTime, relative } from './model';
import { ToneTag } from './ui';

const writeStates: Record<string, { label: string; tone: Tone }> = {
  allowed: { label: 'Accepting swarms', tone: 'success' },
  draining: { label: 'Handing over', tone: 'warning' },
  standby: { label: 'Standing by', tone: 'warning' },
  handed_off: { label: 'Handed off', tone: 'warning' },
  denied: { label: 'Laptop is not the store', tone: 'warning' },
  unknown: { label: 'Unavailable', tone: 'danger' },
};
const dotColor: Record<Tone, string> = {
  success: 'interactive.solid.success.default',
  warning: 'interactive.solid.alert.default',
  danger: 'interactive.solid.danger.default',
  info: 'interactive.solid.primary.default',
  neutral: 'text.muted',
};

// ControllerStatus is the top bar badge for the Beam that hosts this swarm.
// Details open on demand so the state never pushes page content down.
export function controllerView(c: Controller) {
  const onBeam = c.host === 'beam' && Boolean(c.beam);
  const state = writeStates[c.writes] ?? writeStates.unknown;
  const tone: Tone = !onBeam && c.writes === 'allowed' ? 'neutral' : state.tone;
  const name = onBeam ? c.beam! : c.writes === 'unknown' ? 'Swarm status' : 'Local swarm';
  return { onBeam, state, tone, name };
}

export function ControllerStatus({ controller: c, now }: { controller: Controller; now: number }) {
  const { onBeam, state, tone, name } = controllerView(c);
  const left = onBeam && c.remaining ? (c.remaining === 'expired' ? 'expired' : `${c.remaining} left`) : '';
  const elsewhere = otherOrigin(c.url);
  const facts: [string, ReactNode][] = [];
  if (c.expires) facts.push(['Beam expires', <>{relative(c.expires, now) || dateTime(c.expires)}<Text as="span" display="block" color="text.muted">{dateTime(c.expires)}</Text></>]);
  if (c.drain_at && c.writes === 'allowed') facts.push(['New swarms pause', relative(c.drain_at, now) || dateTime(c.drain_at)]);
  if (c.successor) facts.push(['Successor', c.successor]);
  if (c.error) facts.push(['Last error', c.error]);
  return <ComposedPopover placement="bottom-end" gutter={8} showArrow={false} contentProps={{ w: '340px', maxW: 'calc(100vw - 24px)' }} trigger={
    <ButtonSecondary size="sm" textTransform="none" fontWeight="regular" gap={2} aria-label={`Controller ${[name, left, state.label].filter(Boolean).join(', ')}`}>
      <Box as="span" w="8px" h="8px" borderRadius="full" bg={dotColor[tone]} flexShrink={0} aria-hidden="true" />
      <Box as="span" className="controller-name" fontWeight="medium">{name}</Box>
      {left && <Box as="span" color="text.slightlyMuted">{left}</Box>}
    </ButtonSecondary>
  }>
    <Popover.Header>{onBeam ? 'Controller Beam' : 'Swarm controller'}</Popover.Header>
    <Popover.Body pb={3}>
      <Flex alignItems="center" justifyContent="space-between" gap={2} mb={2}>
        <Text fontWeight="bold" overflowWrap="anywhere">{onBeam ? c.beam : name}</Text>
        <ToneTag tone={tone}>{onBeam ? state.label : c.writes === 'unknown' ? state.label : 'Not on a Beam'}</ToneTag>
      </Flex>
      <Text textStyle="sm" color="text.slightlyMuted">{c.detail}</Text>
      {facts.length > 0 && <Box as="dl" mt={3} display="grid" gridTemplateColumns="auto 1fr" columnGap={3} rowGap={1}>
        {facts.map(([label, value]) => <Box key={label} display="contents">
          <Text as="dt" textStyle="xs" color="text.muted" whiteSpace="nowrap">{label}</Text>
          <Text as="dd" m={0} textStyle="xs" overflowWrap="anywhere">{value}</Text>
        </Box>)}
      </Box>}
      {c.next && <Text mt={3} textStyle="sm">{c.next}</Text>}
    </Popover.Body>
    {elsewhere && <Popover.Footer>
      <ButtonSecondary asChild size="sm" textTransform="none" w="full"><a href={c.url} target="_blank" rel="noopener noreferrer">Open controller dashboard<ArrowSquareOutIcon boxSize={4} /></a></ButtonSecondary>
    </Popover.Footer>}
  </ComposedPopover>;
}

// The controller URL is only worth a link when it points somewhere else.
function otherOrigin(url?: string) {
  if (!url) return false;
  try { return new URL(url).origin !== window.location.origin; } catch { return false; }
}
