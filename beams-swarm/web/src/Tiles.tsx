import { Box, Flex, Text } from '@gravitational/design-system';
import type { ReactNode } from 'react';
import styled from 'styled-components';
import { ShimmerBox } from 'design/ShimmerBox';

export function TileFact({ label, value }: { label: string; value: ReactNode }) {
  return <Box minW={0}><Text as="dt" textStyle="xs" color="text.muted">{label}</Text><Text as="dd" m={0} textStyle="sm" overflowWrap="anywhere">{value}</Text></Box>;
}

export const ResourceGrid = styled.div`
  display: grid;
  grid-template-columns: repeat(4, minmax(0, 1fr));
  column-gap: 16px;
  row-gap: 16px;
  @media (max-width: 960px) {
    grid-template-columns: repeat(2, minmax(0, 1fr));
  }
  @media (max-width: 600px) {
    grid-template-columns: minmax(0, 1fr);
  }
`;

export const ResourceTileInner = styled.div`
  box-sizing: border-box;
  width: 100%;
  min-height: 148px;
  border: ${p => p.theme.borders[2]} ${p => p.theme.colors.spotBackground[0]};
  border-radius: ${p => p.theme.radii[3]}px;
  background: transparent;
  padding: 16px 18px;
  color: ${p => p.theme.colors.text.main};
  transition: border-color 150ms;
`;

export const ResourceTile = styled.div<{ $selected?: boolean; $live?: boolean }>`
  position: relative;
  border-radius: ${p => p.theme.radii[3]}px;
  transition: all 150ms;
  width: 100%;
  padding: 0;
  border: 0;
  background: transparent;
  cursor: pointer;
  color: inherit;
  font: inherit;
  text-align: left;
  &:hover {
    background-color: ${p => p.theme.colors.levels.surface};
    &::after {
      box-shadow: ${p => p.theme.boxShadow[3]};
      border-radius: ${p => p.theme.radii[3]}px;
      content: '';
      position: absolute;
      inset: 0;
      z-index: -1;
    }
    ${ResourceTileInner} { border-color: ${p => p.$live ? p.theme.colors.interactive.solid.success.default : 'transparent'}; }
  }
  &:focus-visible { outline: 2px solid ${p => p.theme.colors.brand}; outline-offset: 2px; }
  ${ResourceTileInner} {
    border-color: ${p => p.$live ? p.theme.colors.interactive.solid.success.default : p.$selected ? p.theme.colors.brand : p.theme.colors.spotBackground[0]};
  }
`;

export function LoadingTiles({ label, count = 4 }: { label?: string; count?: number }) {
  const tiles = <ResourceGrid>
      {Array.from({ length: count }, (_, i) => <ResourceTile key={i} as="div" style={{ cursor: 'default' }} aria-hidden="true">
        <ResourceTileInner>
          <ShimmerBox width="42%" height="16px" mb={2} />
          <ShimmerBox width="92%" height="12px" mb={1} />
          <ShimmerBox width="68%" height="12px" mb={3} />
          <Flex gap={3} mb={3}>{[0, 1, 2, 3].map(j => <Box key={j} flex="1"><ShimmerBox width="50%" height="8px" mb={1} /><ShimmerBox width="70%" height="12px" /></Box>)}</Flex>
          <Flex justifyContent="space-between" alignItems="center"><ShimmerBox width="28%" height="12px" /><ShimmerBox width="88px" height="28px" /></Flex>
        </ResourceTileInner>
      </ResourceTile>)}
    </ResourceGrid>;
  return label ? <Box role="status" aria-label={label} aria-busy="true">{tiles}</Box> : tiles;
}
