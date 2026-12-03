const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const test = require('node:test');

const { ensureBeamSshConfig } = require('../out/ssh');

// What `tsh config --proxy <cluster>` prints: the CertificateFile is under that cluster's own keys directory.
const tshConfig = (cluster) => [
    `# Begin generated Teleport configuration for ${cluster} by tsh`,
    `Host *.${cluster} ${cluster}`,
    '    UserKnownHostsFile "/home/u/.tsh/known_hosts"',
    `    IdentityFile "/home/u/.tsh/keys/${cluster}/u"`,
    `    CertificateFile "/home/u/.tsh/keys/${cluster}/u-ssh/${cluster}-cert.pub"`,
    '',
    `Host *.${cluster} !${cluster}`,
    '    Port 3022',
    `    ProxyCommand "/usr/local/bin/tsh" proxy ssh --cluster=${cluster} --proxy=${cluster}:443 %r@%h:%p`,
    '# End generated Teleport configuration',
].join('\n');

const beamEntry = (alias, beamId, cluster) => [
    `Host ${alias}`,
    `    HostName ${beamId}.${cluster}`,
    '    User beams',
    '    UserKnownHostsFile /dev/null',
    '    RemoteCommand bash',
].join('\n');

// The fake tsh is a shell script, and on macOS the extension prefers Teleport Connect's tsh over PATH.
const realTshWins = process.platform === 'win32'
    || (process.platform === 'darwin' && fs.existsSync('/Applications/Teleport Connect.app/Contents/MacOS/tsh.app/Contents/MacOS/tsh'));

test('leaves the other domain\'s SSH entries alone and adds this cluster\'s block from tsh config', { skip: realTshWins }, async () => {
    const originalHome = process.env.HOME;
    const originalUserProfile = process.env.USERPROFILE;
    const originalPath = process.env.PATH;
    const testHome = fs.mkdtempSync(path.join(os.tmpdir(), 'beam-vs-code-'));
    const configPath = path.join(testHome, '.ssh', 'config');
    const backupPath = `${configPath}.teleport-beams.bak`;
    const binDir = path.join(testHome, 'bin');
    fs.mkdirSync(binDir);

    try {
        process.env.HOME = testHome;
        process.env.USERPROFILE = testHome;
        process.env.PATH = `${binDir}${path.delimiter}${originalPath}`;
        for (const [cluster, other] of [['example.beams.run', 'example.beams.sh'], ['example.beams.sh', 'example.beams.run']]) {
            fs.writeFileSync(path.join(binDir, 'tsh'), `#!/bin/sh\n[ "$*" = "config --proxy ${cluster}" ] || exit 1\ncat <<'EOF'\n${tshConfig(cluster)}\nEOF\n`, { mode: 0o755 });
            const originalConfig = [
                '# BEGIN Teleport Beams',
                beamEntry(`vscode+beam-1.${other}`, 'beam-1', other),
                '',
                beamEntry(`vscode+beam-2.${cluster}`, 'beam-2', cluster),
                '',
                tshConfig(other),
                '# END Teleport Beams',
                '',
            ].join('\n');
            fs.rmSync(path.dirname(configPath), { recursive: true, force: true });
            fs.mkdirSync(path.dirname(configPath));
            fs.writeFileSync(configPath, originalConfig);

            assert.equal(await ensureBeamSshConfig('beam-1', cluster), `vscode--beam-1.${cluster}`);
            let config = fs.readFileSync(configPath, 'utf8');
            assert.ok(config.startsWith(originalConfig.slice(0, originalConfig.indexOf('# END Teleport Beams'))), config);
            assert.ok(config.includes(beamEntry(`vscode--beam-1.${cluster}`, 'beam-1', cluster)), config);
            assert.ok(config.includes(`CertificateFile "/home/u/.tsh/keys/${cluster}/u-ssh/${cluster}-cert.pub"`), config);
            assert.ok(config.includes(`--proxy=${cluster}:443 %r@teleport.internal/beams/alias=`), config);

            assert.equal(await ensureBeamSshConfig('beam-2', cluster), `vscode--beam-2.${cluster}`);
            config = fs.readFileSync(configPath, 'utf8');
            assert.ok(config.includes(beamEntry(`vscode--beam-2.${cluster}`, 'beam-2', cluster)), config);
            assert.ok(!config.includes('vscode+beam-2'), config);
            assert.ok(config.includes(beamEntry(`vscode+beam-1.${other}`, 'beam-1', other)), config);
            assert.ok(config.includes(tshConfig(other)), config);

            assert.equal(fs.readFileSync(backupPath, 'utf8'), originalConfig);
            assert.equal(fs.statSync(configPath).mode & 0o777, 0o600);
            assert.equal(fs.statSync(backupPath).mode & 0o777, 0o600);
            assert.deepEqual(fs.readdirSync(path.dirname(configPath)).sort(), [
                'config',
                'config.teleport-beams.bak',
            ]);
        }
    } finally {
        process.env.PATH = originalPath;
        if (originalHome === undefined) {
            delete process.env.HOME;
        } else {
            process.env.HOME = originalHome;
        }
        if (originalUserProfile === undefined) {
            delete process.env.USERPROFILE;
        } else {
            process.env.USERPROFILE = originalUserProfile;
        }
        fs.rmSync(testHome, { recursive: true, force: true });
    }
});

