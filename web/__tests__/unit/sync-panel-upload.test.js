/**
 * Queued image uploads in the pending-changes list (#157): the row, Retry, and
 * the Discard text that says what happens to the placeholder.
 */
import { jest } from '@jest/globals';
import { createSyncPanel } from '../../lib/sync-panel.js';

const NOW = 10_000_000;
const tick = () => new Promise((r) => setTimeout(r, 0));
const settle = async () => { for (let i = 0; i < 8; i++) await tick(); };
const $q = (sel) => document.querySelector(sel);
const $a = (sel) => [...document.querySelectorAll(sel)];
const dialog = () => $q('.modal.dialog');
const dialogButton = (text) => $a('.modal.dialog button').find((b) => b.textContent === text);
const submit = () => dialog().querySelector('form').dispatchEvent(new Event('submit', { cancelable: true }));

const upload = (extra = {}) => ({
  seq: 3, opId: 'u3', type: 'upload', slug: 'nb', path: 'a.md', name: 'cat.png', size: 2 * 1024 * 1024,
  state: 'pending', attempts: 0, nextAttemptAt: 0, createdAt: NOW - 60000, ...extra,
});

function setup(ops, state = { state: 'idle', counts: {} }) {
  const engine = {
    ops,
    state,
    getState: () => engine.state,
    listOps: jest.fn(async () => engine.ops.map((o) => ({ ...o }))),
    subscribe: jest.fn(() => () => {}),
    retryOp: jest.fn(async () => true),
    discardOp: jest.fn(async () => true),
    replayNow: jest.fn(async () => {}),
  };
  const conflicts = { list: jest.fn(async () => []), get: jest.fn(async () => null) };
  const toast = jest.fn();
  const panel = createSyncPanel({
    engine, conflicts, createNote: jest.fn(), toast, onChanged: jest.fn(), target: new EventTarget(), now: () => NOW,
  });
  return { panel, engine, toast };
}

beforeEach(() => {
  document.body.innerHTML = '<button id="opener">sync</button>';
});

describe('an image row', () => {
  test('shows the file, its size and that it waits', async () => {
    const { panel } = setup([upload()]);
    await panel.open();
    const row = $q('.sync-item[data-seq="3"]');
    expect(row.querySelector('.sync-item-type').textContent).toBe('Image');
    expect(row.querySelector('.sync-item-target').textContent).toBe('cat.png (2.0 MB)');
    expect(row.querySelector('.sync-item-meta').textContent).toContain('Waiting');
    panel.close();
  });

  test('shows how far the upload in flight is', async () => {
    const { panel } = setup([upload({ state: 'inflight' })], { state: 'running', counts: {}, progress: { seq: 3, pct: 42 } });
    await panel.open();
    expect($q('.sync-item[data-seq="3"] .sync-item-meta').textContent).toContain('Uploading 42%');
    panel.close();
  });

  test('a refused one says why, in words, and offers Retry and Discard', async () => {
    const { panel, engine } = setup([upload({ state: 'failed', lastError: { kind: 'http', status: 507, reason: 'quota' } })]);
    await panel.open();
    const row = $q('.sync-item[data-seq="3"]');
    expect(row.classList.contains('needs-attention')).toBe(true);
    expect(row.querySelector('.sync-item-error').textContent).toMatch(/quota is full/);
    row.querySelector('[data-key="op-3-retry"]').click();
    await settle();
    expect(engine.retryOp).toHaveBeenCalledWith(3);
    panel.close();
  });
});

describe('discarding an image', () => {
  test('says what happens to the placeholder and offers no "keep my text" box', async () => {
    const { panel, engine, toast } = setup([upload({ state: 'failed', lastError: { kind: 'http', status: 413, reason: 'too-large' } })]);
    await panel.open();
    $q('[data-key="op-3-discard"]').click();
    await settle();
    expect(dialog().querySelector('h2').textContent).toBe('Discard this image?');
    expect(dialog().textContent).toContain('cat.png');
    expect(dialog().textContent).toMatch(/never be uploaded/);
    expect(dialog().textContent).toMatch(/plain text/);
    expect(dialog().querySelector('input[type="checkbox"]')).toBeNull();
    submit();
    await settle();
    expect(engine.discardOp).toHaveBeenCalledWith(3, {});
    expect(toast).not.toHaveBeenCalled();
    panel.close();
  });

  test('Cancel changes nothing', async () => {
    const { panel, engine } = setup([upload()]);
    await panel.open();
    $q('[data-key="op-3-discard"]').click();
    await settle();
    dialogButton('Cancel').click();
    await settle();
    expect(engine.discardOp).not.toHaveBeenCalled();
    panel.close();
  });
});
