import { ArrowClockwiseIcon, Box, ButtonSecondary, ButtonText, DataTable, Flex, SortableHeader, Text, type ColumnDef } from '@gravitational/design-system';
import { useCallback, useEffect, useMemo, useState } from 'react';
import { Link } from 'react-router';
import { FeatureBox, FeatureHeader, FeatureHeaderTitle } from 'teleport/components/Layout/Layout';
import type { BeamRow, BeamsView, BeamUse } from './types';
import { dateTime, relative } from './model';
import { LoadingRows, Mono, Notice, Pre, ResourceSearch, RunID, TableSurface, Tag, usePageTitle } from './ui';
import { readJSON } from './useObserver';

const uses: Record<BeamUse, { label: string; state: string; help: string }> = {
  controller: { label: 'Controller', state: 'running', help: 'Hosts the swarm supervisor and this dashboard.' },
  in_run: { label: 'In a swarm', state: 'running', help: 'A researcher in an active swarm is using this Beam.' },
  cleanup: { label: 'Cleaning up', state: 'reserved', help: 'Swarm is stopping researchers an interrupted swarm left here. The Beam returns to the pool when that finishes.' },
  available: { label: 'Available', state: 'available', help: 'In the swarm pool and free for the next swarm.' },
  lab: { label: 'Lab target', state: 'unknown', help: 'Hosts the lab that experiments test against.' },
  not_in_pool: { label: 'Not in the pool', state: 'unknown', help: 'Visible to the swarm user but not used by swarm.' },
};

export function BeamsPage({ now }: { now: number }) {
  usePageTitle('Beams');
  const [view, setView] = useState<BeamsView>();
  const [error, setError] = useState('');
  const [loading, setLoading] = useState(false);
  const [search, setSearch] = useState('');
  const load = useCallback(async (fresh: boolean) => {
    setLoading(true);
    try { setView(await readJSON<BeamsView>(`/api/beams${fresh ? '?fresh=1' : ''}`)); setError(''); }
    catch (err) { setError(err instanceof Error ? err.message : 'Could not list Beams.'); }
    finally { setLoading(false); }
  }, []);
  useEffect(() => {
    void load(false);
    const timer = setInterval(() => void load(false), 30000);
    return () => clearInterval(timer);
  }, [load]);
  const beams = view?.beams ?? [];
  const filtered = beams.filter(b => `${b.alias} ${b.phase ?? ''} ${b.owner ?? ''} ${uses[b.use]?.label ?? ''} ${b.run_id ?? ''}`.toLowerCase().includes(search.toLowerCase()));
  const count = (use: BeamUse) => beams.filter(b => b.use === use).length;
  const columns = useMemo<ColumnDef<BeamRow>[]>(() => [
    { accessorKey: 'alias', header: ({ header }) => <SortableHeader header={header}>Beam</SortableHeader>, cell: ({ row: { original: b } }) => <Text fontWeight="bold">{b.alias}</Text> },
    { accessorKey: 'phase', header: 'Phase', cell: ({ row: { original: b } }) => <Text textStyle="sm">{b.phase && !b.phase.startsWith('default') ? b.phase : 'Default'}</Text> },
    { accessorKey: 'use', header: 'Use', cell: ({ row: { original: b } }) => <Box><UseBadge use={b.use} /><Text textStyle="xs" color="text.muted" mt={1} maxW="340px">{uses[b.use]?.help}</Text></Box> },
    { id: 'run', header: 'Swarm', cell: ({ row: { original: b } }) => b.run_id ? <ButtonText asChild size="sm" px={0} textTransform="none"><Link to={`/swarms/${b.run_id}`}><RunID>{b.run_id}</RunID></Link></ButtonText> : <Text textStyle="sm" color="text.muted">None</Text> },
    { accessorKey: 'expires', header: ({ header }) => <SortableHeader header={header}>Expires</SortableHeader>, cell: ({ row: { original: b }, table }) => b.expires ? <Text textStyle="sm" title={dateTime(b.expires)}>{relative(b.expires, (table.options.meta as { now: number }).now)}</Text> : <Text textStyle="sm" color="text.muted">Not reported</Text> },
    { accessorKey: 'owner', header: 'Owner', cell: ({ getValue }) => <Text textStyle="sm">{getValue<string>() || 'Not reported'}</Text> },
  ], []);
  return <FeatureBox className="feature-box" unsetHeight>
    <FeatureHeader className="feature-header" justifyContent="space-between">
      <FeatureHeaderTitle>Beams</FeatureHeaderTitle>
      <ButtonSecondary size="sm" disabled={loading} onClick={() => void load(true)}><ArrowClockwiseIcon boxSize={4} />{loading ? 'Refreshing…' : 'Refresh'}</ButtonSecondary>
    </FeatureHeader>
    <Text textStyle="sm" color="text.slightlyMuted" mb={3}>
      Researchers run on Beams from the swarm pool, and each Beam is deleted when it expires. {view && <>This list comes from <Mono>tsh beams ls</Mono> on {view.host || 'the swarm host'}{view.user && <> as Teleport user <Mono>{view.user}</Mono></>}, checked {relative(view.checked, now)}.</>}
    </Text>
    {error && <Notice kind="danger">{error}</Notice>}
    {view?.state === 'login_required' && <Notice kind="warning" title="The swarm needs a Teleport login">{view.message} Run this on {view.host || 'the swarm host'}:<Pre style={{ marginTop: 8 }}>{view.login}</Pre></Notice>}
    {view?.state === 'unavailable' && <Notice kind="danger" title="Beams could not be listed">{view.message}</Notice>}
    {!view && !error ? <LoadingRows label="Loading Beams" count={5} /> : view?.state === 'ok' && <>
      <Flex gap={5} mb={3} flexWrap="wrap" aria-label="Beam summary">
        <Text textStyle="sm"><Text as="span" fontWeight="bold">{count('available')}</Text> available</Text>
        <Text textStyle="sm"><Text as="span" fontWeight="bold">{count('in_run')}</Text> in swarms</Text>
        {count('cleanup') > 0 && <Text textStyle="sm"><Text as="span" fontWeight="bold">{count('cleanup')}</Text> being cleaned up</Text>}
        <Text textStyle="sm" color="text.muted">{beams.length} visible in total</Text>
      </Flex>
      <ResourceSearch label="Search Beams" placeholder="Search for Beams by name, use or swarm..." value={search} onChange={setSearch} />
      <TableSurface><DataTable data={filtered} columns={columns} meta={{ now }} getRowId={b => b.uuid || b.alias} emptyText={beams.length ? 'No Beams match your search' : 'The swarm user has no Beams'} autoResetPageIndex={false} clientSidePagination={{ pageSize: 50, pagerPosition: 'bottom' }} /></TableSurface>
    </>}
  </FeatureBox>;
}

function UseBadge({ use }: { use: BeamUse }) {
  return <Tag>{uses[use]?.label ?? use}</Tag>;
}
