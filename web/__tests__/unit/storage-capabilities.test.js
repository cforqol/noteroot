import { jest } from '@jest/globals';
import { renderCapabilities, allCapabilitiesOk } from '../../lib/storage-capabilities.js';
import { probeS3 } from '../../lib/notes-api.js';

const PASS = (extra = {}) => ({
  addressing: 'path',
  probedAt: '2026-12-09T10:00:00Z',
  caps: {
    put: { ok: true }, get: { ok: true }, head: { ok: true }, delete: { ok: true }, 'list-v2': { ok: true },
    'conditional-writes': { ok: true }, ...extra,
  },
});

describe('renderCapabilities (#236)', () => {
  let box;
  beforeEach(() => { box = document.createElement('div'); });
  const item = (c) => box.querySelector(`li[data-capability="${c}"]`);

  test('lists every capability as text with works or missing', () => {
    renderCapabilities(box, PASS({ 'conditional-writes': { ok: false, reason: 'not honoured' } }));
    expect(box.querySelectorAll('li')).toHaveLength(6);
    expect(item('put').textContent).toBe('Write objects: works');
    expect(item('conditional-writes').textContent).toBe('Conditional writes (optional): missing (not honoured)');
    expect(item('conditional-writes').dataset.ok).toBe('false');
    expect(box.querySelector('ul').getAttribute('aria-label')).toBe('Storage capabilities');
  });

  test('a missing capability without a reason still reads as missing', () => {
    renderCapabilities(box, PASS({ get: { ok: false } }));
    expect(item('get').textContent).toBe('Read objects: missing');
  });

  test('without a result it says so', () => {
    renderCapabilities(box, null);
    expect(box.textContent).toBe('Not probed yet.');
    renderCapabilities(box, {});
    expect(box.textContent).toBe('Not probed yet.');
  });

  test('shows when it was probed, tolerates a bad date and a missing container', () => {
    renderCapabilities(box, PASS());
    expect(box.textContent).toMatch(/Probed /);
    renderCapabilities(box, PASS({}), null);
    const bad = { ...PASS(), probedAt: 'garbage' };
    renderCapabilities(box, bad);
    expect(box.textContent).not.toMatch(/Probed/);
    expect(() => renderCapabilities(null, PASS())).not.toThrow();
  });

  test('never renders anything but the given text (no markup injection)', () => {
    renderCapabilities(box, PASS({ put: { ok: false, reason: '<img src=x onerror=alert(1)>' } }));
    expect(box.querySelector('img')).toBeNull();
  });

  test('allCapabilitiesOk needs every capability', () => {
    expect(allCapabilitiesOk(PASS())).toBe(true);
    expect(allCapabilitiesOk(PASS({ put: { ok: false } }))).toBe(false);
    expect(allCapabilitiesOk(null)).toBe(false);
  });
});

describe('probeS3', () => {
  test('POSTs and returns the answer', async () => {
    const f = jest.fn(async () => ({
      ok: true, status: 200, headers: { get: () => '' },
      json: async () => ({ ok: true, probe: PASS() }),
    }));
    const res = await probeS3(f);
    expect(f.mock.calls[0][0]).toBe('/api/v1/integrations/s3/probe');
    expect(f.mock.calls[0][1].method).toBe('POST');
    expect(res.ok).toBe(true);
    expect(res.probe.caps.put.ok).toBe(true);
  });
});
