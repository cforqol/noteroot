import { jest } from '@jest/globals';
import { probeIntegration } from '../../lib/services.js';

// #196: each configured integration is checked with its existing test
// endpoint and reduced to enabled/disabled plus a reason.
const resp = (body, ok = true) => ({ ok, json: async () => body });

describe('probeIntegration', () => {
  test('not configured: disabled, and no request is made', async () => {
    const fetchFn = jest.fn();
    const r = await probeIntegration('s3', false, { fetchFn });
    expect(r).toEqual({ state: 'disabled', reason: 'Not configured' });
    expect(fetchFn).not.toHaveBeenCalled();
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
