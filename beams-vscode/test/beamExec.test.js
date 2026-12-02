// Runs the real call sites against a local stand-in for the beam: argv is joined with spaces and
// run by bash, as `tsh beams exec` does. `vscode` is a minimal stub so the modules load under node.
const assert = require('node:assert/strict');
const { execFile, execSync } = require('node:child_process');
const fs = require('node:fs');
const Module = require('node:module');
const os = require('node:os');
const path = require('node:path');
const test = require('node:test');
const { promisify } = require('node:util');

const ui = { answer: undefined, input: undefined, warnings: [] };
class FileSystemError extends Error {
    constructor(message, code = 'Unknown') { super(message); this.code = code; }
    static FileNotFound(m) { return new FileSystemError(String(m), 'FileNotFound'); }
    static FileExists(m) { return new FileSystemError(String(m), 'FileExists'); }
    static Unavailable(m) { return new FileSystemError(String(m), 'Unavailable'); }
    static NoPermissions(m) { return new FileSystemError(String(m), 'NoPermissions'); }
}
class Uri {
    constructor(scheme, authority, p) { this.scheme = scheme; this.authority = authority; this.path = p; this.fsPath = p; }
    // Like VS Code's parser: `?` and `#` end the path and %XX escapes are decoded.
    static parse(s) { const m = s.match(/^([a-z-]+):\/\/([^/?#]*)([^?#]*)/); return new Uri(m[1], m[2], decodeURIComponent(m[3])); }
    static from(c) { return new Uri(c.scheme, c.authority, c.path); }
    static file(p) { return new Uri('file', '', p); }
    toString() { return `${this.scheme}://${this.authority}${encodeURI(this.path).replace(/[?#]/g, encodeURIComponent)}`; }
}
const vscode = {
    EventEmitter: class { constructor() { this.event = () => ({ dispose() {} }); } fire() {} },
    Disposable: class { dispose() {} },
    FileSystemError, Uri,
    FileType: { File: 1, Directory: 2 }, FileChangeType: { Changed: 1, Created: 2, Deleted: 3 },
    TreeItem: class {}, TreeItemCollapsibleState: { None: 0, Collapsed: 1 }, ThemeIcon: class {}, ThemeColor: class {},
    ProgressLocation: { Notification: 15 },
    workspace: {
        getConfiguration: () => ({ get: (_k, d) => d }),
        onDidChangeConfiguration: () => ({ dispose() {} }),
        // Same contract as VS Code's file service: an existing target without overwrite is a
        // FileExists error; with overwrite the target is deleted first.
        fs: {
            copy: async (src, dst, opts) => {
                if (fs.existsSync(dst.path)) {
                    if (!opts?.overwrite) throw FileSystemError.FileExists(dst.toString());
                    fs.rmSync(dst.path, { recursive: true, force: true });
                }
                fs.cpSync(src.path, dst.path, { recursive: true });
            },
        },
    },
    window: {
        createOutputChannel: () => ({ appendLine() {}, show() {}, dispose() {} }),
        showInformationMessage: async () => ui.answer,
        showWarningMessage: async (m) => { ui.warnings.push(m); return ui.answer; },
        showErrorMessage: async () => undefined,
        showInputBox: async () => ui.input,
        showSaveDialog: async () => ui.save,
        withProgress: async (_o, f) => f({ report() {} }),
        onDidChangeWindowState: () => ({ dispose() {} }),
        onDidCloseTerminal: () => ({ dispose() {} }),
    },
    commands: { registerCommand: (id, f) => { handlers[id] = f; return { dispose() {} }; }, executeCommand: async () => {} },
};
const handlers = {};
const resolve = Module._resolveFilename;
Module._resolveFilename = function (request, ...rest) {
    return request === 'vscode' ? 'vscode' : resolve.call(this, request, ...rest);
};
require.cache.vscode = { id: 'vscode', filename: 'vscode', loaded: true, exports: vscode };

const tsh = require('../out/tsh');
const calls = [];
let beamCwd;
const run = promisify(execFile);
tsh.execOnBeam = async (_id, cmd) => {
    const line = cmd.join(' ');
    calls.push(line);
    return (await run('bash', ['-c', line], { cwd: beamCwd })).stdout;
};
tsh.scpFromBeam = async (_id, remote, local) => fs.copyFileSync(remote, local);

const { BeamFileSystemProvider } = require('../out/beamFs');
const { BeamFileExplorer } = require('../out/fileExplorer');
const { ContainerSyncEngine } = require('../out/containerSync');
const lc = require('../out/localContainer');
const { registerCommands } = require('../out/commands');

const tmp = () => fs.mkdtempSync(path.join(os.tmpdir(), 'beam-exec-'));
const mk = (dir, ...files) => { fs.mkdirSync(dir, { recursive: true }); for (const f of files) fs.writeFileSync(path.join(dir, f), f); };

test('deleting "my project" on a beam sends one quoted path', async () => {
    beamCwd = tmp();
    for (const d of ['my project', 'my', 'project']) mk(path.join(beamCwd, d), 'f');
    calls.length = 0;
    await new BeamFileSystemProvider().delete(Uri.parse(`beam://b1${beamCwd}/my project`), { recursive: true });
    assert.deepEqual(calls, [`rm -rf '${beamCwd}/my project'`]);
    assert.deepEqual(fs.readdirSync(beamCwd).sort(), ['my', 'project']);
    fs.rmSync(beamCwd, { recursive: true, force: true });
});

test('export of a typed ~/ path still expands ~ on the beam', async () => {
    const home = tmp();
    mk(path.join(home, 'my proj'), 'a.txt');
    const originalHome = process.env.HOME;
    process.env.HOME = home;
    try {
        beamCwd = home;
        registerCommands({ subscriptions: [] }, {}, {}, new BeamFileExplorer(), {});
        ui.input = '~/my proj';
        ui.save = Uri.file(path.join(home, 'out.tar.gz'));
        await handlers['beams.export']({ beam: { id: 'b1' } });
        assert.match(execSync(`tar -tzf '${ui.save.path}'`).toString(), /a\.txt/);
    } finally {
        process.env.HOME = originalHome;
        fs.rmSync(home, { recursive: true, force: true });
    }
});

test('upload over an existing beam folder asks first and Cancel keeps it', async () => {
    const dir = tmp();
    mk(path.join(dir, 'beam', 'app'), 'on-beam.txt');
    mk(path.join(dir, 'laptop', 'app'), 'from-laptop.txt');
    const explorer = new BeamFileExplorer();
    explorer.setBeam({ id: 'b1' });
    ui.warnings.length = 0;
    ui.answer = undefined;
    await explorer.uploadLocalFiles(path.join(dir, 'beam'), [Uri.file(path.join(dir, 'laptop', 'app'))]);
    assert.equal(ui.warnings.length, 1);
    assert.deepEqual(fs.readdirSync(path.join(dir, 'beam', 'app')), ['on-beam.txt']);
    ui.answer = 'Replace';
    await explorer.uploadLocalFiles(path.join(dir, 'beam'), [Uri.file(path.join(dir, 'laptop', 'app'))]);
    assert.deepEqual(fs.readdirSync(path.join(dir, 'beam', 'app')), ['from-laptop.txt']);
    ui.answer = undefined;
    fs.rmSync(dir, { recursive: true, force: true });
});

test('upload of "notes#1.txt" next to a "notes" folder keeps the folder', async () => {
    const dir = tmp();
    mk(path.join(dir, 'beam', 'notes'), 'important.md');
    mk(path.join(dir, 'laptop'), 'notes#1.txt');
    const explorer = new BeamFileExplorer();
    explorer.setBeam({ id: 'b1' });
    ui.warnings.length = 0;
    ui.answer = 'Replace';
    await explorer.uploadLocalFiles(path.join(dir, 'beam'), [Uri.file(path.join(dir, 'laptop', 'notes#1.txt'))]);
    ui.answer = undefined;
    assert.deepEqual(ui.warnings, []);
    assert.deepEqual(fs.readdirSync(path.join(dir, 'beam')).sort(), ['notes', 'notes#1.txt']);
    assert.deepEqual(fs.readdirSync(path.join(dir, 'beam', 'notes')), ['important.md']);
    fs.rmSync(dir, { recursive: true, force: true });
});

test('container sync copies file names git would quote', async () => {
    const dir = tmp();
    const originalHome = process.env.HOME;
    process.env.HOME = path.join(dir, 'home');
    try {
        beamCwd = dir;
        const repo = path.join(dir, 'repo');
        const names = ['café.txt', 'a"b.txt', 'back\\slash.txt', 'new\nline.txt'];
        mk(repo, ...names);
        execSync('git init -q', { cwd: repo });
        lc.createLocalContainerRecord('b1', repo, 'manual');
        await new ContainerSyncEngine().syncNow('b1', repo);
        assert.deepEqual(fs.readdirSync(lc.getWorkspaceDir('b1')).sort(), names.sort());
    } finally {
        process.env.HOME = originalHome;
        fs.rmSync(dir, { recursive: true, force: true });
    }
});

test('container sync removes a file the beam deleted while VS Code was closed, keeps an edited one', async () => {
    const dir = tmp();
    const originalHome = process.env.HOME;
    process.env.HOME = path.join(dir, 'home');
    try {
        beamCwd = dir;
        const repo = path.join(dir, 'repo');
        mk(repo, 'a.txt', 'b.txt');
        execSync('git init -q', { cwd: repo });
        lc.createLocalContainerRecord('b1', repo, 'manual');
        await new ContainerSyncEngine().syncNow('b1', repo);
        const edited = path.join(lc.getWorkspaceDir('b1'), 'a.txt');
        fs.writeFileSync(edited, 'local edit');
        fs.utimesSync(edited, new Date(2000, 0, 1), new Date(2000, 0, 1));
        fs.rmSync(path.join(repo, 'a.txt'));
        fs.rmSync(path.join(repo, 'b.txt'));
        await new ContainerSyncEngine().syncNow('b1', repo);
        assert.deepEqual(fs.readdirSync(lc.getWorkspaceDir('b1')), ['a.txt']);
        assert.deepEqual(Object.keys(lc.getLocalContainerRecord('b1').writtenLocalMtimes), ['a.txt']);
    } finally {
        process.env.HOME = originalHome;
        fs.rmSync(dir, { recursive: true, force: true });
    }
});

test('container sync fills the workspace again after delete and replicate in one window', async () => {
    const dir = tmp();
    const originalHome = process.env.HOME;
    process.env.HOME = path.join(dir, 'home');
    try {
        beamCwd = dir;
        const repo = path.join(dir, 'repo');
        mk(repo, 'a.txt');
        execSync('git init -q', { cwd: repo });
        lc.createLocalContainerRecord('b1', repo, 'manual');
        const engine = new ContainerSyncEngine();
        await engine.syncNow('b1', repo);
        lc.deleteLocalContainerRecord('b1');
        lc.createLocalContainerRecord('b1', repo, 'manual');
        await engine.syncNow('b1', repo);
        assert.deepEqual(fs.readdirSync(lc.getWorkspaceDir('b1')), ['a.txt']);
    } finally {
        process.env.HOME = originalHome;
        fs.rmSync(dir, { recursive: true, force: true });
    }
});

test('container sync handles more paths than fit in one command', async () => {
    const dir = tmp();
    const originalHome = process.env.HOME;
    process.env.HOME = path.join(dir, 'home');
    try {
        beamCwd = dir;
        const repo = path.join(dir, 'repo');
        // ~220 KB of quoted paths, past the 128 KiB a single command argument may hold.
        const names = Array.from({ length: 4000 }, (_, i) => `file-${String(i).padStart(4, '0')}-${'x'.repeat(40)}.txt`);
        mk(repo, ...names);
        execSync('git init -q', { cwd: repo });
        lc.createLocalContainerRecord('b1', repo, 'manual');
        await new ContainerSyncEngine().syncNow('b1', repo);
        assert.equal(fs.readdirSync(lc.getWorkspaceDir('b1')).length, names.length);
    } finally {
        process.env.HOME = originalHome;
        fs.rmSync(dir, { recursive: true, force: true });
    }
});

test('container sync keeps local edits across a restart and a delete on the beam', async () => {
    const dir = tmp();
    const originalHome = process.env.HOME;
    process.env.HOME = path.join(dir, 'home');
    try {
        beamCwd = dir;
        const repo = path.join(dir, 'repo');
        mk(repo, 'a.txt', 'b.txt');
        // Sync writes keep the beam's mtimes; keep them well clear of the local edit's.
        const hourAgo = new Date(Date.now() - 3600 * 1000);
        for (const f of ['a.txt', 'b.txt']) fs.utimesSync(path.join(repo, f), hourAgo, hourAgo);
        execSync('git init -q && git add -A && git -c user.name=a -c user.email=a@b commit -qm init', { cwd: repo });
        lc.createLocalContainerRecord('b1', repo, 'manual');
        const local = path.join(lc.getWorkspaceDir('b1'), 'a.txt');
        await new ContainerSyncEngine().syncNow('b1', repo);
        fs.writeFileSync(local, 'local edit');

        const restarted = new ContainerSyncEngine();
        await restarted.syncNow('b1', repo);
        assert.equal(fs.readFileSync(local, 'utf8'), 'local edit');

        execSync('git rm -q a.txt b.txt', { cwd: repo });
        await restarted.syncNow('b1', repo);
        assert.equal(fs.readFileSync(local, 'utf8'), 'local edit');
        assert.ok(!fs.existsSync(path.join(lc.getWorkspaceDir('b1'), 'b.txt')));
        assert.deepEqual(Object.keys(lc.getLocalContainerRecord('b1').writtenLocalMtimes), ['a.txt']);

        execSync('git checkout -q HEAD -- a.txt', { cwd: repo });
        await restarted.syncNow('b1', repo);
        assert.equal(fs.readFileSync(local, 'utf8'), 'local edit');
    } finally {
        process.env.HOME = originalHome;
        fs.rmSync(dir, { recursive: true, force: true });
    }
});
