import { Box, Flex, H3, Text } from '@gravitational/design-system';
import type { Budget, BudgetPolicy, SummaryPolicy } from './types';
import { Fields, State } from './ui';

export const budgetMoney = (value: number) => `$${value.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 4 })}`;

// Keep the original label for historical runs that used an early-stop threshold.
export const budgetStopLabel = (reason?: string) => reason === 'budget_exhausted' ? 'Budget reached' : reason === 'budget_almost_reached' ? 'Budget almost reached' : undefined;

function budgetIncomplete(b: Budget) {
  return Boolean(b.untracked_invocations || b.unmeasured_requests || (b.total_beams && (b.observed_beams ?? 0) < b.total_beams));
}

const budgetSpend = (b: Budget) => b.untracked_invocations && !b.requests && !b.estimated_usd ? 'Unknown' : budgetMoney(b.estimated_usd);
const budgetRemaining = (b: Budget) => b.untracked_invocations ? 'Unknown' : budgetMoney(b.remaining_usd);

export function BudgetCell({ budget: b, allowance, pending }: { budget?: Budget; allowance?: number; pending?: boolean }) {
  if (!b) return <Box>
    {allowance !== undefined && <Text textStyle="sm">{budgetMoney(allowance)} allowance</Text>}
    <Text textStyle="xs" color="text.muted">{pending || allowance !== undefined ? 'Awaiting usage' : 'No budget recorded'}</Text>
  </Box>;
  return <Box>
    <Text textStyle="sm">{budgetSpend(b)}{!b.uncapped && ` / ${budgetMoney(b.limit_usd)}`}</Text>
    <Text textStyle="xs" color="text.muted">{budgetIncomplete(b) ? 'Partial estimate' : 'Estimated spend'}{!b.uncapped && ` · ${budgetRemaining(b)} remaining`}</Text>
    {b.stop_reason && <Text textStyle="xs" color={budgetStopLabel(b.stop_reason) ? 'text.muted' : 'interactive.solid.alert.default'}>{budgetStopLabel(b.stop_reason) ?? 'Budget accounting stopped'}</Text>}
  </Box>;
}

export function BudgetOverview({ budget: b, policy, summary, live, researchers = 0 }: { budget?: Budget; policy?: BudgetPolicy; summary?: SummaryPolicy; live?: boolean; researchers?: number }) {
  if (!b && !policy) return null;
  const limit = b?.limit_usd ?? policy!.agent_budget_usd * researchers;
  const researchSpend = b ? Math.max(0, b.estimated_usd - (b.summary_estimated_usd ?? 0) - (b.live_summary_estimated_usd ?? 0)) : 0;
  const incomplete = b && budgetIncomplete(b);
  const stopped = Boolean(b?.stop_reason);
  const reached = budgetStopLabel(b?.stop_reason);
  const percent = b && limit > 0 ? Math.min(100, Math.max(0, researchSpend / limit * 100)) : 0;
  return <Box as="section" aria-label="Inference budget" border="1px solid" borderColor="interactive.tonal.neutral.2" borderRadius="md" p={3} mt={3} mb={4}>
    <Flex alignItems="center" justifyContent="space-between" gap={3} flexWrap="wrap" mb={2}>
      <H3>Inference budget</H3>
      <State value={incomplete || (stopped && !reached) ? 'blocked' : reached ? 'finished' : 'unknown'} label={stopped ? (reached ?? 'Accounting stopped') : incomplete ? 'Partial estimate' : b ? 'Estimated' : 'Awaiting usage'} />
    </Flex>
    <Box as="dl" display="grid" gridTemplateColumns={{ base: 'repeat(2,minmax(0,1fr))', lg: 'repeat(4,minmax(0,1fr))' }} gap={3} m={0}>
      {[
        ['Estimated spend', b ? budgetSpend(b) : 'Awaiting usage'],
        ...(!b?.uncapped ? [
          ['Research allowance', budgetMoney(limit)],
          [incomplete ? 'Recorded remaining' : 'Remaining', b ? budgetRemaining(b) : 'Awaiting usage'],
          ...(policy?.agent_budget_usd ? [['Per researcher', budgetMoney(policy.agent_budget_usd)]] : []),
        ] : []),
        ...(b?.summary_estimated_usd !== undefined ? [['Final summary spend', budgetMoney(b.summary_estimated_usd)]] : []),
        ...(b?.live_summary_estimated_usd !== undefined ? [['Live summary spend', budgetMoney(b.live_summary_estimated_usd)]] : []),
      ].map(([label, value]) => <Box key={label}><Text as="dt" textStyle="xs" color="text.muted">{label}</Text><Text as="dd" m={0} fontWeight="bold" textStyle="sm">{value}</Text></Box>)}
    </Box>
    {b && !b.uncapped && !(b.untracked_invocations && !b.requests && !b.estimated_usd) && <Box role="meter" aria-label="Estimated budget used" aria-valuemin={0} aria-valuemax={100} aria-valuenow={percent} aria-valuetext={`${budgetMoney(researchSpend)} research estimate of ${budgetMoney(limit)}`} h="6px" bg="interactive.tonal.neutral.2" borderRadius="sm" overflow="hidden" mt={3}>
      <Box h="100%" width={`${percent}%`} bg={incomplete || (stopped && !reached) ? 'interactive.solid.alert.default' : 'interactive.solid.primary.default'} />
    </Box>}
    <Text textStyle="xs" color="text.muted" mt={2}>{b?.uncapped ? 'Estimated inference cost at configured rates. Final summary has no dollar cap.' : 'Estimated inference cost at configured rates; requests in flight can exceed the allowance.'}</Text>
    {b?.total_beams !== undefined && <Text textStyle="xs" color="text.muted" mt={1}>Budget coverage: {b.observed_beams ?? 0}/{b.total_beams} Beams{incomplete ? ' · Totals may be incomplete.' : ''}</Text>}
    {!!b?.unmeasured_requests && <Text textStyle="xs" mt={1}>{b.unmeasured_requests} request{b.unmeasured_requests === 1 ? '' : 's'} without usable usage. Spend and remaining allowance are incomplete.</Text>}
    {!!b?.untracked_invocations && <Text textStyle="xs" mt={1}>{b.untracked_invocations} model invocation{b.untracked_invocations === 1 ? '' : 's'} without gateway accounting. Total spend and remaining allowance are unknown.</Text>}
    {(summary?.enabled || live || b?.live_summary_estimated_usd !== undefined) && <Text textStyle="xs" color="text.muted" mt={1}>
      {summary?.enabled && (live || b?.live_summary_estimated_usd !== undefined) ? 'Final and live summary spend are' : summary?.enabled ? 'Final summary spend is' : 'Live summary spend is'} additional to the research allowance.
    </Text>}
  </Box>;
}

export function BudgetPolicyDetail({ policy: p, summary, researchers = 0 }: { policy?: BudgetPolicy; summary?: SummaryPolicy; researchers?: number }) {
  if (!p) return <Text textStyle="sm" color="text.muted">No inference budget configured.</Text>;
  return <>
    <Fields items={[
      ['Research allowance', budgetMoney(p.agent_budget_usd * researchers)],
      ['Per researcher', budgetMoney(p.agent_budget_usd)],
      ['Final summary', summary?.enabled ? 'Additional spend' : 'Disabled'],
      ...(summary?.enabled ? [['Summary Beam', summary.master === 'first' ? 'First researcher' : summary.master] as [string, string]] : []),
    ]} />
    <Text textStyle="xs" color="text.muted">Best-effort inference estimates. Each Beam shares its allowance with its local workers. Unused allowances are not redistributed.</Text>
  </>;
}
