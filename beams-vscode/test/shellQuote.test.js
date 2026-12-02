const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const test = require('node:test');

const { shellSingleQuote, shellQuotePath } = require('../out/tsh');

// `tsh beams exec` joins argv into one shell line, so a quoted value must come back out of a
// shell unchanged: no word splitting, no command substitution, no early end of quote.
test('shellSingleQuote survives a shell unchanged', () => {
    for (const value of ['my project', "it's", '$(id)', '`id`', '', "a 'b' $(c) `d` \"e\" \\f $HOME *"]) {
        const line = ['printf', '%s', shellSingleQuote(value)].join(' ');
        assert.equal(execFileSync('sh', ['-c', line]).toString(), value);
    }
});

test('shellQuotePath lets a leading ~ or $HOME expand and quotes the rest', () => {
    const env = { ...process.env, HOME: '/h' };
    for (const [value, expected] of [['~', '/h'], ['~/', '/h/'], ['~/my proj', '/h/my proj'], ['$HOME/x $(id)', '/h/x $(id)'], ['/a b/~', '/a b/~'], ['~x', '~x']]) {
        const line = ['printf', '%s', shellQuotePath(value)].join(' ');
        assert.equal(execFileSync('sh', ['-c', line], { env }).toString(), expected);
    }
});
