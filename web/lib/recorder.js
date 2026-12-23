/**
 * Voice recording (#94, ADR 0014): the state machine of one recording, with no DOM.
 * The browser pieces (getUserMedia, MediaRecorder, the clock) are passed in, so the
 * machine is tested with fakes. Nothing here talks to the network: the take stays in
 * memory until recorder-ui.js hands it to the upload.
 *
 * States: idle -> recording <-> paused -> stopped (a take to preview) | error.
 * discard() returns to idle from any state. The microphone is asked for only in
 * start(), which the caller runs from a click, and its tracks are stopped on every exit.
 */

export const MAX_RECORDING_MS = 30 * 60 * 1000;
export const MAX_RECORDING_BYTES = 25 * 1024 * 1024; // below the 50 MiB server cap
export const AUDIO_BITS_PER_SECOND = 32000; // Opus speech: about 4 KB per second
export const TIMESLICE_MS = 1000;

// First supported wins. Chrome and Firefox take webm or ogg; Safari only mp4.
const FORMATS = [
  { probe: 'audio/webm;codecs=opus', mime: 'audio/webm', ext: 'webm' },
  { probe: 'audio/ogg;codecs=opus', mime: 'audio/ogg', ext: 'ogg' },
  { probe: 'audio/mp4', mime: 'audio/mp4', ext: 'm4a' },
];

/** Whether this browser can record at all (needs a secure context). */
export function recordingSupported(win = window) {
  return Boolean(win.isSecureContext && win.MediaRecorder && win.navigator?.mediaDevices?.getUserMedia);
}

/** The best container this browser records, or null. */
export function pickFormat(MediaRecorderCtor) {
  if (!MediaRecorderCtor || typeof MediaRecorderCtor.isTypeSupported !== 'function') return null;
  return FORMATS.find((f) => MediaRecorderCtor.isTypeSupported(f.probe)) || null;
}

const p2 = (n) => String(n).padStart(2, '0');
const day = (d) => `${d.getFullYear()}-${p2(d.getMonth() + 1)}-${p2(d.getDate())}`;

/** voice-YYYY-MM-DD-HHmm.<ext>, local time only. */
export function voiceFileName(date, ext) {
  return `voice-${day(date)}-${p2(date.getHours())}${p2(date.getMinutes())}.${ext}`;
}

/** The default name of a new voice note, without .md. */
export function voiceNoteName(date) {
  return `Voice note ${day(date)} ${p2(date.getHours())}${p2(date.getMinutes())}`;
}

/** Body of a new voice note: a heading and a plain link the server renders as a player. */
export function voiceNoteBody(title, linkMarkdown) {
  return `# ${title}\n\n${linkMarkdown}\n`;
}

/** The link text of a recording: "Voice recording 14:03". */
export function voiceLabel(date) {
  return `Voice recording ${p2(date.getHours())}:${p2(date.getMinutes())}`;
}

/** m:ss for the live timer. */
export function formatClock(ms) {
  const s = Math.max(0, Math.floor(ms / 1000));
  return `${Math.floor(s / 60)}:${p2(s % 60)}`;
}

/** A readable reason for a getUserMedia failure. Nothing about the device is kept. */
export function micErrorMessage(err) {
  switch (err?.name) {
    case 'NotAllowedError':
    case 'PermissionDeniedError':
      return 'The microphone is blocked. Allow it for this site in the browser settings, then try again.';
    case 'NotFoundError':
    case 'DevicesNotFoundError':
      return 'No microphone was found.';
    case 'NotReadableError':
    case 'TrackStartError':
      return 'The microphone is in use by another app.';
    case 'SecurityError':
      return 'The microphone needs a secure (https) page.';
    default:
      return 'Recording could not start.';
  }
}

/**
 * One recording. `deps`: getUserMedia(constraints), MediaRecorder (constructor), now(),
 * setInterval/clearInterval, onChange(). Limits are options so tests can shrink them.
 */
