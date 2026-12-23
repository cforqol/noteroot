/** @jest-environment jsdom */
import { jest } from '@jest/globals';
import { openRecorder } from '../../lib/recorder-ui.js';
import { MAX_RECORDING_MS } from '../../lib/recorder.js';

const flush = () => new Promise((r) => setTimeout(r, 0));

function fakeStream() {
  const tracks = [{
    stopped: 0,
    stop() { this.stopped += 1; },
    onEnded: [],
    addEventListener(t, fn) { if (t === 'ended') this.onEnded.push(fn); },
  }];
  return { tracks, getTracks: () => tracks };
}

function makeMR() {
  const made = [];
  class FakeMR {
    constructor() { this.state = 'inactive'; made.push(this); }
    start() { this.state = 'recording'; }
    pause() { this.state = 'paused'; }
    resume() { this.state = 'recording'; }
    stop() {
      this.state = 'inactive';
      this.ondataavailable?.({ data: new Blob([new Uint8Array(40)]) });
      this.onstop?.();
    }
    emit(n) { this.ondataavailable?.({ data: new Blob([new Uint8Array(n)]) }); }
  }
  FakeMR.isTypeSupported = (t) => t === 'audio/webm;codecs=opus';
  FakeMR.made = made;
  return FakeMR;
}

function makeWin(over = {}) {
  const stream = fakeStream();
  const MR = makeMR();
  const win = {
    navigator: { onLine: true, mediaDevices: { getUserMedia: jest.fn(async () => stream) } },
    MediaRecorder: MR,
    URL: { createObjectURL: jest.fn(() => 'blob:preview'), revokeObjectURL: jest.fn() },
    File: window.File,
    addEventListener: (...a) => window.addEventListener(...a),
    removeEventListener: (...a) => window.removeEventListener(...a),
    ...over,
  };
  return { win, stream, MR };
}

const deps = (extra = {}) => ({ setInterval: () => 1, clearInterval: () => {}, ...extra });
const q = (sel) => document.querySelector(sel);
const btn = (label) => [...document.querySelectorAll('button')].filter((b) => b.textContent === label).pop();
const click = (label) => btn(label).click();

function open(extra = {}, winOver = {}) {
  const env = makeWin(winOver);
  const commit = extra.commit || jest.fn(async () => {});
  const done = openRecorder({
    title: 'Record voice', okLabel: 'Insert', commit, now: () => new Date(2026, 11, 22, 14, 3), deps: deps(extra.deps), ...extra,
  }, document, env.win);
  return { ...env, commit, done };
}

async function recordAndStop(env) {
  click('Record');
  await flush();
  env.MR.made[0].emit(60);
  click('Stop');
  await flush();
}

// A dialog left open keeps its document listeners: close each one properly.
afterEach(async () => {
  for (let i = 0; i < 3 && q('[aria-label="Record voice"]'); i += 1) {
    const dlg = q('[aria-label="Record voice"]');
    const cancel = [...dlg.querySelectorAll('button')].find((b) => b.textContent === 'Cancel');
    if (cancel.disabled) break;
    cancel.click();
    await flush();
    if (document.querySelectorAll('[role=dialog]').length > 1) btn('Discard').click();
    await flush();
  }
  document.body.replaceChildren();
});

test('opens idle: Record is ready, nothing is saved, the microphone is not asked for', () => {
  const env = open();
  expect(q('[role=dialog]').getAttribute('aria-label')).toBe('Record voice');
  expect(btn('Record').hidden).toBe(false);
  expect(btn('Stop').hidden).toBe(true);
  expect(btn('Insert').disabled).toBe(true);
  expect(document.activeElement).toBe(btn('Record'));
  expect(env.win.navigator.mediaDevices.getUserMedia).not.toHaveBeenCalled();
  expect(q('.rec-status').getAttribute('aria-live')).toBe('polite');
  expect(q('.rec-body').textContent).toMatch(/Nothing is sent until you press Insert/);
});

test('record, pause, resume, stop, preview, then Insert uploads the named file', async () => {
  const env = open();
  click('Record');
  await flush();
  expect(env.win.navigator.mediaDevices.getUserMedia).toHaveBeenCalledWith({ audio: true });
  expect(q('.rec-badge').textContent).toBe('Recording');
  expect(q('.rec-live')).not.toBeNull();
  expect(document.activeElement).toBe(btn('Pause'));
  click('Pause');
  expect(q('.rec-badge').textContent).toBe('Paused');
  expect(document.activeElement).toBe(btn('Resume'));
  click('Resume');
  expect(q('.rec-badge').textContent).toBe('Recording');
  env.MR.made[0].emit(60);
  click('Stop');
  await flush();
  expect(q('.rec-status').textContent).toMatch(/Listen, then save/);
  expect(q('.rec-preview').hidden).toBe(false);
  expect(q('.rec-preview').getAttribute('src')).toBe('blob:preview');
  expect(btn('Insert').disabled).toBe(false);
  expect(env.stream.tracks[0].stopped).toBe(1);
  expect(env.win.URL.createObjectURL).toHaveBeenCalledTimes(1);

  click('Insert');
  expect(await env.done).toBe(true);
  const { file, name, durationMs, startedAt } = env.commit.mock.calls[0][0];
  expect(startedAt).toEqual(new Date(2026, 11, 22, 14, 3));
  expect(file.name).toBe('voice-2026-12-22-1403.webm');
  expect(file.type).toBe('audio/webm');
  expect(file.size).toBe(100);
  expect(name).toBe('');
  expect(typeof durationMs).toBe('number');
  expect(q('[role=dialog]')).toBeNull();
  expect(env.win.URL.revokeObjectURL).toHaveBeenCalledWith('blob:preview');
});

