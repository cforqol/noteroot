/** @jest-environment jsdom */
import { jest } from '@jest/globals';
import {
  MAX_RECORDING_MS, MAX_RECORDING_BYTES, AUDIO_BITS_PER_SECOND, TIMESLICE_MS,
  recordingSupported, pickFormat, voiceFileName, voiceNoteName, voiceNoteBody, voiceLabel,
  formatClock, micErrorMessage, createRecorder,
} from '../../lib/recorder.js';

function fakeTrack() {
  const listeners = {};
  return {
    stopped: 0,
    stop() { this.stopped += 1; },
    addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
    fire(type) { for (const fn of listeners[type] || []) fn(); },
  };
}
function fakeStream() {
  const tracks = [fakeTrack(), fakeTrack()];
  return { tracks, getTracks: () => tracks };
}

// A MediaRecorder double. Like the real one, stop() delivers the last chunk, then "stop".
function makeMR(supported = ['audio/webm;codecs=opus', 'audio/ogg;codecs=opus', 'audio/mp4']) {
  const made = [];
  class FakeMR {
    constructor(stream, opts) {
      this.stream = stream;
      this.opts = opts;
      this.state = 'inactive';
      this.finalChunk = 0;
      made.push(this);
    }
    start(ts) { this.state = 'recording'; this.timeslice = ts; }
    pause() { this.state = 'paused'; }
    resume() { this.state = 'recording'; }
    stop() {
      this.state = 'inactive';
      if (this.finalChunk) this.ondataavailable?.({ data: new Blob([new Uint8Array(this.finalChunk)]) });
      this.onstop?.();
    }
    emit(n) { this.ondataavailable?.({ data: new Blob([new Uint8Array(n)]) }); }
  }
  FakeMR.isTypeSupported = (t) => supported.includes(t);
  FakeMR.made = made;
  return FakeMR;
}

function setup(over = {}) {
  const clock = { t: 1000 };
  const ticks = [];
  const stream = fakeStream();
  const MR = over.MR || makeMR();
  const gum = over.getUserMedia || jest.fn(async () => stream);
  const changes = jest.fn();
  const rec = createRecorder({
    getUserMedia: gum,
    MediaRecorder: MR,
    now: () => clock.t,
    setInterval: (fn) => { ticks.push(fn); return ticks.length; },
    clearInterval: jest.fn(),
    onChange: changes,
    ...over.opts,
  });
  return { rec, clock, ticks, stream, MR, gum, changes, mr: () => MR.made[MR.made.length - 1] };
}

describe('helpers', () => {
  test('recordingSupported needs a secure context, MediaRecorder and getUserMedia', () => {
    const ok = { isSecureContext: true, MediaRecorder: function MR() {}, navigator: { mediaDevices: { getUserMedia() {} } } };
    expect(recordingSupported(ok)).toBe(true);
    expect(recordingSupported({ ...ok, isSecureContext: false })).toBe(false);
    expect(recordingSupported({ ...ok, MediaRecorder: undefined })).toBe(false);
    expect(recordingSupported({ ...ok, navigator: {} })).toBe(false);
    expect(recordingSupported({ ...ok, navigator: { mediaDevices: {} } })).toBe(false);
    expect(recordingSupported({ ...ok, navigator: undefined })).toBe(false);
  });

  test('format choice: webm opus, then ogg opus, then mp4, then nothing', () => {
    expect(pickFormat(makeMR())).toEqual({ probe: 'audio/webm;codecs=opus', mime: 'audio/webm', ext: 'webm' });
    expect(pickFormat(makeMR(['audio/ogg;codecs=opus', 'audio/mp4'])).ext).toBe('ogg');
    expect(pickFormat(makeMR(['audio/mp4']))).toEqual({ probe: 'audio/mp4', mime: 'audio/mp4', ext: 'm4a' });
    expect(pickFormat(makeMR([]))).toBeNull();
    expect(pickFormat(undefined)).toBeNull();
    expect(pickFormat({})).toBeNull();
  });

  test('names carry local time only', () => {
    const d = new Date(2026, 11, 2, 7, 5, 9);
    expect(voiceFileName(d, 'webm')).toBe('voice-2026-12-02-0705.webm');
    expect(voiceNoteName(d)).toBe('Voice note 2026-12-02 0705');
    expect(voiceLabel(d)).toBe('Voice recording 07:05');
  });

  test('the note body is a heading and a plain link', () => {
    expect(voiceNoteBody('Voice note', '[Voice](/n/a/resources/x)')).toBe('# Voice note\n\n[Voice](/n/a/resources/x)\n');
  });

  test('clock text', () => {
    expect(formatClock(0)).toBe('0:00');
    expect(formatClock(65999)).toBe('1:05');
    expect(formatClock(-5)).toBe('0:00');
    expect(formatClock(600000)).toBe('10:00');
  });

  test('microphone errors become friendly text', () => {
    expect(micErrorMessage({ name: 'NotAllowedError' })).toMatch(/blocked/);
    expect(micErrorMessage({ name: 'PermissionDeniedError' })).toMatch(/blocked/);
    expect(micErrorMessage({ name: 'NotFoundError' })).toMatch(/No microphone/);
    expect(micErrorMessage({ name: 'DevicesNotFoundError' })).toMatch(/No microphone/);
    expect(micErrorMessage({ name: 'NotReadableError' })).toMatch(/in use/);
    expect(micErrorMessage({ name: 'TrackStartError' })).toMatch(/in use/);
    expect(micErrorMessage({ name: 'SecurityError' })).toMatch(/https/);
    expect(micErrorMessage(new Error('x'))).toBe('Recording could not start.');
    expect(micErrorMessage(null)).toBe('Recording could not start.');
  });

  test('the limits are the agreed ones', () => {
    expect(MAX_RECORDING_MS).toBe(30 * 60 * 1000);
    expect(MAX_RECORDING_BYTES).toBe(25 * 1024 * 1024);
    expect(AUDIO_BITS_PER_SECOND).toBe(32000);
    expect(TIMESLICE_MS).toBe(1000);
  });
});

