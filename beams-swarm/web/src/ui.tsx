import { Box, Button, ButtonSecondary, ButtonText, CaretDownIcon, CaretUpDownIcon, CaretUpIcon, ComposedAlert, ComposedDialog, Dialog, Flex, H2, P1, Text, Tooltip, ArrowSquareOutIcon } from '@gravitational/design-system';
import type { Column } from '@tanstack/react-table';
import { useEffect, useState, type ReactNode } from 'react';
import { Link } from 'react-router';
import styled, { css } from 'styled-components';
import { TabBox, TabText } from 'shared/components/UnifiedResources/TabPrimitives';
import { StyledInput, Wrapper, WrapperBackground } from 'teleport/components/ServersideSearchPanel/SearchPrimitives';
import { LoadingListItem } from 'shared/components/UnifiedResources/ListView/LoadingListItem';
import { ShimmerBox } from 'design/ShimmerBox';
import { FeatureBox, FeatureHeader } from 'teleport/components/Layout/Layout';
import type { Artifact, Cleanup, Outcome, Run, Stage, Tone } from './types';
import { fileHref, number, relative } from './model';

// Native Beams draws search with the same 4px corners as its buttons.
const squareCorners = css`&& { border-radius: ${p => p.theme.radii[2]}px; }`;

// Badges share Launch: size sm, 24px tall. Tag is the secondary mark.
// PrimaryTag matches the purple Launch button.
export function Tag({ children }: { children?: ReactNode }) {
  return <BadgeMark as="span" size="sm" textTransform="none">{children}</BadgeMark>;
}
export function PrimaryTag({ children }: { children?: ReactNode }) {
  return <PrimaryMark as="span" size="sm" textTransform="none">{children}</PrimaryMark>;
}
const badgeLock = css`
  && {
    pointer-events: none;
    cursor: default;
    height: 24px;
    min-height: 24px;
    max-height: 24px;
    box-sizing: border-box;
    line-height: 1;
  }
`;
const BadgeMark = styled(ButtonSecondary)`${badgeLock}`;
const PrimaryMark = styled(Button)`${badgeLock}`;

export function PlusCircleIcon() {
  return <svg width={24} height={24} viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth={1.5} strokeLinecap="round" aria-hidden="true"><circle cx={12} cy={12} r={9.25} /><path d="M8.25 12h7.5M12 8.25v7.5" /></svg>;
}

