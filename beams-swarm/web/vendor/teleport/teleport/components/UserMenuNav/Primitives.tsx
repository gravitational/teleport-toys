/**
 * Teleport
 * Copyright (C) 2023  Gravitational, Inc.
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

import styled from 'styled-components';

export const Container = styled.div`
  position: relative;
  align-self: center;
  padding-left: ${props => props.theme.space[3]}px;
  padding-right: ${props => props.theme.space[3]}px;
  &:hover,
  &:focus-within {
    background: ${props => props.theme.colors.spotBackground[0]};
  }
  height: 100%;
`;

export const UserInfo = styled.div`
  height: 100%;
  display: flex;
  align-items: center;
  border-radius: 5px;
  cursor: pointer;
  user-select: none;
  position: relative;
  outline: none;
`;

export const StyledAvatar = styled.div`
  align-items: center;
  background: ${props => props.theme.colors.brand};
  color: ${props => props.theme.colors.text.primaryInverse};
  border-radius: 50%;
  @media screen and (min-width: ${p => p.theme.breakpoints.medium}) {
    margin-right: 16px;
    height: 32px;
    max-width: 32px;
    min-width: 32px;
  }
  display: flex;
  font-size: 14px;
  font-weight: bold;
  justify-content: center;
  width: 100%;
  height: 24px;
  max-width: 24px;
  min-width: 24px;
`;

export const Arrow = styled.div<{ open?: boolean }>`
  line-height: 0;
  padding-left: ${p => p.theme.space[3]}px;

  svg {
    transform: ${p => (p.open ? 'rotate(-180deg)' : 'none')};
    transition: 0.1s linear transform;
  }

  display: none;
  @media screen and (min-width: ${p => p.theme.breakpoints.medium}) {
    display: inline-flex;
  }
`;

