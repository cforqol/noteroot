/**
 * The voice recorder dialog (#94, ADR 0014). It records with the machine in recorder.js,
 * previews the take, and hands a File to `commit` (upload, then insert or create a note).
 * Nothing leaves the device before Save or Insert; closing with a take asks first; every
 * way out stops the microphone. The state lives in recorder.js, the DOM only here.
 */

import { confirmDialog } from './dialog.js';
import {
  createRecorder, formatClock, voiceFileName, MAX_RECORDING_MS, MAX_RECORDING_BYTES,
} from './recorder.js';

function node(doc, tag, className, text) {
  const e = doc.createElement(tag);
  if (className) e.className = className;
  if (text !== undefined) e.textContent = text;
  return e;
}

function button(doc, text, className = 'btn') {
  const b = node(doc, 'button', className, text);
  b.type = 'button';
  return b;
}

const LIMIT_TEXT = {
  time: `The ${MAX_RECORDING_MS / 60000} minute limit was reached. The recording was stopped, nothing was cut.`,
  size: `The ${MAX_RECORDING_BYTES / 1048576} MiB limit was reached. The recording was stopped, nothing was cut.`,
  mic: 'The microphone stopped. The recording so far was kept.',
};

/**
 * Open the dialog. Resolves true once `commit` succeeded, false when it was closed.
 * `commit({ file, name })` may throw: the dialog then stays open with the take and Retry.
 * Options: title, okLabel, nameField {label, value} (a new note's name), commit,
 * plus `deps` (getUserMedia, MediaRecorder, clock) and `now` for tests.
 */
