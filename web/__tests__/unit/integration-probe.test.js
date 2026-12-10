import { jest } from '@jest/globals';
import {
  probeIntegration,
  integrationHealth,
  isIntegrationUsable,
  resetIntegrationHealth,
  logIntegrationBlocked,
} from '../../lib/services.js';

// #196: each configured integration is checked with its existing test
// endpoint and reduced to enabled/disabled plus a reason. A
// not-configured integration is not checked and has no status (#193).
// #197: the last result gates the features that depend on it.
const resp = (body, ok = true) => ({ ok, json: async () => body });

beforeEach(() => resetIntegrationHealth());

describe('probeIntegration', () => {
  test('not configured: no status, and no request is made', async () => {
    const fetchFn = jest.fn();
    const r = await probeIntegration('s3', false, { fetchFn, log: jest.fn() });
    expect(r).toEqual({ state: 'none', reason: '' });
    expect(fetchFn).not.toHaveBeenCalled();
    expect(integrationHealth('s3')).toBeUndefined();
  });

  test('configured and test ok: enabled', async () => {
    const fetchFn = jest.fn().mockResolvedValue(resp({ ok: true }));
    const r = await probeIntegration('slink', true, { fetchFn });
    expect(r).toEqual({ state: 'enabled', reason: '' });
    expect(fetchFn).toHaveBeenCalledWith('/api/v1/integrations/slink/test');
  });

  test('configured and test reports an error: disabled with the reason', async () => {
    const fetchFn = jest.fn().mockResolvedValue(resp({ ok: false, error: 'bucket missing' }));
    expect(await probeIntegration('s3', true, { fetchFn })).toEqual({ state: 'disabled', reason: 'bucket missing' });
  });

  test('error without a message gets a generic reason', async () => {
    const fetchFn = jest.fn().mockResolvedValue(resp({ ok: false }));
    expect((await probeIntegration('karakeep', true, { fetchFn })).reason).toBe('Connection test failed');
  });

  test('HTTP failure with an unparsable body: disabled', async () => {
    const bad = { ok: false, status: 502, json: async () => { throw new Error('x'); } };
    const r = await probeIntegration('karakeep', true, { fetchFn: jest.fn().mockResolvedValue(bad) });
    expect(r).toEqual({ state: 'disabled', reason: 'Connection test failed' });
  });

  test('network error: disabled with its message', async () => {
    const fetchFn = jest.fn().mockRejectedValue(new Error('offline'));
    expect(await probeIntegration('s3', true, { fetchFn })).toEqual({ state: 'disabled', reason: 'offline' });
  });

  test('logs the outcome without secrets', async () => {
    const log = jest.fn();
    await probeIntegration('s3', true, { fetchFn: jest.fn().mockResolvedValue(resp({ ok: true })), log });
    expect(log).toHaveBeenCalledWith('[integrations] check', expect.objectContaining({ name: 's3', state: 'enabled' }));
  });
});

describe('integration health gates features (#197)', () => {
  const integ = { slink: true, karakeep: true, s3: false };

  test('unknown health (not probed yet) does not block a configured integration', () => {
    expect(isIntegrationUsable(integ, 'slink')).toBe(true);
  });

  test('not configured is never usable', () => {
    expect(isIntegrationUsable(integ, 's3')).toBe(false);
  });

  test('a failed check makes it unusable and remembers the reason', async () => {
    const fetchFn = jest.fn().mockResolvedValue(resp({ ok: false, error: 'unauthorized' }));
    await probeIntegration('karakeep', true, { fetchFn, log: jest.fn() });
    expect(isIntegrationUsable(integ, 'karakeep')).toBe(false);
    expect(integrationHealth('karakeep')).toEqual({ state: 'disabled', reason: 'unauthorized' });
    expect(isIntegrationUsable(integ, 'slink')).toBe(true);
  });

  test('a later successful check makes it usable again', async () => {
    const bad = jest.fn().mockResolvedValue(resp({ ok: false, error: 'down' }));
    const good = jest.fn().mockResolvedValue(resp({ ok: true }));
    await probeIntegration('slink', true, { fetchFn: bad, log: jest.fn() });
    expect(isIntegrationUsable(integ, 'slink')).toBe(false);
    await probeIntegration('slink', true, { fetchFn: good, log: jest.fn() });
    expect(isIntegrationUsable(integ, 'slink')).toBe(true);
  });

  test('reconfiguring away clears a stale failure', async () => {
    const bad = jest.fn().mockResolvedValue(resp({ ok: false, error: 'down' }));
    await probeIntegration('slink', true, { fetchFn: bad, log: jest.fn() });
    await probeIntegration('slink', false, { fetchFn: jest.fn(), log: jest.fn() });
    expect(integrationHealth('slink')).toBeUndefined();
  });

  test('logIntegrationBlocked logs name, feature and reason, nothing else', async () => {
    const fetchFn = jest.fn().mockResolvedValue(resp({ ok: false, error: 'down' }));
    await probeIntegration('slink', true, { fetchFn, log: jest.fn() });
    const log = jest.fn();
    const msg = logIntegrationBlocked('slink', 'image upload', { log });
    expect(log).toHaveBeenCalledWith('[integrations] blocked', { name: 'slink', feature: 'image upload', reason: 'down' });
    expect(msg).toBe('Slink is disabled (down): image upload is unavailable.');
  });

  test('logIntegrationBlocked copes with an unprobed integration', () => {
    const msg = logIntegrationBlocked('karakeep', 'archiving', { log: jest.fn() });
    expect(msg).toBe('Karakeep is disabled: archiving is unavailable.');
  });
});
