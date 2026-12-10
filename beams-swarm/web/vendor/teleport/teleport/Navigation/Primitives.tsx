/**
 * Teleport
 * Copyright (C) 2024 Gravitational, Inc.
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU Affero General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
 * GNU Affero General Public License for more details.
 *
 * You should have received a copy of the GNU Affero General Public License
 * along with this program.  If not, see <http://www.gnu.org/licenses/>.
 */


import React from 'react';
import { NavLink } from 'react-router';
import styled, { css } from 'styled-components';
import type { Theme } from 'design/theme';
import { zIndexMap } from './zIndexMap';

export const CategoryButton = styled.button<{
  $active: boolean;
  isExpanded?: boolean;
}>`
  height: 68px;
  width: 68px;
  cursor: pointer;
  outline: hidden;
  border: none;
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: center;
  border-radius: ${props => props.theme.radii[2]}px;
  z-index: ${zIndexMap.sideNavButtons};
  display: flex;
  align-items: center;
  justify-content: center;
  gap: ${props => props.theme.space[1]}px;
  font-family: ${props => props.theme.font};
  padding: ${props => props.theme.space[2]}px ${props => props.theme.space[1]}px;

  font-size: ${props => props.theme.typography.body4.fontSize};
  font-weight: ${props => props.theme.typography.body4.fontWeight};
  letter-spacing: ${props => props.theme.typography.body4.letterSpacing};
  line-height: 12px;
  text-decoration: none;
  transition:
    background 150ms ease,
    color 150ms ease;

  ${props => getCategoryStyles(props.theme, props.$active, props.isExpanded)}
`;

function getCategoryStyles(theme: Theme, active: boolean, isExpanded?: boolean) {
  if (active) {
    return css`
      color: ${theme.colors.brand};
      background: ${theme.colors.interactive.tonal.primary[0]};
      &:hover,
      &:focus-visible {
        background: ${theme.colors.interactive.tonal.primary[1]};
        color: ${theme.colors.interactive.solid.primary.default};
      }
      &:active {
        background: ${theme.colors.interactive.tonal.primary[2]};
        color: ${theme.colors.interactive.solid.primary.active};
      }
      ${
        isExpanded &&
        `
        background: ${theme.colors.interactive.tonal.primary[1]};
        color: ${theme.colors.interactive.solid.primary.default};
      `
      }
    `;
  }

  return css`
    background: transparent;
    color: ${theme.colors.text.slightlyMuted};
    &:hover,
    &:focus-visible {
      background: ${theme.colors.interactive.tonal.neutral[0]};
      color: ${theme.colors.text.main};
    }
    &:active {
      background: ${theme.colors.interactive.tonal.neutral[1]};
      color: ${theme.colors.text.main};
    }
    ${
      isExpanded &&
      `
      background: ${theme.colors.interactive.tonal.neutral[0]};
      color: ${theme.colors.text.main};
      `
    }
  `;
}

export const verticalPadding = '12px';

export function SubsectionItem({
  $active,
  to,
  exact,
  children,
  onClick,
}: {
  $active: boolean;
  to: string;
  exact: boolean;
  children: React.ReactNode;
  onClick?: (event: React.MouseEvent) => void;
}) {
  return (
    <StyledSubsectionItem
      $active={$active}
      to={to}
      end={exact}
      tabIndex={0}
      onClick={onClick}
      data-testid="side-nav-item"
    >
      {children}
    </StyledSubsectionItem>
  );
}

export const StyledSubsectionItem = styled(NavLink).withConfig({
  shouldForwardProp: prop => prop !== '$active' && prop !== 'end',
})<{
  $active: boolean;
  end?: boolean;
}>`
  display: flex;
  position: relative;
  color: ${props => props.theme.colors.text.slightlyMuted};
  text-decoration: none;
  user-select: none;
  gap: ${props => props.theme.space[2]}px;
  padding-top: ${verticalPadding};
  padding-bottom: ${verticalPadding};
  padding-left: ${props => props.theme.space[3]}px;
  padding-right: ${props => props.theme.space[3]}px;
  border-radius: ${props => props.theme.radii[2]}px;
  cursor: pointer;
  transition:
    background 150ms ease,
    color 150ms ease;

  ${props => getSubsectionStyles(props.theme, props.$active)}
`;

export function getSubsectionStyles(theme: Theme, active: boolean) {
  if (active) {
    return css`
      color: ${theme.colors.brand};
      background: ${theme.colors.interactive.tonal.primary[0]};
      p {
        font-weight: 500;
      }
      &:focus-visible {
        outline: 2px solid ${theme.colors.interactive.solid.primary.default};
      }
      &:hover {
        background: ${theme.colors.interactive.tonal.primary[1]};
        color: ${theme.colors.interactive.solid.primary.default};
      }
      &:active {
        background: ${theme.colors.interactive.tonal.primary[2]};
        color: ${theme.colors.interactive.solid.primary.active};
      }
    `;
  }

  return css`
    color: ${props => props.theme.colors.text.slightlyMuted};
    &:focus-visible {
      outline: 2px solid ${theme.colors.text.muted};
    }
    &:hover {
      background: ${props => props.theme.colors.interactive.tonal.neutral[0]};
      color: ${props => props.theme.colors.text.main};
    }
    &:active {
      background: ${props => props.theme.colors.interactive.tonal.neutral[1]};
      color: ${props => props.theme.colors.text.main};
    }
  `;
}