export function State({ value, label }: { value?: string; label?: string }) {
  const names: Record<string, string> = { deadline: 'Time limit reached', hold: 'Paused', available: 'Available', assigned: 'Assigned', reserved: 'Reserved', working: 'Working', tool: 'Using tool', starting: 'Starting', observed: 'Recent activity', stale: 'No recent activity', unreachable: 'Unreachable', finished: 'Finished', running: 'Running', stopped: 'Stopped', failed: 'Failed', expired: 'Expired', unknown: 'Unknown', blocked: 'Needs attention', pass: 'Passed' };
  const text = label || names[value ?? ''] || (value ? value.charAt(0).toUpperCase() + value.slice(1).replaceAll('_', ' ') : 'Not reported');
  return <Tag>{text}</Tag>;
}
export const toneColor: Record<Tone, string> = {
  success: 'interactive.solid.success.default',
  warning: 'interactive.solid.alert.default',
  danger: 'interactive.solid.danger.default',
  info: 'interactive.solid.primary.default',
  neutral: 'text.muted',
};
// Tone shows as the same dot the controller badge uses.
export function ToneTag({ tone = 'neutral', children }: { tone?: Tone; children: ReactNode }) {
  return <Tag><Box as="span" w="8px" h="8px" mr={2} borderRadius="full" bg={toneColor[tone]} flexShrink={0} aria-hidden="true" />{children}</Tag>;
}
export function OutcomeTag({ outcome }: { outcome?: Outcome }) {
  if (!outcome?.label) return <Tag>Not reported</Tag>;
  if (outcome.key === 'reviewed') return <Tag><ReviewedCheck />{outcome.label}</Tag>;
  return <ToneTag tone={outcome.tone}>{outcome.label}</ToneTag>;
}
function ReviewedCheck() {
  return <svg aria-label="Review acknowledged" role="img" width="12" height="12" viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="1.5" style={{ marginRight: 4 }}><rect x="1.5" y="1.5" width="13" height="13" rx="2" /><path d="m4 8 2.5 2.5L12 5" /></svg>;
}
// The retry schedule of swarm's automatic cleanup, while it is still trying.
export function CleanupSchedule({ cleanup, now }: { cleanup?: Cleanup; now: number }) {
  if (!cleanup?.attempts || cleanup.finished) return null;
  const next = Date.parse(cleanup.next_attempt ?? '');
  return <Text as="span" display="block" textStyle="xs" color="text.muted" mt={1}>
    {cleanup.attempts === 1 ? '1 attempt' : `${cleanup.attempts} attempts`} so far, the last {relative(cleanup.last_attempt, now) || 'at an unknown time'}.
    {Number.isFinite(next) && ` Next attempt ${next > now ? relative(cleanup.next_attempt, now) : 'shortly'}.`}
  </Text>;
}
// Where an open run is in its lifecycle: one segment per step.
export function StageSteps({ stage, held }: { stage: Stage; held?: boolean }) {
  return <Box aria-label={`Step ${stage.step} of ${stage.steps}: ${stage.label}`} role="group">
    <Flex gap={1} mb={1} aria-hidden="true">{Array.from({ length: stage.steps }, (_, i) => <Box key={i} flex={1} h="4px" borderRadius="sm" bg={i < stage.step ? (held ? 'interactive.solid.alert.default' : 'interactive.solid.primary.default') : 'interactive.tonal.neutral.2'} />)}</Flex>
    <Text textStyle="xs" color="text.slightlyMuted">Step {stage.step} of {stage.steps}: <Text as="span" fontWeight="bold" color="text.main">{stage.label}</Text>{held ? ' (on hold)' : ''}</Text>
  </Box>;
}
export function SortHeader<T>({ column, children }: { column: Column<T>; children: string }) {
  const sorted = column.getIsSorted();
  const Icon = sorted === 'asc' ? CaretUpIcon : sorted === 'desc' ? CaretDownIcon : CaretUpDownIcon;
  return <ButtonText size="sm" px={0} textTransform="none" onClick={column.getToggleSortingHandler()} aria-label={`Sort by ${children}`}>{children}<Icon boxSize={4} /></ButtonText>;
}
export function usePageTitle(title: string) {
  useEffect(() => { document.title = title === 'Swarms' ? title : `${title} | Swarms`; }, [title]);
}
export function NotFound({ title, children, to, label }: { title: string; children?: ReactNode; to: string; label: string }) {
  usePageTitle(title);
  return <Empty title={title} action={<ButtonSecondary asChild><Link to={to}>{label}</Link></ButtonSecondary>}>{children}</Empty>;
}
export function LoadingRows({ label = 'Loading resources', count = 8 }: { label?: string; count?: number }) {
  return <Box role="status" aria-label={label} aria-busy="true" minH={`${count * 58}px`} overflowX="hidden">{Array.from({ length: count }, (_, i) => <LoadingListItem key={i} />)}</Box>;
}
export function LoadingCards({ label, count = 4 }: { label: string; count?: number }) {
  return <Box role="status" aria-label={label} aria-busy="true">
    {Array.from({ length: count }, (_, i) => <Box key={i} mb={5} p={4} border="1px solid" borderColor="spotBackground.0" borderRadius="md">
      <ShimmerBox width="28%" height="16px" mb={3} />
      <ShimmerBox width="100%" height="12px" mb={2} />
      <ShimmerBox width="88%" height="12px" mb={2} />
      <ShimmerBox width="64%" height="12px" />
    </Box>)}
  </Box>;
}
export function LoadingRun() {
  return <FeatureBox className="feature-box" unsetHeight aria-busy="true" aria-label="Loading swarm" role="status">
    <FeatureHeader className="feature-header"><ShimmerBox width="260px" height="24px" /></FeatureHeader>
    <ShimmerBox width="70%" height="14px" mb={3} /><ShimmerBox width="40%" height="14px" mb={4} />
    <Flex gap={4} mb={4}>{[0, 1, 2, 3].map(i => <Box key={i} flex={1}><ShimmerBox width="70%" height="12px" mb={2} /><ShimmerBox width="80%" height="18px" /></Box>)}</Flex>
    <ShimmerBox width="65%" height="24px" mb={3} /><ShimmerBox width="100%" height="48px" mb={3} />
    <LoadingRows label="Loading researchers" />
  </FeatureBox>;
}
export function Tabs({ values, active, onChange, id }: { values: string[]; active: number; onChange: (index: number) => void; id: string }) {
  return <ResourceTabs role="tablist" aria-label={`${id} views`}>
    {values.map((title, i) => <TabBox as="button" type="button" key={`${id}-${i}`} id={`${id}-tab-${i}`} role="tab" selected={active === i} aria-selected={active === i} aria-controls={`${id}-panel`} tabIndex={active === i ? 0 : -1} onClick={() => onChange(i)} onKeyDown={event => {
      let next: number;
      if (event.key === 'ArrowRight') next = (i + 1) % values.length;
      else if (event.key === 'ArrowLeft') next = (i + values.length - 1) % values.length;
      else if (event.key === 'Home') next = 0;
      else if (event.key === 'End') next = values.length - 1;
      else return;
      event.preventDefault(); onChange(next);
      (event.currentTarget.parentElement?.children[next] as HTMLButtonElement | undefined)?.focus();
    }}><TabText as="span" selected={active === i}>{title}</TabText></TabBox>)}
  </ResourceTabs>;
}
export function ResourceSearch({ label, placeholder, value, onChange }: { label: string; placeholder: string; value: string; onChange: (value: string) => void }) {
  return <SearchSurface><SearchWrapper><StyledInput aria-label={label} placeholder={placeholder} value={value} onChange={event => onChange(event.target.value)} height="100%" style={{ paddingRight: 24 }} /></SearchWrapper></SearchSurface>;
}
export function Empty({ title, children, action }: { title: string; children?: ReactNode; action?: ReactNode }) {
  return <Box maxW="540px" mx="auto" my={10} p={{ base: 4, md: 10 }} bg="levels.surface" border="1px solid" borderColor="interactive.tonal.neutral.2" borderRadius="lg" textAlign="center">
    <H2 mb={2}>{title}</H2><P1 color="text.slightlyMuted">{children}</P1>{action && <Box mt={5}>{action}</Box>}
  </Box>;
}