test('hoists a Beam entry above the tsh wildcard so /dev/null known_hosts wins', async () => {
    const originalHome = process.env.HOME;
    const originalUserProfile = process.env.USERPROFILE;
    const testHome = fs.mkdtempSync(path.join(os.tmpdir(), 'beam-vs-code-'));
    const configPath = path.join(testHome, '.ssh', 'config');
    fs.mkdirSync(path.dirname(configPath));
    fs.writeFileSync(configPath, [
        '# BEGIN Teleport Beams',
        'Host vscode--other.example.beams.run',
        '    HostName other.example.beams.run',
        '    UserKnownHostsFile /dev/null',
        '',
        '# Begin generated Teleport configuration for example.beams.run by tsh',
        '',
        'Host *.example.beams.run example.beams.run',
        '    UserKnownHostsFile "/home/u/.tsh/known_hosts"',
        '',
        'Host *.example.beams.run !example.beams.run',
        '    ProxyCommand tsh proxy ssh %h',
        '',
        '# End generated Teleport configuration',
        '',
        '',
        'Host vscode--beam-1.example.beams.run',
        '    HostName beam-1.example.beams.run',
        '    UserKnownHostsFile /dev/null',
        '    RemoteCommand bash',
        '# END Teleport Beams',
        '',
    ].join('\n'));

    try {
        process.env.HOME = testHome;
        process.env.USERPROFILE = testHome;
        const check = async (beamId) => {
            await ensureBeamSshConfig(beamId, 'example.beams.run');
            const config = fs.readFileSync(configPath, 'utf8');
            const beamIdx = config.indexOf(`Host vscode--${beamId}.example.beams.run`);
            assert.ok(beamIdx !== -1);
            assert.ok(beamIdx < config.indexOf('# Begin generated Teleport'), config);
            assert.ok(config.indexOf('# END Teleport Beams') > config.indexOf('# End generated Teleport'));
            return config;
        };
        const repaired = await check('beam-1');
        assert.match(repaired, /HostName beam-1\.example\.beams\.run\n    UserKnownHostsFile \/dev\/null\n    RemoteCommand bash\n\n# Begin/);
        await check('beam-2');
    } finally {
        if (originalHome === undefined) {
            delete process.env.HOME;
        } else {
            process.env.HOME = originalHome;
        }
        if (originalUserProfile === undefined) {
            delete process.env.USERPROFILE;
        } else {
            process.env.USERPROFILE = originalUserProfile;
        }
        fs.rmSync(testHome, { recursive: true, force: true });
    }
});

test('patches only the tsh section and keeps the first backup', async () => {
    const originalHome = process.env.HOME;
    const originalUserProfile = process.env.USERPROFILE;
    const testHome = fs.mkdtempSync(path.join(os.tmpdir(), 'beam-vs-code-'));
    const configPath = path.join(testHome, '.ssh', 'config');

    try {
        process.env.HOME = testHome;
        process.env.USERPROFILE = testHome;
        // Each form of the entry that follows the tsh section must end that section.
        for (const entry of ['Host db.example.beams.run', 'Match host *.corp.example.com', 'host gitlab.example.com', '  Host indented.example.com', 'Host=box.example.com', 'Match=host box.example.com']) {
            const userEntry = `${entry}\n    Port 2222\n    ProxyCommand ssh -W %h:%p bastion.example.com\n`;
            const originalConfig = [
                '# Begin generated Teleport configuration for example.beams.run by tsh',
                'Host *.example.beams.run !example.beams.run',
                '    Port 3022',
                '    ProxyCommand "/usr/local/bin/tsh" proxy ssh --cluster=example.beams.run --proxy=example.beams.run:443 %r@%h:%p',
                '# End generated Teleport configuration',
                '',
                userEntry,
            ].join('\n');
            fs.rmSync(path.dirname(configPath), { recursive: true, force: true });
            fs.mkdirSync(path.dirname(configPath));
            fs.writeFileSync(configPath, originalConfig);

            await ensureBeamSshConfig('beam-1', 'example.beams.run');
            const config = fs.readFileSync(configPath, 'utf8');
            assert.ok(config.endsWith(userEntry), `${entry}:\n${config}`);
            assert.doesNotMatch(config, /Port 3022/);
            assert.match(config, /alias=/);

            await ensureBeamSshConfig('beam-2', 'example.beams.run');
            assert.match(fs.readFileSync(configPath, 'utf8'), /Host vscode--beam-2\.example\.beams\.run/);
            assert.equal(fs.readFileSync(`${configPath}.teleport-beams.bak`, 'utf8'), originalConfig);
        }
    } finally {
        if (originalHome === undefined) {
            delete process.env.HOME;
        } else {
            process.env.HOME = originalHome;
        }
        if (originalUserProfile === undefined) {
            delete process.env.USERPROFILE;
        } else {
            process.env.USERPROFILE = originalUserProfile;
        }
        fs.rmSync(testHome, { recursive: true, force: true });
    }
});
