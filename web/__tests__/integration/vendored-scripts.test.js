/**
 * #345: no third-party script origin. Mermaid is vendored with its lazy chunks.
 */
import { readFileSync, existsSync, readdirSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const web = join(dirname(fileURLToPath(import.meta.url)), '..', '..');
const read = (p) => readFileSync(join(web, p), 'utf8');
const MM = 'lib/vendor/mermaid';

test('the app imports mermaid from its own origin, never from a CDN', () => {
  const app = read('app.js');
  expect(app).toContain('import("/lib/vendor/mermaid/mermaid.esm.min.mjs")');
  expect(app).not.toMatch(/cdn\.jsdelivr\.net/);
  expect(read('index.html')).not.toMatch(/https?:\/\/[^"']*\.(js|mjs)/);
});

test('every chunk the mermaid entry loads lazily is vendored', () => {
  const entry = read(`${MM}/mermaid.esm.min.mjs`);
  const wanted = [...entry.matchAll(/import\("(\.\/chunks\/[^"]+)"\)/g)].map((m) => m[1]);
  expect(wanted.length).toBeGreaterThan(20);
  for (const rel of wanted) expect(existsSync(join(web, MM, rel))).toBe(true);
});

test('vendored chunks import only vendored files, no remote module', () => {
  const dir = join(web, MM, 'chunks/mermaid.esm.min');
  for (const f of readdirSync(dir).filter((n) => n.endsWith('.mjs'))) {
    const src = readFileSync(join(dir, f), 'utf8');
    expect(src).not.toMatch(/(?:from|import\()\s*["']https?:/);
  }
});

test('the licence and version note are shipped', () => {
  expect(read(`${MM}/LICENSE`)).toMatch(/MIT/);
  expect(read(`${MM}/README.md`)).toContain('11.17.2');
});

test('the service worker precaches the entry and the flowchart and sequence chunks', () => {
  const sw = read('sw.js');
  expect(sw).toContain('"/lib/vendor/mermaid/mermaid.esm.min.mjs"');
  expect(sw).toMatch(/flowDiagram-[A-Z0-9]+\.mjs/);
  expect(sw).toMatch(/sequenceDiagram-[A-Z0-9]+\.mjs/);
});