export type NativeEmptyPane = {
  title?: string;
  text: ReactNode;
  action: ReactNode;
};

// Matches Teleport's public components/Empty/Empty.tsx layout: a centered
// surface card, large visual, two action panes and the vertical "or" divider.
export function NativeEmptyState({ title, icon, primary, secondary }: {
  title: string;
  icon?: ReactNode;
  primary: NativeEmptyPane;
  secondary?: NativeEmptyPane;
}) {
  return <Box p={{ base: 3, md: 8 }} pt={{ base: 4, md: 5 }} width="100%">
    <NativeEmptyCard $two={Boolean(secondary)}>
      <Box mb={secondary ? 4 : 2} textAlign="center">
        {icon && <Box mx="auto" mb={4} minH="92px" display="flex" alignItems="center" justifyContent="center">{icon}</Box>}
        <H2>{title}</H2>
      </Box>
      <Flex flexDirection={{ base: 'column', md: 'row' }}>
        <NativeEmptyPaneView pane={primary} />
        {secondary && <><NativeEmptyDivider><span>or</span></NativeEmptyDivider><NativeEmptyPaneView pane={secondary} /></>}
      </Flex>
    </NativeEmptyCard>
  </Box>;
}
function NativeEmptyPaneView({ pane }: { pane: NativeEmptyPane }) {
  return <Flex p={4} flex="1" textAlign="left" flexDirection="column">
    {pane.title && <H2 mb={1}>{pane.title}</H2>}
    <P1 color="text.slightlyMuted" mb={3}>{pane.text}</P1>
    <Box mt="auto">{pane.action}</Box>
  </Flex>;
}
const NativeEmptyCard = styled.div<{ $two: boolean }>`
  box-sizing: border-box;
  padding: ${p => p.theme.space[4]}px;
  max-width: ${p => p.$two ? '780px' : '390px'};
  min-width: 0;
  width: min(100%, ${p => p.$two ? '780px' : '390px'});
  margin: 0 auto;
  background: ${p => p.theme.colors.levels.surface};
  border: ${p => p.theme.borders[1]} ${p => p.theme.colors.interactive.tonal.neutral[2]};
  border-radius: 12px;
`;
const NativeEmptyDivider = styled.div`
  width: 48px;
  flex: 0 0 48px;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  color: ${p => p.theme.colors.text.muted};
  font-size: 14px;
  &::before, &::after {
    content: '';
    display: block;
    width: 1px;
    height: 54px;
    background: ${p => p.theme.colors.text.muted};
  }
  span { margin: ${p => p.theme.space[2]}px 0; }
  @media (max-width: 768px) {
    width: 100%; flex: 0 0 auto; height: 38px; flex-direction: row;
    &::before, &::after { width: 54px; height: 1px; }
    span { margin: 0 ${p => p.theme.space[2]}px; }
  }
`;
export function Notice({ children, kind = 'warning', title }: { children: ReactNode; kind?: 'warning' | 'danger' | 'info' | 'success' | 'neutral'; title?: ReactNode }) {
  return <ComposedAlert kind={kind} mb={4} title={title}>{children}</ComposedAlert>;
}
export const Surface = styled.div`
  background: ${({ theme }) => theme.colors.levels.surface};
  border: 1px solid ${({ theme }) => theme.colors.interactive.tonal.neutral[2]};
  border-radius: ${({ theme }) => theme.radii[2]}px;
  min-width: 0;
`;
export const TableSurface = styled(Surface)`
  background: transparent; border: 0; border-radius: 0;
  overflow-x: auto;
  table thead tr { background: transparent; }
  table tbody tr {
    height: 56px;
    &:hover { background: ${({ theme }) => theme.colors.levels.surface}; }
  }
  table th:last-child, table td:last-child { padding-right: ${({ theme }) => theme.space[4]}px; }
`;
export const Mono = styled.span`font-family: ${({ theme }) => theme.fonts.mono}; font-size: 12px; overflow-wrap: anywhere;`;
export const RunID = styled(Mono)`white-space: nowrap; overflow-wrap: normal;`;
export const Pre = styled.pre`
  font-family: ${({ theme }) => theme.fonts.mono};
  font-size: 12px; line-height: 1.65; white-space: pre-wrap; overflow-wrap: anywhere;
  background: ${({ theme }) => theme.colors.levels.sunken};
  padding: ${({ theme }) => theme.space[3]}px;
  border-radius: ${({ theme }) => theme.radii[2]}px;
  max-height: 360px; overflow: auto; margin: 0;
`;
export function Metrics({ items }: { items: { label: string; value: ReactNode; note?: string }[] }) {
  return <Box as="dl" display="grid" gridTemplateColumns={{ base: 'repeat(2,minmax(0,1fr))', lg: `repeat(${items.length},minmax(0,1fr))` }} gap={3} py={1} mt={0} mb={2} borderBottom="1px solid" borderColor="interactive.tonal.neutral.2">
    {items.map(item => <Box key={item.label} minW={0}>
      {item.note ? <Tooltip content={item.note}><Text as="dt" tabIndex={0} textStyle="xs" color="text.muted">{item.label}</Text></Tooltip> : <Text as="dt" textStyle="xs" color="text.muted">{item.label}</Text>}
      <Text as="dd" m={0} textStyle="sm" fontWeight="bold" overflowWrap="anywhere">{item.value}</Text>
    </Box>)}
  </Box>;
}
const ResourceTabs = styled.div`
  display: flex; gap: ${p => p.theme.space[4]}px;
  overflow-x: auto; min-height: 24px; margin-bottom: ${p => p.theme.space[3]}px;
  > button { flex-shrink: 0; padding: 0 0 2px; background: transparent; border-top: 0; border-left: 0; border-right: 0; }
  > button:focus-visible { outline: 2px solid ${p => p.theme.colors.brand}; outline-offset: -2px; }
`;
const SearchSurface = styled(WrapperBackground)`
  margin-bottom: ${p => p.theme.space[3]}px;
  flex-shrink: 0;
  &:focus-within { outline: 2px solid ${p => p.theme.colors.brand}; outline-offset: 2px; }
  ${squareCorners}
`;
const SearchWrapper = styled(Wrapper)`${squareCorners}`;
export function Fields({ items }: { items: [string, ReactNode][] }) {
  return <Box as="dl" display="grid" gridTemplateColumns="repeat(2,minmax(0,1fr))" gap={4} my={4}>
    {items.map(([label, value]) => <Box key={label}><Text as="dt" textStyle="xs" color="text.muted">{label}</Text><Text as="dd" m={0} mt={1} overflowWrap="anywhere">{value ?? 'Not reported'}</Text></Box>)}
  </Box>;
}
export function EvidenceLink({ run, file, onPreview }: { run: Run; file: Artifact; onPreview?: (file: Artifact) => void }) {
  return <Flex gap={2} alignItems="center" justifyContent="space-between" py={2}>
    {onPreview ? <Button fill="link" textTransform="none" height="auto" whiteSpace="normal" textAlign="left" px={0} onClick={() => onPreview(file)}>{file.name}</Button> :
      <Text asChild color="interactive.solid.primary.default"><a href={fileHref(run, file.name)} target="_blank" rel="noopener noreferrer">{file.name}</a></Text>}
    <Flex gap={2} alignItems="center" flexShrink={0}><Text textStyle="xs" color="text.muted">{number(file.bytes)} B</Text><Tooltip content="Open evidence file"><ButtonSecondary asChild aria-label={`Open ${file.name}`} size="sm"><a href={fileHref(run, file.name)} target="_blank" rel="noopener noreferrer"><ArrowSquareOutIcon boxSize={4} /></a></ButtonSecondary></Tooltip></Flex>
  </Flex>;
}
export function EvidencePreview({ run, file, onClose }: { run: Run; file: Artifact; onClose: () => void }) {
  const [text, setText] = useState('');
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(true);
  useEffect(() => {
    const controller = new AbortController();
    setText(''); setError(''); setLoading(true);
    void fetch(fileHref(run, file.name), { signal: controller.signal }).then(async response => {
      if (!response.ok) throw new Error(response.status === 413 ? 'This file exceeds the 1 MiB preview limit.' : `Could not load evidence (${response.status}).`);
      return response.text();
    }).then(text => { if (!controller.signal.aborted) setText(text); }).catch(error => {
      if (!controller.signal.aborted) setError(error instanceof Error ? error.message : 'Could not load evidence.');
    }).finally(() => { if (!controller.signal.aborted) setLoading(false); });
    return () => controller.abort();
  }, [run.id, file.name]);
  return <ComposedDialog open onOpenChange={details => !details.open && onClose()} contentProps={{ width: 'calc(100vw - 32px)', maxW: '800px' }}>
    <Dialog.Header><Dialog.Title>{file.name}</Dialog.Title></Dialog.Header>
    <Dialog.Body>{error ? <Notice kind="danger">{error}</Notice> : loading ? <Box role="status" aria-label="Loading evidence" aria-busy="true">{[0, 1, 2, 3].map(i => <ShimmerBox key={i} width={`${90 - i * 10}%`} height="14px" mb={3} />)}</Box> : <Pre>{text}</Pre>}</Dialog.Body>
    <Dialog.Footer><ButtonSecondary onClick={onClose}>Close</ButtonSecondary><Button asChild><a href={fileHref(run, file.name)} target="_blank" rel="noopener noreferrer">Open file</a></Button></Dialog.Footer>
    <Dialog.CloseTrigger />
  </ComposedDialog>;
}
