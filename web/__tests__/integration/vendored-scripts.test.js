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

test('D2 is vendored with its licence and loaded from the app origin only (#353)', () => {
  const app = read('app.js');
  expect(app).toContain('import("/lib/vendor/d2/index.js")');
  expect(read('lib/vendor/d2/README.md')).toContain('0.3.0');
  expect(read('lib/vendor/d2/LICENSE.txt')).toMatch(/Mozilla Public License/);
  expect(read('lib/vendor/d2/THIRD_PARTY_NOTICES.txt').length).toBeGreaterThan(1000);
  const src = read('lib/vendor/d2/index.js');
  expect(src).not.toMatch(/(?:from|import\()\s*["']https?:/);
  expect(src).not.toMatch(/sourceMappingURL/);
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