describe('recording', () => {
  test('nothing asks for the microphone before start()', () => {
    const { gum, rec } = setup();
    expect(gum).not.toHaveBeenCalled();
    expect(rec.state()).toBe('idle');
    expect(rec.take()).toBeNull();
    expect(rec.holdsTake()).toBe(false);
  });

  test('record, pause, resume, stop gives a take and frees the tracks', async () => {
    const { rec, clock, mr, stream, gum } = setup();
    await rec.start();
    expect(gum).toHaveBeenCalledWith({ audio: true });
    expect(rec.state()).toBe('recording');
    expect(mr().opts).toEqual({ mimeType: 'audio/webm;codecs=opus', audioBitsPerSecond: 32000 });
    expect(mr().timeslice).toBe(1000);
    expect(rec.format().ext).toBe('webm');
    mr().emit(100);
    clock.t += 2000;
    expect(rec.elapsedMs()).toBe(2000);
    rec.pause();
    expect(rec.state()).toBe('paused');
    clock.t += 5000; // paused time does not count
    expect(rec.elapsedMs()).toBe(2000);
    rec.resume();
    clock.t += 1000;
    expect(rec.elapsedMs()).toBe(3000);
    mr().finalChunk = 50;
    rec.stop();
    expect(rec.state()).toBe('stopped');
    expect(rec.holdsTake()).toBe(true);
    expect(rec.bytes()).toBe(150);
    const take = rec.take();
    expect(take.mime).toBe('audio/webm');
    expect(take.ext).toBe('webm');
    expect(take.blob.size).toBe(150);
    expect(take.blob.type).toBe('audio/webm');
    expect(take.durationMs).toBe(3000);
    expect(take.limit).toBe('');
    expect(stream.tracks.every((t) => t.stopped === 1)).toBe(true);
    clock.t += 9000;
    expect(rec.elapsedMs()).toBe(3000);
  });

  test('stop while paused works and a second stop is ignored', async () => {
    const { rec, mr } = setup();
    await rec.start();
    mr().emit(10);
    rec.pause();
    rec.stop();
    rec.stop();
    expect(rec.state()).toBe('stopped');
  });

  test('a stop that waits for its last chunk is not repeated', async () => {
    const { rec, mr } = setup();
    await rec.start();
    const m = mr();
    const realStop = m.stop.bind(m);
    m.stop = jest.fn(() => {}); // the browser is slow to flush
    rec.stop();
    rec.stop();
    expect(m.stop).toHaveBeenCalledTimes(1);
    expect(rec.state()).toBe('recording');
    realStop();
    expect(rec.state()).toBe('stopped');
  });

  test('pause, resume and stop do nothing in the wrong state', async () => {
    const { rec, mr } = setup();
    rec.pause();
    rec.resume();
    rec.stop();
    expect(rec.state()).toBe('idle');
    await rec.start();
    rec.resume();
    expect(rec.state()).toBe('recording');
    rec.pause();
    rec.pause();
    expect(rec.state()).toBe('paused');
    mr().emit(1);
  });

  test('start() twice while recording asks once', async () => {
    const { rec, gum } = setup();
    await rec.start();
    await rec.start();
    expect(gum).toHaveBeenCalledTimes(1);
  });

  test('empty data events are ignored', async () => {
    const { rec, mr } = setup();
    await rec.start();
    mr().ondataavailable({ data: null });
    mr().ondataavailable({ data: { size: 0 } });
    expect(rec.bytes()).toBe(0);
  });

  test('the byte limit stops the take and keeps it', async () => {
    const { rec, mr } = setup({ opts: { maxBytes: 1000 } });
    await rec.start();
    mr().emit(600);
    expect(rec.state()).toBe('recording');
    mr().finalChunk = 10;
    mr().emit(500);
    expect(rec.state()).toBe('stopped');
    expect(rec.limit()).toBe('size');
    expect(rec.take().limit).toBe('size');
    expect(rec.bytes()).toBe(1110);
  });

  test('the time limit stops the take on a tick and keeps it', async () => {
    const { rec, clock, ticks, mr } = setup({ opts: { maxMs: 5000 } });
    await rec.start();
    mr().emit(10);
    clock.t += 4000;
    ticks[0]();
    expect(rec.state()).toBe('recording');
    clock.t += 1500;
    ticks[0]();
    expect(rec.state()).toBe('stopped');
    expect(rec.limit()).toBe('time');
    expect(rec.take().durationMs).toBe(5500);
  });

  test('a tick while paused only refreshes', async () => {
    const { rec, ticks, changes } = setup({ opts: { maxMs: 1 } });
    await rec.start();
    rec.pause();
    const n = changes.mock.calls.length;
    ticks[0]();
    expect(rec.state()).toBe('paused');
    expect(changes.mock.calls.length).toBe(n + 1);
  });

  test('discard from stopped, paused, recording frees everything', async () => {
    for (const how of ['recording', 'paused', 'stopped']) {
      const { rec, stream, mr } = setup();
      await rec.start();
      mr().emit(10);
      if (how === 'paused') rec.pause();
      if (how === 'stopped') rec.stop();
      const last = mr();
      rec.discard();
      expect(rec.state()).toBe('idle');
      expect(rec.take()).toBeNull();
      expect(rec.bytes()).toBe(0);
      expect(rec.elapsedMs()).toBe(0);
      expect(last.state).toBe('inactive');
      expect(stream.tracks.every((t) => t.stopped >= 1)).toBe(true);
    }
  });

  test('discard swallows a recorder that cannot be stopped twice', async () => {
    const { rec, mr } = setup();
    await rec.start();
    mr().stop = () => { throw new Error('InvalidStateError'); };
    expect(() => rec.discard()).not.toThrow();
    expect(rec.state()).toBe('idle');
  });

  test('events of a discarded recorder are ignored', async () => {
    const { rec, mr } = setup();
    await rec.start();
    const { ondataavailable, onstop } = mr();
    rec.discard();
    ondataavailable({ data: new Blob([new Uint8Array(5)]) });
    onstop();
    expect(rec.state()).toBe('idle');
    expect(rec.bytes()).toBe(0);
  });

  test('a new take after a discard starts clean', async () => {
    const { rec, mr } = setup();
    await rec.start();
    mr().emit(10);
    rec.discard();
    await rec.start();
    expect(rec.bytes()).toBe(0);
    expect(rec.state()).toBe('recording');
  });
});