export function openRecorder(opts, doc = document, win = window) {
  const {
    title, okLabel, nameField = null, commit, now = () => new Date(), deps = {},
  } = opts;
  return new Promise((resolve) => {
    const opener = doc.activeElement;
    const rec = createRecorder({
      getUserMedia: (c) => win.navigator.mediaDevices.getUserMedia(c),
      MediaRecorder: win.MediaRecorder,
      onChange: () => render(),
      ...deps,
    });
    let startedAt = null;
    let saving = false;
    let previewURL = null;
    let retryOnline = false;

    const root = node(doc, 'div', 'modal dialog');
    root.setAttribute('role', 'dialog');
    root.setAttribute('aria-modal', 'true');
    root.setAttribute('aria-label', title);
    const backdrop = node(doc, 'div', 'modal-backdrop');
    const content = node(doc, 'div', 'modal-content dialog-content');
    const head = node(doc, 'div', 'modal-header');
    head.append(node(doc, 'h2', '', title));
    const body = node(doc, 'div', 'modal-body dialog-form rec-body');

    body.append(node(doc, 'p', 'help-text dialog-message',
      'The microphone is used only while you record. Nothing is sent until you press '
      + `${okLabel} after stopping; there is no transcription.`));

    const badge = node(doc, 'span', 'rec-badge');
    const clock = node(doc, 'span', 'rec-clock', '0:00');
    const status = node(doc, 'p', 'help-text rec-status');
    status.setAttribute('role', 'status');
    status.setAttribute('aria-live', 'polite');
    const top = node(doc, 'div', 'rec-top');
    top.append(badge, clock);

    const recordBtn = button(doc, 'Record', 'btn primary');
    const pauseBtn = button(doc, 'Pause');
    const resumeBtn = button(doc, 'Resume');
    const stopBtn = button(doc, 'Stop');
    const discardBtn = button(doc, 'Discard');
    const controls = node(doc, 'div', 'rec-controls');
    controls.append(recordBtn, pauseBtn, resumeBtn, stopBtn, discardBtn);

    const audio = node(doc, 'audio', 'rec-preview');
    audio.controls = true;
    audio.hidden = true;
    const downloadLink = node(doc, 'a', 'btn', 'Download');
    downloadLink.hidden = true;

    let nameInput = null;
    const nameLabel = node(doc, 'label', 'dialog-field');
    if (nameField) {
      nameInput = node(doc, 'input');
      nameInput.type = 'text';
      nameInput.autocomplete = 'off';
      nameInput.name = 'name';
      nameInput.value = nameField.value;
      nameLabel.append(node(doc, 'span', '', nameField.label), nameInput);
    }

    const error = node(doc, 'p', 'dialog-error');
    error.setAttribute('role', 'alert');
    error.hidden = true;

    const buttons = node(doc, 'div', 'dialog-buttons');
    const cancelBtn = button(doc, 'Cancel');
    const okBtn = button(doc, okLabel, 'btn primary');
    buttons.append(downloadLink, node(doc, 'span', 'spacer'), cancelBtn, okBtn);

    body.append(top, status, controls, audio);
    if (nameInput) body.append(nameLabel);
    body.append(error, buttons);
    content.append(head, body);
    root.append(backdrop, content);

    const freePreview = () => {
      if (previewURL) win.URL.revokeObjectURL(previewURL);
      previewURL = null;
      audio.removeAttribute('src');
      downloadLink.removeAttribute('href');
    };
    const showError = (text) => {
      error.textContent = text;
      error.hidden = !text;
    };

    function render() {
      const st = rec.state();
      const live = st === 'recording' || st === 'paused';
      badge.textContent = st === 'recording' ? 'Recording' : st === 'paused' ? 'Paused' : '';
      badge.hidden = !badge.textContent;
      badge.classList.toggle('rec-live', st === 'recording');
      clock.textContent = formatClock(rec.elapsedMs());
      recordBtn.hidden = !(st === 'idle' || st === 'error');
      pauseBtn.hidden = st !== 'recording';
      resumeBtn.hidden = st !== 'paused';
      stopBtn.hidden = !live;
      discardBtn.hidden = !(live || st === 'stopped');
      const stopped = st === 'stopped';
      audio.hidden = !stopped;
      okBtn.disabled = !stopped || saving;
      cancelBtn.disabled = saving;
      discardBtn.disabled = saving;
      if (st === 'error') showError(rec.message());
      status.textContent = stopped
        ? (rec.limit() ? LIMIT_TEXT[rec.limit()] : 'Recorded. Listen, then save or discard.')
        : st === 'recording' ? 'Recording from the microphone.' : st === 'paused' ? 'Paused.' : '';
      if (stopped && !previewURL) {
        previewURL = win.URL.createObjectURL(rec.take().blob);
        audio.src = previewURL;
      }
    }

    const close = (value) => {
      doc.removeEventListener('keydown', onKey, true);
      win.removeEventListener('pagehide', onHide);
      win.removeEventListener('online', onOnline);
      rec.discard(); // tracks stopped, take freed
      freePreview();
      root.remove();
      if (opener?.focus && opener.isConnected) opener.focus();
      resolve(value);
    };
    const requestClose = async () => {
      if (saving) return;
      if (rec.holdsTake()) {
        const ok = await confirmDialog({
          title: 'Discard this recording?', message: 'The recording has not been saved and will be lost.',
          okLabel: 'Discard', danger: true,
        }, doc);
        if (!ok) return;
      }
      close(false);
    };
    function onKey(e) {
      // A confirm on top of this dialog handles its own Escape.
      if (e.key !== 'Escape' || doc.querySelectorAll('.modal.dialog').length > 1) return;
      e.stopPropagation();
      e.preventDefault();
      // After this event, so the confirm's own Escape listener is not run for it.
      setTimeout(requestClose, 0);
    }
    function onHide() { rec.discard(); }
    function onOnline() {
      if (retryOnline && !saving) { retryOnline = false; save(); }
    }

    async function save() {
      const take = rec.take(); // Insert is enabled only for a stopped take
      showError('');
      if (win.navigator.onLine === false) {
        retryOnline = true;
        downloadLink.href = previewURL;
        downloadLink.download = voiceFileName(startedAt, take.ext);
        downloadLink.hidden = false;
        showError('You are offline. Keep this open and it will save when you are back online, or download the recording.');
        return;
      }
      const name = nameInput ? nameInput.value.trim() : '';
      if (nameInput && !name) { showError('Give the note a name.'); return; }
      const file = new win.File([take.blob], voiceFileName(startedAt, take.ext), { type: take.mime });
      saving = true;
      okBtn.textContent = 'Saving…';
      render();
      try {
        await commit({ file, name, durationMs: take.durationMs, startedAt });
      } catch (e) {
        saving = false;
        okBtn.textContent = 'Retry';
        showError(`Not saved: ${e?.message || 'the upload failed'}. The recording is kept; try again.`);
        render();
        return;
      }
      saving = false;
      close(true);
    }

    recordBtn.addEventListener('click', async () => {
      showError('');
      startedAt = now();
      await rec.start();
      if (rec.state() === 'recording') pauseBtn.focus();
    });
    pauseBtn.addEventListener('click', () => { rec.pause(); resumeBtn.focus(); });
    resumeBtn.addEventListener('click', () => { rec.resume(); pauseBtn.focus(); });
    stopBtn.addEventListener('click', () => { rec.stop(); });
    discardBtn.addEventListener('click', async () => {
      const ok = await confirmDialog({
        title: 'Discard this recording?', message: 'The recording has not been saved and will be lost.',
        okLabel: 'Discard', danger: true,
      }, doc);
      if (!ok) return;
      freePreview();
      downloadLink.hidden = true;
      retryOnline = false;
      okBtn.textContent = okLabel;
      showError('');
      rec.discard();
      recordBtn.focus();
    });
    okBtn.addEventListener('click', save);
    cancelBtn.addEventListener('click', requestClose);
    backdrop.addEventListener('click', requestClose);

    doc.addEventListener('keydown', onKey, true);
    win.addEventListener('pagehide', onHide);
    win.addEventListener('online', onOnline);
    doc.body.append(root);
    render();
    recordBtn.focus();
  });
}