test('a new voice note asks for a name and passes it on', async () => {
  const env = open({ nameField: { label: 'Note name', value: 'Voice note 2026-12-22 1403' }, okLabel: 'Save' });
  await recordAndStop(env);
  const input = q('input[name=name]');
  expect(input.value).toBe('Voice note 2026-12-22 1403');
  input.value = '   ';
  click('Save');
  expect(q('.dialog-error').textContent).toMatch(/name/);
  expect(env.commit).not.toHaveBeenCalled();
  input.value = ' My talk ';
  click('Save');
  await env.done;
  expect(env.commit.mock.calls[0][0].name).toBe('My talk');
});

test('a failed save keeps the take open with Retry; the second try succeeds', async () => {
  const commit = jest.fn()
    .mockRejectedValueOnce(new Error('note exists'))
    .mockRejectedValueOnce(new Error(''))
    .mockResolvedValueOnce(undefined);
  const env = open({ commit });
  await recordAndStop(env);
  click('Insert');
  await flush();
  expect(q('.dialog-error').hidden).toBe(false);
  expect(q('.dialog-error').textContent).toMatch(/note exists.*kept/);
  expect(btn('Retry')).toBeDefined();
  expect(btn('Retry').disabled).toBe(false);
  expect(q('[role=dialog]')).not.toBeNull();
  click('Retry');
  await flush();
  expect(q('.dialog-error').textContent).toMatch(/the upload failed/);
  click('Retry');
  expect(await env.done).toBe(true);
  expect(commit).toHaveBeenCalledTimes(3);
});

test('while saving, Cancel, Discard, Escape and the backdrop do nothing', async () => {
  let release;
  const commit = jest.fn(() => new Promise((r) => { release = r; }));
  const env = open({ commit });
  await recordAndStop(env);
  click('Insert');
  expect(btn('Saving…').disabled).toBe(true);
  expect(btn('Cancel').disabled).toBe(true);
  expect(btn('Discard').disabled).toBe(true);
  btn('Saving…').click(); // a second press is ignored
  document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
  q('.modal-backdrop').click();
  await flush();
  expect(document.querySelectorAll('[role=dialog]').length).toBe(1);
  expect(q('[role=dialog]')).not.toBeNull();
  expect(commit).toHaveBeenCalledTimes(1);
  release();
  expect(await env.done).toBe(true);
});

test('offline: nothing is sent, Download is offered, and it saves when the connection returns', async () => {
  const env = open();
  await recordAndStop(env);
  env.win.navigator.onLine = false;
  click('Insert');
  expect(env.commit).not.toHaveBeenCalled();
  expect(q('.dialog-error').textContent).toMatch(/offline/);
  const dl = q('a.btn');
  expect(dl.hidden).toBe(false);
  expect(dl.getAttribute('href')).toBe('blob:preview');
  expect(dl.getAttribute('download')).toBe('voice-2026-12-22-1403.webm');
  env.win.navigator.onLine = true;
  window.dispatchEvent(new Event('online'));
  expect(await env.done).toBe(true);
  expect(env.commit).toHaveBeenCalledTimes(1);
});

test('an online event with nothing waiting does nothing', async () => {
  const env = open();
  await recordAndStop(env);
  window.dispatchEvent(new Event('online'));
  expect(env.commit).not.toHaveBeenCalled();
  click('Cancel');
  await flush();
  click('Discard');
  await env.done;
});

test('closing with no take needs no confirmation', async () => {
  const env = open();
  click('Cancel');
  expect(await env.done).toBe(false);
  expect(q('[role=dialog]')).toBeNull();
  expect(env.commit).not.toHaveBeenCalled();
});

test('closing with a take asks first; keeping it leaves the dialog open', async () => {
  const env = open();
  await recordAndStop(env);
  click('Cancel');
  await flush();
  expect(document.querySelectorAll('[role=dialog]').length).toBe(2);
  expect(q('.modal:last-of-type h2').textContent).toBe('Discard this recording?');
  await flush();
  document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })); // closes the confirm only
  await flush();
  expect(document.querySelectorAll('[role=dialog]').length).toBe(1);
  expect(q('.rec-preview').hidden).toBe(false);
  expect(env.stream.tracks[0].stopped).toBe(1);
});

