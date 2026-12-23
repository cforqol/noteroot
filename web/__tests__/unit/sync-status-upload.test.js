/**
 * How queued image uploads read in the pending-changes list (#157).
 */
import { describeOp, describeError, describeOpType, sizeText } from '../../lib/sync-status.js';

const NOW = 1_000_000;
const up = {
  seq: 7, type: 'upload', path: 'a.md', name: 'cat.png', size: 2.1 * 1024 * 1024, state: 'pending', createdAt: NOW - 1000, nextAttemptAt: 0,
};

describe('sizeText', () => {
  test('bytes, KB, MB, with one decimal from KB up', () => {
    expect(sizeText(512)).toBe('512 B');
    expect(sizeText(1536)).toBe('1.5 KB');
    expect(sizeText(2.1 * 1024 * 1024)).toBe('2.1 MB');
    expect(sizeText(undefined)).toBe('');
    expect(sizeText(-1)).toBe('');
  });
});

describe('an image row', () => {
  test('is named by its file and size, waits, cannot keep text', () => {
    expect(describeOpType(up)).toBe('Image');
    expect(describeOp(up, NOW)).toMatchObject({
      type: 'Image', target: 'cat.png (2.1 MB)', state: 'Waiting', error: null, hasText: false, image: true,
      needsAttention: false, canRetry: false, canDiscard: true,
    });
  });

  test('without a size, only the name', () => {
    expect(describeOp({ ...up, size: undefined }, NOW).target).toBe('cat.png');
  });

  test('the one being sent shows its percentage; another row does not', () => {
    const sending = { ...up, state: 'inflight' };
    expect(describeOp(sending, NOW, { seq: 7, pct: 42 })).toMatchObject({ state: 'Uploading 42%', canDiscard: false });
    expect(describeOp(sending, NOW, { seq: 8, pct: 42 }).state).toBe('Sending');
    expect(describeOp(sending, NOW, null).state).toBe('Sending');
    expect(describeOp(up, NOW, { seq: 7, pct: 42 }).state).toBe('Waiting');
  });

  test.each([
    ['too-large', /too large/],
    ['type', /not allow/],
    ['quota', /quota is full.*Retry/s],
    ['checksum', /changed/],
    ['locked', /locked/],
    ['rejected', /did not accept/],
  ])('a refusal with reason %s is explained', (reason, text) => {
    const row = describeOp({ ...up, state: 'failed', lastError: { kind: 'http', status: 413, reason } }, NOW);
    expect(row.error).toMatch(text);
    expect(row).toMatchObject({ needsAttention: true, canRetry: true, canDiscard: true });
  });

  test('an unknown refusal keeps the generic text', () => {
    expect(describeError({ ...up, lastError: { kind: 'http', status: 403 } })).toBe('The server refused this change (HTTP 403).');
  });

  test('a damaged or missing local image is explained', () => {
    expect(describeError({ ...up, lastError: { kind: 'local-corrupt' } })).toMatch(/damaged on this device/);
    expect(describeError({ ...up, lastError: { kind: 'local-missing' } })).toMatch(/image .*missing/i);
    expect(describeError({ type: 'update', lastError: { kind: 'local-missing' } })).toMatch(/note is missing/);
  });
});

describe('the note edit that waits for an image', () => {
  const edit = { seq: 2, type: 'update', path: 'a.md', state: 'pending', createdAt: NOW, nextAttemptAt: 0 };

  test('says so', () => {
    expect(describeOp({ ...edit, lastError: { kind: 'waiting-upload' } }, NOW)).toMatchObject({
      state: 'Waiting for image upload', error: null,
    });
  });
});