describe('failures', () => {
  test.each([
    ['NotAllowedError', /blocked/],
    ['NotFoundError', /No microphone/],
    ['NotReadableError', /in use/],
    ['SecurityError', /https/],
  ])('%s becomes an error state', async (name, re) => {
    const { rec } = setup({ getUserMedia: jest.fn(async () => { throw Object.assign(new Error('x'), { name }); }) });
    await rec.start();
    expect(rec.state()).toBe('error');
    expect(rec.message()).toMatch(re);
    expect(rec.holdsTake()).toBe(false);
  });

  test('a browser with no usable format says so and never asks for the microphone', async () => {
    const { rec, gum } = setup({ MR: makeMR([]) });
    await rec.start();
    expect(rec.state()).toBe('error');
    expect(rec.message()).toMatch(/cannot record/);
    expect(gum).not.toHaveBeenCalled();
  });

  test('a recorder that cannot be built frees the microphone', async () => {
    const Broken = function Broken() { throw new Error('boom'); };
    Broken.isTypeSupported = () => true;
    const { rec, stream } = setup({ MR: Broken });
    await rec.start();
    expect(rec.state()).toBe('error');
    expect(stream.tracks.every((t) => t.stopped === 1)).toBe(true);
  });

  test('a recorder error ends the take and frees the microphone', async () => {
    const { rec, stream, mr } = setup();
    await rec.start();
    mr().onerror();
    expect(rec.state()).toBe('error');
    expect(rec.message()).toMatch(/failed/);
    expect(stream.tracks.every((t) => t.stopped === 1)).toBe(true);
  });

  test('Record works again after an error and clears it', async () => {
    const { rec, gum, mr } = setup();
    await rec.start();
    mr().onerror();
    expect(rec.state()).toBe('error');
    await rec.start();
    expect(rec.state()).toBe('recording');
    expect(rec.message()).toBe('');
    expect(gum).toHaveBeenCalledTimes(2);
  });

  test('Record works again after a denied microphone', async () => {
    let deny = true;
    const stream = fakeStream();
    const { rec } = setup({
      getUserMedia: jest.fn(async () => { if (deny) throw Object.assign(new Error('x'), { name: 'NotAllowedError' }); return stream; }),
    });
    await rec.start();
    expect(rec.state()).toBe('error');
    deny = false;
    await rec.start();
    expect(rec.state()).toBe('recording');
    expect(rec.message()).toBe('');
  });

  test('a microphone track ending mid-take ends the take cleanly and keeps it', async () => {
    const { rec, stream, mr } = setup();
    await rec.start();
    mr().emit(500);
    stream.tracks[0].fire('ended');
    expect(rec.state()).toBe('stopped');
    expect(rec.limit()).toBe('mic');
    expect(rec.take().blob.size).toBe(500);
    expect(stream.tracks.every((t) => t.stopped === 1)).toBe(true);
  });

  test('a track ending while paused also keeps the take', async () => {
    const { rec, stream, mr } = setup();
    await rec.start();
    mr().emit(10);
    rec.pause();
    stream.tracks[1].fire('ended');
    expect(rec.state()).toBe('stopped');
    expect(rec.take().blob.size).toBe(10);
  });

  test('a track ending after Stop, or of a discarded take, changes nothing', async () => {
    const { rec, stream, mr } = setup();
    await rec.start();
    rec.stop();
    expect(rec.state()).toBe('stopped');
    stream.tracks[0].fire('ended');
    expect(rec.state()).toBe('stopped');
    expect(rec.limit()).toBe('');
    rec.discard();
    stream.tracks[0].fire('ended');
    expect(rec.state()).toBe('idle');
    expect(mr()).toBeDefined();
  });

  test('an error event of a discarded recorder is ignored', async () => {
    const { rec, mr } = setup();
    await rec.start();
    const { onerror } = mr();
    rec.discard();
    onerror();
    expect(rec.state()).toBe('idle');
  });

  test('discarding while the permission prompt is open releases a late stream', async () => {
    let grant;
    const stream = fakeStream();
    const { rec, mr } = setup({ getUserMedia: () => new Promise((r) => { grant = r; }) });
    const started = rec.start();
    rec.discard();
    grant(stream);
    await started;
    expect(rec.state()).toBe('idle');
    expect(stream.tracks.every((t) => t.stopped === 1)).toBe(true);
    expect(mr()).toBeUndefined();
  });

  test('a refusal that arrives after a discard is ignored', async () => {
    let refuse;
    const { rec } = setup({ getUserMedia: () => new Promise((_, rej) => { refuse = rej; }) });
    const started = rec.start();
    rec.discard();
    refuse(Object.assign(new Error('x'), { name: 'NotAllowedError' }));
    await started;
    expect(rec.state()).toBe('idle');
  });
});

describe('defaults', () => {
  test('without injected timers, clock or onChange it uses the globals', async () => {
    jest.useFakeTimers();
    try {
      const MR = makeMR();
      const rec = createRecorder({ getUserMedia: async () => fakeStream(), MediaRecorder: MR });
      await rec.start();
      MR.made[0].emit(20);
      jest.advanceTimersByTime(600);
      expect(rec.state()).toBe('recording');
      rec.stop();
      expect(rec.take().blob.size).toBe(20);
      expect(rec.limit()).toBe('');
    } finally {
      jest.useRealTimers();
    }
  });
});