test('confirming the discard closes, frees the preview and resolves false', async () => {
  const env = open();
  await recordAndStop(env);
  document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true }));
  await flush();
  await flush();
  click('Discard'); // the confirm's button, the last one
  expect(await env.done).toBe(false);
  expect(q('[role=dialog]')).toBeNull();
  expect(env.win.URL.revokeObjectURL).toHaveBeenCalledWith('blob:preview');
  expect(env.commit).not.toHaveBeenCalled();
});

test('the backdrop and other keys: only Escape and the backdrop close', async () => {
  const env = open();
  document.dispatchEvent(new KeyboardEvent('keydown', { key: 'a', bubbles: true }));
  await flush();
  expect(q('[role=dialog]')).not.toBeNull();
  q('.modal-backdrop').click();
  expect(await env.done).toBe(false);
});

test('closing while recording stops the microphone', async () => {
  const env = open();
  click('Record');
  await flush();
  click('Cancel');
  await flush();
  click('Discard');
  expect(await env.done).toBe(false);
  expect(env.stream.tracks[0].stopped).toBeGreaterThanOrEqual(1);
});

test('Discard throws the take away and Record starts a fresh one', async () => {
  const env = open();
  await recordAndStop(env);
  click('Discard');
  await flush();
  click('Discard'); // confirm
  await flush();
  expect(btn('Record').hidden).toBe(false);
  expect(q('.rec-preview').hidden).toBe(true);
  expect(btn('Insert').disabled).toBe(true);
  expect(document.activeElement).toBe(btn('Record'));
  click('Record');
  await flush();
  expect(env.win.navigator.mediaDevices.getUserMedia).toHaveBeenCalledTimes(2);
});

test('declining the Discard keeps the take', async () => {
  const env = open();
  await recordAndStop(env);
  click('Discard');
  await flush();
  click('Cancel'); // the confirm's Cancel
  await flush();
  expect(q('.rec-preview').hidden).toBe(false);
  expect(btn('Insert').disabled).toBe(false);
});

test('a blocked microphone shows a message and offers Record again', async () => {
  const env = open({}, {
    navigator: { onLine: true, mediaDevices: { getUserMedia: jest.fn(async () => { throw Object.assign(new Error('x'), { name: 'NotAllowedError' }); }) } },
  });
  click('Record');
  await flush();
  expect(q('.dialog-error').hidden).toBe(false);
  expect(q('.dialog-error').textContent).toMatch(/blocked/);
  expect(btn('Record').hidden).toBe(false);
  expect(document.activeElement).not.toBe(btn('Pause'));
  click('Cancel');
  expect(await env.done).toBe(false);
});

test('leaving the page stops the microphone', async () => {
  const env = open();
  click('Record');
  await flush();
  window.dispatchEvent(new Event('pagehide'));
  expect(env.stream.tracks[0].stopped).toBeGreaterThanOrEqual(1);
  expect(btn('Record').hidden).toBe(false);
  click('Cancel');
  await env.done;
});

test('a limit stops the take, says so, and keeps it for saving', async () => {
  const env = open({ deps: { maxBytes: 50 } });
  click('Record');
  await flush();
  env.MR.made[0].emit(80);
  await flush();
  expect(q('.rec-status').textContent).toMatch(/limit was reached.*nothing was cut/);
  expect(btn('Insert').disabled).toBe(false);
  expect(MAX_RECORDING_MS).toBe(1800000);
  click('Insert');
  expect(await env.done).toBe(true);
});

test('a microphone that goes away keeps the take and says so', async () => {
  const env = open();
  click('Record');
  await flush();
  env.MR.made[0].emit(80);
  env.stream.tracks[0].onEnded.forEach((fn) => fn());
  await flush();
  expect(q('.rec-status').textContent).toMatch(/microphone stopped.*kept/);
  expect(btn('Insert').disabled).toBe(false);
  click('Insert');
  expect(await env.done).toBe(true);
});

test('the time limit has its own wording', async () => {
  let tick;
  const env = open({ deps: { maxMs: 10, setInterval: (fn) => { tick = fn; return 1; }, now: (() => { let t = 0; return () => (t += 20); })() } });
  click('Record');
  await flush();
  tick();
  expect(q('.rec-status').textContent).toMatch(/30 minute limit/);
  click('Cancel');
  await flush();
  click('Discard');
  await env.done;
});

test('opener focus returns when the dialog closes', async () => {
  const opener = document.createElement('button');
  document.body.append(opener);
  opener.focus();
  const env = open();
  click('Cancel');
  await env.done;
  expect(document.activeElement).toBe(opener);
});

test('an opener that left the page is not focused, and the default window and document work', async () => {
  const opener = document.createElement('button');
  document.body.append(opener);
  opener.focus();
  const done = openRecorder({ title: 'Record voice', okLabel: 'Insert', commit: async () => {} });
  opener.remove();
  expect(btn('Record')).toBeDefined();
  click('Cancel');
  expect(await done).toBe(false);
});
