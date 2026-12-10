// Copy public Teleport UI sources at one immutable revision. Never reads the
// Enterprise module. Component bodies are copied verbatim; export-only facades
// keep unrelated Teleport services out of this standalone observer.
import { createHash } from 'node:crypto';
import { execFileSync } from 'node:child_process';
import { existsSync, mkdirSync, readFileSync, readdirSync, writeFileSync } from 'node:fs';
import { dirname, join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const revision = '1283425b60ec5f60d509ba4c791183d452923ff7';
const output = fileURLToPath(new URL('../vendor/teleport/', import.meta.url));
const digest = text => createHash('sha256').update(text).digest('hex');
const manifestPath = join(output, 'manifest.json');
if (process.argv[2] === '--check') {
  const manifest = JSON.parse(readFileSync(manifestPath, 'utf8'));
  for (const item of manifest.files) {
    if (digest(readFileSync(join(output, item.file))) !== item.sha256) {
      throw new Error(`Upstream source changed: ${item.file}. Resync explicitly.`);
    }
  }
  console.log(`Verified ${manifest.files.length} public Teleport source files at ${manifest.revision}.`);
  process.exit(0);
}
if (!process.argv[2]) throw new Error('Usage: node scripts/vendor-teleport.mjs <teleport-checkout> | --check');
const upstream = resolve(process.argv[2]);
if (execFileSync('git', ['rev-parse', 'HEAD'], { cwd: upstream, encoding: 'utf8' }).trim() !== revision) {
  throw new Error(`Checkout must be at ${revision}`);
}
const packages = { design: 'web/packages/design/src', teleport: 'web/packages/teleport/src', shared: 'web/packages/shared' };
const records = new Map();
const queue = [];
const icons = new Set(['Beams']);
const header = readFileSync(join(upstream, packages.teleport, 'Navigation/Section.tsx'), 'utf8').split('import React')[0];
function write(file, content, source, selection) {
  mkdirSync(dirname(join(output, file)), { recursive: true });
  writeFileSync(join(output, file), content);
  records.set(file, { file, source, selection, sha256: digest(content) });
  queue.push({ file, content });
}
function copy(file) {
  if (records.has(file)) return;
  const [namespace, ...path] = file.split('/');
  const source = join(packages[namespace], ...path);
  write(file, readFileSync(join(upstream, source)), source, 'whole file');
}
function select(file, source, start, end, imports) {
  const original = readFileSync(join(upstream, source), 'utf8');
  const a = original.indexOf(start), b = end ? original.indexOf(end, a) : original.length;
  if (a < 0 || b < 0) throw new Error(`Extraction boundary missing in ${source}`);
  const body = original.slice(a, b);
  const selected = body.replace(/^const /gm, 'export const ')
    .replace('active: boolean, isExpanded: boolean', 'active: boolean, isExpanded?: boolean');
  const sourceHeader = original.slice(0, original.indexOf('import '));
  const typeNote = body.includes('active: boolean, isExpanded: boolean') ? '; optional isExpanded type matches caller' : '';
  write(file, sourceHeader + imports + '\n' + selected, source, `${start} through ${end ? `before ${end}` : 'end of file'}; export declarations${typeNote}`);
}
write('design/index.ts', header + `
export { default as Box } from './Box';
export { default as Flex } from './Flex';
export { default as Text, H1, H2, H3, H4, P1, P2, P3 } from './Text';
export { Indicator } from './Indicator';
export { default as ButtonIcon } from './ButtonIcon';
`, 'web/packages/design/src/index.ts', 'export-only facade');
select('teleport/Navigation/Primitives.tsx', 'web/packages/teleport/src/Navigation/Section.tsx', 'export const CategoryButton', 'function AGPLFooter', `
import React from 'react';
import { NavLink } from 'react-router';
import styled, { css } from 'styled-components';
import type { Theme } from 'design/theme';
import { zIndexMap } from './zIndexMap';
`);
select('teleport/Navigation/Container.tsx', 'web/packages/teleport/src/Navigation/Navigation.tsx', 'const SideNavContainer', '/* NavigationSection', `
import styled from 'styled-components';
import { Flex } from 'design';
import { zIndexMap } from './zIndexMap';
`);
select('teleport/TopBar/Container.tsx', 'web/packages/teleport/src/TopBar/TopBar.tsx', 'const TopBarContainer', 'const TeleportLogo', `
import styled from 'styled-components';
import TopNav from 'design/TopNav/TopNav';
import { zIndexMap } from 'teleport/Navigation/zIndexMap';
`);
select('shared/components/UnifiedResources/TabPrimitives.tsx', 'web/packages/shared/components/UnifiedResources/ResourceTab.tsx', 'const TabBox', 'type Props =', `
import styled from 'styled-components';
import { Box, Text } from 'design';
`);
// Public user-menu presentation, without Teleport's web-session services.
{
  const source = 'web/packages/teleport/src/components/UserMenuNav/UserMenuNav.tsx';
  const original = readFileSync(join(upstream, source), 'utf8');
  const body = original.slice(original.indexOf('const Container'), original.indexOf('const CornerUserDisplay')) +
    original.slice(original.indexOf('const StyledAvatar'), original.indexOf('export function UserMenuNav'));
  write('teleport/components/UserMenuNav/Primitives.tsx', original.slice(0, original.indexOf('import ')) +
    "import styled from 'styled-components';\n\n" + body.replace(/^const /gm, 'export const '), source,
    'Container, UserInfo, StyledAvatar and Arrow declarations; exports only');
}
select('teleport/components/ServersideSearchPanel/SearchPrimitives.tsx', 'web/packages/teleport/src/components/ServersideSearchPanel/SearchInput.tsx', 'const ChildWrapper', null, `
import styled from 'styled-components';
import { color, ColorProps, height, HeightProps, space, SpaceProps } from 'design/system';
`);
for (const file of [
  'design/ThemeProvider/index.tsx', 'design/theme/index.ts', 'design/SlideTabs/index.ts',
  'design/Status/index.ts', 'design/assets/images/beams-dark.svg', 'design/assets/images/beams-light.svg',
  'design/Tag/Tag.tsx', 'design/LabelState/LabelState.tsx',
  'teleport/components/Dropdown/Dropdown.tsx',
  'teleport/Main/MainContainer.tsx', 'teleport/Navigation/zIndexMap.ts',
  'teleport/components/Layout/Layout.tsx', 'teleport/components/SlidingSidePanel/SlidingSidePanel.tsx',
  'shared/components/SlidingSidePanel/InfoGuide/const.ts',
  'shared/components/UnifiedResources/shared/LoadingSkeleton.tsx',
  'shared/components/UnifiedResources/ListView/LoadingListItem.tsx',
]) copy(file);
function moduleFile(base) {
  for (const suffix of ['', '.ts', '.tsx', '.js', '.jsx', '/index.ts', '/index.tsx', '/index.js']) {
    const full = base + suffix;
    const [namespace, ...path] = full.split('/');
    if (packages[namespace] && existsSync(join(upstream, packages[namespace], ...path)) &&
        !readdirIsDirectory(join(upstream, packages[namespace], ...path))) return full;
  }
  throw new Error(`Unresolved upstream import ${base}`);
}
function readdirIsDirectory(path) { try { readdirSync(path); return true; } catch { return false; } }
for (let cursor = 0; cursor < queue.length; cursor++) {
  const { file, content } = queue[cursor];
  if (typeof content !== 'string' && !/\.[jt]sx?$/.test(file)) continue;
  const text = content.toString();
  for (const match of text.matchAll(/(?:import|export)\s+([\s\S]*?)\s+from\s+['"]([^'"]+)['"]/g)) {
    const [, clause, spec] = match;
    const base = spec.startsWith('.') ? join(dirname(file), spec) : spec;
    if (base === 'design/Icon' || base === 'design/Icon/index') {
      for (const name of clause.matchAll(/\b([A-Z][A-Za-z0-9]+)(?:\s+as\s+\w+)?(?=\s*[,}])/g)) icons.add(name[1]);
      const namespace = clause.match(/\* as (\w+)/)?.[1];
      if (namespace) for (const name of text.matchAll(new RegExp(`\\b${namespace}\\.([A-Z][A-Za-z0-9]+)`, 'g'))) icons.add(name[1]);
      continue;
    }
    if (base === 'design') continue;
    if (Object.keys(packages).some(n => base.startsWith(n + '/'))) copy(moduleFile(base));
  }
}
for (const name of icons) copy(`design/Icon/Icons/${name}.tsx`);
// Icons only depend on the shared Icon component. Walk the newly appended
// modules as well, including imports in those dependencies.
copy('design/Icon/Icon.tsx');
write('design/Icon/index.ts', header + [...icons].sort().map(name => `export { ${name} } from './Icons/${name}';`).join('\n') + '\n', 'web/packages/design/src/Icon/index.ts', 'export-only facade');
write('LICENSE', readFileSync(join(upstream, 'LICENSE')), 'LICENSE', 'whole file');
writeFileSync(manifestPath, JSON.stringify({ repository: 'https://github.com/gravitational/teleport', revision, files: [...records.values()].sort((a,b) => a.file.localeCompare(b.file)) }, null, 2) + '\n');
console.log(`Vendored ${records.size} public source files.`);
