// Deterministic source archive served by the embedded observer. Rebuilding needs
// only this archive, Node, and npm ci; no private Teleport checkout is needed.
import { copyFileSync, existsSync, mkdirSync, readFileSync, readdirSync, rmSync, statSync, writeFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';
import { gunzipSync, gzipSync } from 'node:zlib';
const root = fileURLToPath(new URL('../', import.meta.url));
const output = join(root, '../internal/swarm/dashboard');
const archive = join(output, 'ui-source.tar.gz');
// Vite empties the output directory, so the build stashes the archive first.
const stash = join(root, 'node_modules/.cache/ui-source.tar.gz');

const files = [];
function walk(path) {
  for (const name of readdirSync(join(root, path)).sort()) {
    const file = join(path, name);
    if (statSync(join(root, file)).isDirectory()) walk(file); else files.push(file);
  }
}
for (const path of ['src', 'scripts', 'vendor', 'tests']) walk(path);
for (const file of ['package.json', 'package-lock.json', '.npmrc', 'index.html', 'vite.config.ts', 'tsconfig.json', 'playwright.config.ts', 'README.md']) {
  if (statSync(join(root, file), { throwIfNoEntry: false })) files.push(file);
}

if (process.argv[2] === 'check') {
  if (!existsSync(archive)) {
    console.error('Embedded dashboard source archive is missing.');
    console.error('Run: cd web && npm ci && npm run build');
    process.exit(1);
  }
  const tar = gunzipSync(readFileSync(archive));
  const archived = new Map();
  for (let offset = 0; offset + 512 <= tar.length;) {
    const header = tar.subarray(offset, offset + 512);
    if (header.every(byte => byte === 0)) break;
    const name = header.subarray(0, 100).toString('utf8').replace(/\0.*$/, '');
    const sizeText = header.subarray(124, 136).toString('utf8').replace(/\0.*$/, '').trim();
    const size = parseInt(sizeText || '0', 8);
    const start = offset + 512;
    archived.set(name.replace(/^beam-swarm-dashboard\//, ''), tar.subarray(start, start + size));
    offset = start + Math.ceil(size / 512) * 512;
  }
  const stale = [];
  for (const file of files.sort()) {
    const current = readFileSync(join(root, file));
    const previous = archived.get(file);
    if (!previous || !previous.equals(current)) stale.push(file);
  }
  const expected = new Set(files);
  for (const file of archived.keys()) {
    if (file !== 'THIRD_PARTY_NOTICES.txt' && !expected.has(file)) stale.push(`${file} (removed)`);
  }
  if (stale.length) {
    console.error('Embedded dashboard source is stale. Changed source files:');
    for (const file of [...new Set(stale)].sort()) console.error(`  - ${file}`);
    console.error('\nRegenerate the checked-in dashboard with:');
    console.error('  cd web && npm ci && npm run build');
    console.error('  git add ../internal/swarm/dashboard');
    process.exit(1);
  }
  console.log(`Embedded dashboard source matches ${files.length} source files.`);
  process.exit(0);
}

if (process.argv[2] === 'stash') {
  mkdirSync(dirname(stash), { recursive: true });
  if (existsSync(archive)) copyFileSync(archive, stash); else rmSync(stash, { force: true });
  process.exit(0);
}
// Vite's notice collector covers npm packages imported as JavaScript. The font
// stylesheet and the vendored Teleport source are not in that list.
const noticePath = join(output, 'THIRD_PARTY_NOTICES.txt');
writeFileSync(noticePath, readFileSync(noticePath, 'utf8')
  + '\n## Ubuntu font assets (@fontsource/ubuntu)\n\n' + readFileSync(join(root, 'node_modules/@fontsource/ubuntu/LICENSE'), 'utf8')
  + '\n\n## Teleport UI source in vendor/teleport, Copyright (C) Gravitational, Inc. (AGPL-3.0-or-later)\n\n' + readFileSync(join(root, 'vendor/teleport/LICENSE'), 'utf8'));
const chunks = [];
files.push('THIRD_PARTY_NOTICES.txt');
for (const file of files.sort()) {
  const data = readFileSync(file === 'THIRD_PARTY_NOTICES.txt' ? join(output, file) : join(root, file));
  const header = Buffer.alloc(512);
  const name = `beam-swarm-dashboard/${file}`;
  if (Buffer.byteLength(name) > 100) throw new Error(`Archive path exceeds portable tar limit: ${name}`);
  const field = (offset, length, value) => header.write(value, offset, length, 'utf8');
  field(0, 100, name); field(100, 8, '0000644\0'); field(108, 8, '0000000\0'); field(116, 8, '0000000\0');
  field(124, 12, data.length.toString(8).padStart(11, '0') + '\0'); field(136, 12, '00000000000\0');
  field(148, 8, '        '); field(156, 1, '0'); field(257, 6, 'ustar\0'); field(263, 2, '00');
  const checksum = header.reduce((sum, byte) => sum + byte, 0);
  field(148, 8, checksum.toString(8).padStart(6, '0') + '\0 ');
  chunks.push(header, data, Buffer.alloc((512 - data.length % 512) % 512));
}
chunks.push(Buffer.alloc(1024));
const tar = Buffer.concat(chunks);
// Node's zlib compresses differently on arm64 and x86-64, so the gzip bytes
// depend on the machine. Keep the archive unless the files in it changed.
let kept;
try { kept = readFileSync(stash); if (!gunzipSync(kept).equals(tar)) kept = undefined; } catch { kept = undefined; }
writeFileSync(archive, kept ?? gzipSync(tar, { level: 9 }));
console.log(`Packaged ${files.length} dashboard source files.`);
