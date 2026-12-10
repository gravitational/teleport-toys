import { Box, CaretDownIcon, CodeIcon, InfoIcon, MoonIcon, SunIcon, Text } from '@gravitational/design-system';
import { useEffect, useRef, useState } from 'react';
import { Container, UserInfo, StyledAvatar, Arrow } from 'teleport/components/UserMenuNav/Primitives';
import { Dropdown, DropdownDivider, DropdownItem, DropdownItemButton, DropdownItemIcon } from 'teleport/components/Dropdown/Dropdown';
import type { Workspace } from './types';
import { Tag } from './ui';

export function UserMenu({ workspace, mode, onTheme, onHelp, onAbout }: {
  workspace: Pick<Workspace, 'user' | 'cluster' | 'access' | 'roles'>; mode: 'light' | 'dark'; onTheme: () => void; onHelp: () => void; onAbout: () => void;
}) {
  const { user, cluster, access, roles } = workspace;
  const [open, setOpen] = useState(false);
  const root = useRef<HTMLDivElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const menu = useRef<HTMLDivElement>(null);
  const focusFirst = useRef(false);
  useEffect(() => {
    if (!open || !focusFirst.current) return;
    // The native dropdown is hidden until its visibility transition starts, and
    // focus() on a hidden item is a no-op. Retry each frame until focus lands.
    let frame = 0;
    let tries = 0;
    const attempt = () => {
      const item = menu.current?.querySelector<HTMLElement>('[role="menuitem"]');
      item?.focus({ preventScroll: true });
      if ((item && document.activeElement === item) || ++tries > 30) { focusFirst.current = false; return; }
      frame = requestAnimationFrame(attempt);
    };
    frame = requestAnimationFrame(attempt);
    return () => cancelAnimationFrame(frame);
  }, [open]);
  // Without Teleport, user is the swarm's own Beams owner rather than the viewer.
  const verified = access === 'teleport' && Boolean(user);
  const name = verified ? user! : 'Local operator';
  const operator = verified && Boolean(roles?.length);
  useEffect(() => {
    if (!open) return;
    const outside = (e: PointerEvent) => { if (!root.current?.contains(e.target as Node)) setOpen(false); };
    document.addEventListener('pointerdown', outside);
    return () => document.removeEventListener('pointerdown', outside);
  }, [open]);
  const close = () => { setOpen(false); trigger.current?.focus(); };
  const action = (fn: () => void) => { close(); fn(); };
  return <Container ref={root}>
    <UserInfo as="button" type="button" ref={trigger} aria-label="User Menu" aria-haspopup="menu" aria-expanded={open} aria-controls="user-menu" style={{ background: 'transparent', border: 0, color: 'inherit', font: 'inherit', padding: 0 }} onClick={() => setOpen(value => !value)} onKeyDown={e => {
      if (e.key === 'ArrowDown') { e.preventDefault();
        if (open) menu.current?.querySelector<HTMLElement>('[role="menuitem"]')?.focus({ preventScroll: true });
        else { focusFirst.current = true; setOpen(true); } }
      if (e.key === 'Escape') close();
    }}>
      <StyledAvatar>{name.charAt(0).toUpperCase()}</StyledAvatar>
      <Arrow open={open}><CaretDownIcon boxSize={5} /></Arrow>
    </UserInfo>
    <Dropdown open={open} ref={menu} role="menu" id="user-menu" aria-label="User menu" onBlur={e => { if (!root.current?.contains(e.relatedTarget as Node)) setOpen(false); }} onKeyDown={e => {
      if (e.key === 'Escape') { e.preventDefault(); close(); return; }
      const items = [...e.currentTarget.querySelectorAll<HTMLElement>('[role="menuitem"]')];
      const index = items.indexOf(document.activeElement as HTMLElement);
      const next = e.key === 'ArrowDown' ? (index + 1) % items.length : e.key === 'ArrowUp' ? (index + items.length - 1) % items.length : e.key === 'Home' ? 0 : e.key === 'End' ? items.length - 1 : undefined;
      if (next !== undefined) { e.preventDefault(); items[next]?.focus(); }
    }}>
      {(cluster || operator) && <Box px={3} py={2}>
        {cluster && <><Text textStyle="xs" color="text.muted">Cluster</Text><Text textStyle="xs" overflowWrap="anywhere">{cluster}</Text></>}
        {operator && <><Text textStyle="xs" color="text.muted" mt={cluster ? 2 : 0}>{roles!.length > 1 ? 'Operator roles' : 'Operator role'}</Text>
          <Box display="flex" flexWrap="wrap" gap={1} mt={1}>{roles!.map(role => <Tag key={role}>{role}</Tag>)}</Box></>}
      </Box>}
      <DropdownItem open={open} $transitionDelay={80}><DropdownItemButton as="button" type="button" role="menuitem" onClick={() => action(onHelp)} style={{ width: '100%', border: 0, background: 'transparent', font: 'inherit' }}><DropdownItemIcon><InfoIcon /></DropdownItemIcon>Help &amp; Support</DropdownItemButton></DropdownItem>
      <DropdownDivider />
      <DropdownItem open={open} $transitionDelay={100}><DropdownItemButton as="button" type="button" role="menuitem" onClick={() => action(onTheme)} style={{ width: '100%', border: 0, background: 'transparent', font: 'inherit' }}><DropdownItemIcon>{mode === 'dark' ? <SunIcon /> : <MoonIcon />}</DropdownItemIcon>Switch to {mode === 'dark' ? 'Light' : 'Dark'} Theme</DropdownItemButton></DropdownItem>
      <DropdownItem open={open} $transitionDelay={120}><DropdownItemButton as="button" type="button" role="menuitem" onClick={() => action(onAbout)} style={{ width: '100%', border: 0, background: 'transparent', font: 'inherit' }}><DropdownItemIcon><CodeIcon /></DropdownItemIcon>About Swarms</DropdownItemButton></DropdownItem>
    </Dropdown>
  </Container>;
}