export function createRecorder(deps) {
  const {
    getUserMedia, MediaRecorder: MR, now = () => Date.now(), onChange = () => {},
    setInterval: setTick = globalThis.setInterval.bind(globalThis),
    clearInterval: clearTick = globalThis.clearInterval.bind(globalThis),
    BlobCtor = globalThis.Blob,
    maxMs = MAX_RECORDING_MS, maxBytes = MAX_RECORDING_BYTES,
  } = deps;

  let state = 'idle';
  let stream = null;
  let mr = null;
  let format = null;
  let chunks = [];
  let bytes = 0;
  let accumulated = 0;
  let runningSince = 0;
  let ticker = null;
  let message = '';
  let limit = '';
  let blob = null;
  let startCalls = 0;
  let running = false; // the clock is counting
  let stopping = false; // stop() asked, the last chunk is still to come

  const set = (s) => { state = s; onChange(); };
  const elapsed = () => accumulated + (running ? now() - runningSince : 0);
  const stopTracks = () => {
    if (stream) for (const t of stream.getTracks()) t.stop();
    stream = null;
  };
  const stopTicker = () => {
    if (ticker !== null) clearTick(ticker);
    ticker = null;
  };
  const freeze = () => {
    if (running) accumulated += now() - runningSince;
    running = false;
    stopTicker();
  };
  const finish = () => {
    stopTracks();
    stopTicker();
    freeze();
    stopping = false;
    blob = new BlobCtor(chunks, { type: format.mime });
    chunks = [];
    set('stopped');
  };
  // A limit stops the take; it is kept for preview, never cut silently.
  const hitLimit = (what) => {
    limit = what;
    api.stop();
  };

  const api = {
    state: () => state,
    elapsedMs: elapsed,
    bytes: () => bytes,
    message: () => message,
    limit: () => limit,
    format: () => format,
    /** Ask for the microphone and start. Run it from a click, never on load. */
    async start() {
      if (state === 'error') api.discard(); // Record again after a failure
      if (state !== 'idle') return;
      const call = ++startCalls;
      message = '';
      limit = '';
      format = pickFormat(MR);
      if (!format) {
        message = 'This browser cannot record audio.';
        set('error');
        return;
      }
      let media;
      try {
        media = await getUserMedia({ audio: true });
      } catch (err) {
        if (call !== startCalls || state !== 'idle') return;
        message = micErrorMessage(err);
        set('error');
        return;
      }
      if (call !== startCalls || state !== 'idle') { // discarded while the prompt was open
        for (const t of media.getTracks()) t.stop();
        return;
      }
      stream = media;
      try {
        mr = new MR(media, { mimeType: format.probe, audioBitsPerSecond: AUDIO_BITS_PER_SECOND });
      } catch {
        stopTracks();
        message = 'Recording could not start.';
        set('error');
        return;
      }
      chunks = [];
      bytes = 0;
      accumulated = 0;
      const mine = mr;
      mine.ondataavailable = (e) => {
        if (mine !== mr || !e.data || !e.data.size) return;
        chunks.push(e.data);
        bytes += e.data.size;
        if (bytes >= maxBytes) hitLimit('size');
      };
      mine.onstop = () => { if (mine === mr) finish(); };
      // A microphone that goes away (unplugged, revoked) ends the take
      // cleanly: the flush runs and the take is kept for preview.
      for (const t of media.getTracks()) {
        t.addEventListener?.('ended', () => {
          if (mine !== mr || stopping || (state !== 'recording' && state !== 'paused')) return;
          limit = 'mic';
          api.stop();
        });
      }
      mine.onerror = () => {
        if (mine !== mr) return;
        freeze();
        stopTracks();
        message = 'The recording failed.';
        set('error');
      };
      runningSince = now();
      running = true;
      stopping = false;
      mine.start(TIMESLICE_MS);
      ticker = setTick(() => {
        if (state === 'recording' && !stopping && elapsed() >= maxMs) hitLimit('time');
        else onChange();
      }, 250);
      set('recording');
    },
    pause() {
      if (state !== 'recording') return;
      accumulated += now() - runningSince;
      running = false;
      mr.pause();
      set('paused');
    },
    resume() {
      if (state !== 'paused') return;
      runningSince = now();
      running = true;
      mr.resume();
      set('recording');
    },
    /** Stop recording; the take is ready once the recorder has flushed its last chunk. */
    stop() {
      if ((state !== 'recording' && state !== 'paused') || stopping) return;
      stopping = true;
      freeze(); // the tracks stop as soon as the recorder has flushed
      mr.stop();
    },
    /** The finished take, or null. */
    take() {
      if (state !== 'stopped' || !blob) return null;
      return { blob, mime: format.mime, ext: format.ext, durationMs: accumulated, limit };
    },
    /** Throw the take away from any state and free the microphone. */
    discard() {
      startCalls += 1;
      const old = mr;
      mr = null;
      if (old) {
        old.ondataavailable = null;
        old.onstop = null;
        old.onerror = null;
        if (old.state && old.state !== 'inactive') {
          try { old.stop(); } catch { /* already stopped */ }
        }
      }
      stopTracks();
      freeze();
      stopping = false;
      chunks = [];
      blob = null;
      bytes = 0;
      accumulated = 0;
      message = '';
      limit = '';
      set('idle');
    },
    /** True while a take exists or is being made: closing needs a confirmation. */
    holdsTake: () => state === 'recording' || state === 'paused' || state === 'stopped',
  };
  return api;
}
