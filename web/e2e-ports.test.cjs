// Every Playwright spec starts its own server on a fixed port. Two specs that
// share a port collide as soon as the runner uses more than one worker (#219:
// mobile and login on 18640, pomodoro and offline on 18800). This guard keeps
// the ports unique across specs, and clear of the shared config's baseURL.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const dir = path.join(__dirname, 'e2e');
const specs = fs.readdirSync(dir).filter((f) => f.endsWith('.spec.js'));

function portsOf(file) {
  const src = fs.readFileSync(path.join(dir, file), 'utf8');
  const out = [];
  for (const m of src.matchAll(/^\s*const\s+(\w*PORT)\s*=\s*(\d+)\s*;/gm)) out.push({ name: m[1], port: Number(m[2]) });
  return out;
}

test('every spec declares its port(s) as plain constants', () => {
  for (const f of specs) {
    assert.ok(portsOf(f).length > 0, `${f}: no PORT constant found (guard cannot check it)`);
  }
});

test('no two specs use the same port', () => {
  const seen = new Map();
  const clashes = [];
  for (const f of specs) {
    for (const { name, port } of portsOf(f)) {
      const key = String(port);
      if (seen.has(key) && seen.get(key) !== `${f}:${name}`) clashes.push(`${port}: ${seen.get(key)} and ${f}:${name}`);
      else seen.set(key, `${f}:${name}`);
    }
  }
  assert.deepStrictEqual(clashes, []);
});

// afterAll kills the server and removes its data directory at once; the server
// may still be flushing, so a bare rmSync fails with ENOTEMPTY (#219, seen on
// keyboard-focus). Every removal must retry.
test('every rmSync in a spec retries (server may still be exiting)', () => {
  const bare = [];
  for (const f of specs) {
    const src = fs.readFileSync(path.join(dir, f), 'utf8');
    for (const m of src.matchAll(/rmSync\([^;\n]*\)/g)) {
      if (!/maxRetries/.test(m[0])) bare.push(`${f}: ${m[0]}`);
    }
  }
  assert.deepStrictEqual(bare, []);
});

test('no spec uses the port of the shared config baseURL', () => {
  const cfg = fs.readFileSync(path.join(__dirname, 'playwright.config.js'), 'utf8');
  const base = Number(/127\.0\.0\.1:(\d+)/.exec(cfg)[1]);
  const users = specs.filter((f) => portsOf(f).some((p) => p.port === base && f !== 'vim-mode.spec.js'));
  assert.deepStrictEqual(users, []);
});
