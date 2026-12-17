import { readFileSync, existsSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';

const webDir = join(dirname(fileURLToPath(import.meta.url)), '..', '..');
const manifest = JSON.parse(readFileSync(join(webDir, 'manifest.json'), 'utf8'));
const html = readFileSync(join(webDir, 'index.html'), 'utf8');

// Reads width and height from the IHDR chunk of a PNG file.
function pngSize(file) {
  const b = readFileSync(file);
  expect(b.subarray(0, 8).toString('hex')).toBe('89504e470d0a1a0a');
  expect(b.subarray(12, 16).toString('ascii')).toBe('IHDR');
  return [b.readUInt32BE(16), b.readUInt32BE(20)];
}

const local = (src) => join(webDir, src.replace(/^\//, ''));

test('manifest has the install fields', () => {
  expect(manifest.id).toBeTruthy();
  expect(manifest.start_url).toBe('/');
  expect(manifest.scope).toBe('/');
  expect(manifest.display).toBe('standalone');
  expect(manifest.background_color).toBe('#1e1e2e');
  expect(manifest.theme_color).toBe('#1e1e2e');
  expect(manifest.name).toBeTruthy();
  expect(manifest.short_name).toBeTruthy();
});

test('every declared icon exists with the declared size', () => {
  for (const ic of manifest.icons) {
    expect(existsSync(local(ic.src))).toBe(true);
    if (ic.type === 'image/png') {
      const [w, h] = pngSize(local(ic.src));
      expect(ic.sizes).toBe(`${w}x${h}`);
    }
  }
});

test('has PNG 192 and 512 icons, an SVG and a maskable icon', () => {
  const has = (sizes, purpose) => manifest.icons.some((i) => i.type === 'image/png'
    && i.sizes === sizes && (i.purpose || 'any').split(' ').includes(purpose));
  expect(has('192x192', 'any')).toBe(true);
  expect(has('512x512', 'any')).toBe(true);
  expect(has('512x512', 'maskable')).toBe(true);
  expect(manifest.icons.some((i) => i.type === 'image/svg+xml' && i.src === '/icon.svg')).toBe(true);
});

test('maskable icons are not also declared any', () => {
  for (const ic of manifest.icons) {
    if ((ic.purpose || '').includes('maskable')) expect(ic.purpose).toBe('maskable');
  }
});

test('index.html links the apple touch icon and iOS web-app tags', () => {
  const m = html.match(/<link rel="apple-touch-icon" href="([^"]+)"/);
  expect(m).not.toBeNull();
  expect(pngSize(local(m[1]))).toEqual([180, 180]);
  expect(html).toMatch(/<meta name="apple-mobile-web-app-capable" content="yes">/);
  expect(html).toMatch(/<meta name="mobile-web-app-capable" content="yes">/);
  expect(html).toMatch(/<meta name="theme-color" content="#1e1e2e">/);
  expect(html).toMatch(/<meta name="apple-mobile-web-app-title" content="noteroot">/);
});

test('manifest link sends credentials so install works behind forward-auth', () => {
  expect(html).toMatch(/<link rel="manifest" href="\/manifest\.json" crossorigin="use-credentials">/);
});

test('status bar style does not overlap the page unless safe areas are handled', () => {
  const style = html.match(/name="apple-mobile-web-app-status-bar-style" content="([a-z-]+)"/)[1];
  expect(style).toBe('default');
  if (style === 'black-translucent') {
    expect(html).toMatch(/viewport-fit=cover/);
    expect(readFileSync(join(webDir, 'style.css'), 'utf8')).toMatch(/safe-area-inset/);
  }
});
