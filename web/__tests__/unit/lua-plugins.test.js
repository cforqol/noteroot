import { luaPluginState, luaPluginRow } from '../../lib/lua-plugins.js';

// Field names are the ones internal/plugins Info sends (json tags).
const loaded = { name: 'word-count', version: '1.0.0', description: 'Counts words', permissions: [], risk: 'low', enabled: true, loaded: true };
const broken = { name: 'bad-one', enabled: true, loaded: false, problem: 'manifest: version is required' };
const disabled = { name: 'tagger', version: '0.1.0', description: 'Tags notes', permissions: [], enabled: false, loaded: false };

describe('luaPluginState (#176)', () => {
  test('loaded, error and disabled are told apart using the real API fields', () => {
    expect(luaPluginState(loaded)).toBe('loaded');
    expect(luaPluginState(broken)).toBe('error');
    expect(luaPluginState(disabled)).toBe('disabled');
  });

  test('a loaded plugin is never reported as an error', () => {
    expect(luaPluginState({ ...loaded, problem: 'stale' })).toBe('loaded');
  });
});

describe('luaPluginRow (#176)', () => {
  const parts = (row) => ({
    badge: row.querySelector('.plugin-badge'),
    name: row.querySelector('.plugin-name').textContent,
    desc: row.querySelector('.plugin-desc').textContent,
  });

  test('loaded plugin shows the ok badge and its description', () => {
    const p = parts(luaPluginRow(loaded));
    expect(p.badge.className).toBe('plugin-badge badge-ok');
    expect(p.badge.textContent).toBe('loaded');
    expect(p).toMatchObject({ name: 'word-count', desc: 'Counts words' });
  });

  test('a plugin with a problem shows the error badge and the problem text', () => {
    const p = parts(luaPluginRow(broken));
    expect(p.badge.className).toBe('plugin-badge badge-err');
    expect(p.badge.textContent).toBe('error');
    expect(p.desc).toBe('Error: manifest: version is required');
  });

  test('a disabled plugin shows the off badge and no error text', () => {
    const p = parts(luaPluginRow(disabled));
    expect(p.badge.className).toBe('plugin-badge badge-off');
    expect(p.badge.textContent).toBe('disabled');
    expect(p.desc).toBe('Tags notes');
    expect(p.desc).not.toContain('Error');
  });

  test('a broken plugin whose manifest has no name still gets a label', () => {
    expect(parts(luaPluginRow({ problem: 'bad toml', enabled: true, loaded: false })).name).toBe('(unnamed plugin)');
  });

  test('problem text is rendered as text, never as markup', () => {
    const row = luaPluginRow({ name: 'x', problem: '<img src=x onerror=alert(1)>' });
    expect(row.querySelector('img')).toBeNull();
    expect(row.querySelector('.plugin-desc').textContent).toContain('<img');
  });
});
