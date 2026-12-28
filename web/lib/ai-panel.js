// Grounded-chat panel. DOM is built with createElement/textContent only:
// model text and note paths are untrusted.
import { markReviewed } from './ai-review.js';
import {
  aiAvailable, ask as askApi, parseSse, createChatState, reduce, citationTarget, plainText,
  streamUrl, saveRun, safeNotePath, fetchUsage, usageLine,
} from './ai-chat.js';

const el = (tag, props = {}) => {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (k === 'text') e.textContent = v;
    else e.setAttribute(k, v);
  }
  return e;
};

// Only a failed write may fall back to downloading the answer; a lock or any
// other refusal must not hand out text.
const FALLBACK = ['write_failed', 'write_refused', 'save_unavailable', 'network'];
const ACTIVE = ['asking', 'retrieving', 'answering'];

export { safeNotePath };

export function createAiPanel({
  container, getSlug, getAnchor, openNoteAt, fetchFn = globalThis.fetch, reviewApi = null,
}) {
  let state = createChatState();
  let controller = null;
  let generation = 0;
  let destroyed = false;
  let ready = false;
  let shown = '';
  let shownSources = null;
  let shownCitations = null;
  let lastSlug = null;
  let runSlug = null;
  let askedQuestion = '';
  let saveBusy = false;
  let saveContent = '';
  let usageGen = 0;
  let reviewGen = 0;
  let reviewOpen = false;

  const root = el('section', { 'aria-label': 'Assistant', class: 'ai-panel' });
  root.hidden = true;
  const notice = el('p', { class: 'ai-notice' });
  notice.hidden = true;
  const form = el('form', { class: 'ai-form' });
  const input = el('input', { type: 'text', 'aria-label': 'Question for the assistant', autocomplete: 'off' });
  const askBtn = el('button', { type: 'submit', text: 'Ask', 'aria-label': 'Ask the assistant' });
  const stopBtn = el('button', { type: 'button', text: 'Stop', 'aria-label': 'Stop the answer' });
  stopBtn.hidden = true;
  form.append(input, askBtn, stopBtn);
  const usageEl = el('p', { class: 'ai-usage' });
  usageEl.hidden = true;
  const reviewToggle = el('button', { type: 'button', class: 'ai-review-toggle', text: 'Review queue', 'aria-expanded': 'false' });
  reviewToggle.hidden = !reviewApi;
  const reviewStatus = el('p', { class: 'ai-review-status', role: 'status' });
  reviewStatus.hidden = true;
  const reviewList = el('ul', { class: 'ai-review-list', 'aria-label': 'Notes to review' });
  reviewList.hidden = true;
  const badge = el('span', { class: 'ai-badge', text: 'lexical only' });
  badge.hidden = true;
  const banner = el('div', { role: 'alert', class: 'ai-banner' });
  banner.hidden = true;
  const sources = el('ul', { class: 'ai-sources', 'aria-label': 'Sources' });
  const answer = el('pre', { class: 'ai-answer', 'aria-live': 'polite' });
  const citations = el('ul', { class: 'ai-citations', 'aria-label': 'Citations' });
  const saveBtn = el('button', { type: 'button', class: 'ai-save', text: 'Save to note', 'aria-label': 'Save the answer to a note' });
  saveBtn.hidden = true;
  const saveArea = el('div', { class: 'ai-save-area', role: 'group', 'aria-label': 'Save to note' });
  saveArea.hidden = true;
  const savePreview = el('pre', { class: 'ai-save-preview', tabindex: '0', 'aria-label': 'Note preview' });
  const saveConfidence = el('p', { class: 'ai-save-confidence' });
  saveConfidence.hidden = true;
  const saveName = el('input', { type: 'text', class: 'ai-save-name', 'aria-label': 'Note name', autocomplete: 'off', spellcheck: 'false' });
  const saveConfirm = el('button', { type: 'button', class: 'ai-save-confirm', text: 'Save', 'aria-label': 'Save the note' });
  const saveCancel = el('button', { type: 'button', class: 'ai-save-cancel', text: 'Cancel', 'aria-label': 'Cancel saving' });
  const saveDownload = el('button', { type: 'button', class: 'ai-save-download', text: 'Download .md', 'aria-label': 'Download the note as a markdown file' });
  const saveAlert = el('div', { role: 'alert', class: 'ai-save-alert' });
  saveAlert.hidden = true;
  const saveDone = el('p', { class: 'ai-save-done' });
  saveDone.hidden = true;
  saveArea.append(savePreview, saveConfidence, saveName, saveConfirm, saveCancel, saveDownload, saveAlert, saveDone);
  root.append(notice, form, usageEl, reviewToggle, reviewStatus, reviewList, badge, banner, sources, answer, citations, saveBtn, saveArea);
  container.appendChild(root);

  const linkButton = (label, path, from, to, boundSlug) => {
    const li = el('li');
    if (!safeNotePath(path)) {
      li.appendChild(el('span', { text: label }));
      return li;
    }
    const b = el('button', { type: 'button', text: label });
    b.addEventListener('click', () => {
      if (getSlug() === boundSlug) openNoteAt(path, from, to);
    });
    li.appendChild(b);
    return li;
  };
  const range = (a, b) => (b !== a ? `${a}-${b}` : `${a}`);

  function render() {
    badge.hidden = !state.degraded;
    const err = state.error;
    banner.hidden = !err;
    banner.textContent = err ? err.banner : '';
    if (state.sources !== shownSources) {
      shownSources = state.sources;
      sources.replaceChildren(...state.sources.map((s) => linkButton(
        `${s.path}:${range(s.lineStart, s.lineEnd)}`, s.path, s.lineStart, s.lineEnd, runSlug)));
    }
    const text = plainText(state.text);
    if (text !== shown) {
      // streaming only appends: add the new tail instead of rebuilding the text
      if (shown && text.startsWith(shown)) answer.firstChild.appendData(text.slice(shown.length));
      else answer.textContent = text;
      shown = text;
    }
    if (state.citations !== shownCitations) {
      shownCitations = state.citations;
      citations.replaceChildren(...state.citations.map((c) => {
        const t = citationTarget(c);
        return linkButton(`${t.path}:${range(t.from, t.to)}`, t.path, t.from, t.to, runSlug);
      }));
    }
    saveBtn.hidden = !(state.phase === 'done' && state.runId && text !== '') || !saveArea.hidden;
    const streaming = ACTIVE.includes(state.phase);
    stopBtn.hidden = !streaming;
    askBtn.disabled = !ready || streaming;
  }

  // Hides and empties the save area. Callers bump `generation` first (cancel),
  // which is what drops a save response still in flight.
  function clearSave() {
    saveBusy = false;
    saveBtn.disabled = false;
    saveContent = '';
    saveArea.hidden = true;
    savePreview.textContent = '';
    saveConfidence.hidden = true;
    saveConfidence.textContent = '';
    saveName.value = '';
    saveConfirm.disabled = false;
    saveAlert.hidden = true;
    saveAlert.textContent = '';
    saveDone.hidden = true;
    saveDone.replaceChildren();
  }

  function cancel() {
    generation += 1;
    clearSave();
    if (controller) controller.abort();
    controller = null;
    if (ACTIVE.includes(state.phase)) state = { ...state, phase: 'done' };
    if (!destroyed) render();
  }

  function fail(code, message) {
    state = reduce(state, { name: 'error', data: { code, message } });
    if (code === 'locked') {
      state = { ...state, text: '', sources: [], citations: [] };
      clearSave();
    }
  }

  async function ask(question) {
    const q = typeof question === 'string' ? question.trim() : '';
    if (!ready || !q || destroyed) return;
    cancel();
    const mine = generation;
    const ctl = new AbortController();
    controller = ctl;
    state = { ...createChatState(), phase: 'asking' };
    render();
    const slug = getSlug();
    runSlug = slug;
    askedQuestion = q;
    const anchor = (getAnchor && getAnchor()) || {};
    const res = await askApi(slug, q, {
      anchorPath: anchor.path, anchorHeading: anchor.heading, signal: ctl.signal,
    }, fetchFn);
    if (mine !== generation || getSlug() !== slug) return;
    if (res.error) {
      fail(res.error.status === 423 ? 'locked' : res.error.code, res.error.message);
      controller = null;
      render();
      return;
    }
    state = { ...state, runId: res.runId };
    try {
      const r = await fetchFn(streamUrl(slug, res.runId), {
        headers: { Accept: 'text/event-stream' }, signal: ctl.signal,
      });
      if (mine !== generation || getSlug() !== slug) return;
      if (!r.ok || !r.body) {
        fail(r.status === 423 ? 'locked' : `http_${r.status}`, '');
      } else {
        for await (const ev of parseSse(r.body.getReader())) {
          if (mine !== generation || getSlug() !== slug) return;
          state = reduce(state, ev);
          if (state.error?.code === 'locked') fail('locked', '');
          render();
        }
        if (state.phase !== 'error') state = { ...state, phase: 'done' };
        if (state.phase === 'done') refreshUsage();
      }
    } catch {
      if (mine !== generation) return;
      fail('network', 'network error');
    }
    controller = null;
    render();
  }

  async function refreshUsage() {
    const slug = getSlug();
    const mine = ++usageGen;
    const res = await fetchUsage(slug, fetchFn);
    if (mine !== usageGen || destroyed || getSlug() !== slug) return;
    usageEl.hidden = !res.usage;
    usageEl.textContent = res.usage ? usageLine(res.usage) : '';
  }

  const closeReview = () => {
    reviewGen += 1;
    reviewOpen = false;
    reviewToggle.setAttribute('aria-expanded', 'false');
    reviewList.hidden = true;
    reviewList.replaceChildren();
    reviewStatus.hidden = true;
    reviewStatus.textContent = '';
  };

  function reviewRow(path, slug, mine) {
    const li = el('li', { class: 'ai-review-row' });
    const open = el('button', { type: 'button', class: 'ai-review-open', text: 'Open', 'aria-label': `Open ${path}` });
    open.addEventListener('click', () => { if (getSlug() === slug) openNoteAt(path); });
    const mark = el('button', { type: 'button', class: 'ai-review-mark', text: 'Mark reviewed', 'aria-label': `Mark ${path} reviewed` });
    const alert = el('span', { role: 'alert', class: 'ai-review-alert' });
    alert.hidden = true;
    mark.addEventListener('click', async () => {
      if (mark.disabled) return;
      mark.disabled = true;
      alert.hidden = true;
      const res = await markReviewed(slug, path, reviewApi);
      if (mine !== reviewGen || destroyed || getSlug() !== slug) return;
      if (res.ok) {
        li.remove();
        return;
      }
      alert.textContent = res.error;
      alert.hidden = false;
      mark.disabled = false;
    });
    li.append(el('span', { class: 'ai-review-path', text: path }), ' ', open, ' ', mark, ' ', alert);
    return li;
  }

  async function loadReview() {
    const slug = getSlug();
    const mine = ++reviewGen;
    let data = null;
    try { data = await reviewApi.listTags(slug); } catch { /* shown below */ }
    if (mine !== reviewGen || destroyed || getSlug() !== slug) return;
    const paths = data?.tags?.['ai-unreviewed'];
    const list = Array.isArray(paths) ? paths.filter(safeNotePath) : [];
    reviewList.replaceChildren(...list.map((p) => reviewRow(p, slug, mine)));
    reviewStatus.textContent = !data ? 'Could not load the review queue.' : (list.length === 0 ? 'Nothing to review.' : '');
    reviewStatus.hidden = reviewStatus.textContent === '';
    reviewList.hidden = false;
  }

  function toggleReview() {
    if (!reviewApi || destroyed) return;
    if (reviewOpen) {
      closeReview();
      return;
    }
    reviewOpen = true;
    reviewToggle.setAttribute('aria-expanded', 'true');
    loadReview();
  }

  function showSaveError(text) {
    saveAlert.textContent = text;
    saveAlert.hidden = false;
    saveConfirm.disabled = false;
  }

  const setEditing = (on) => {
    for (const e of [savePreview, saveName, saveConfirm, saveDownload]) e.hidden = !on;
  };

  async function openPreview() {
    if (saveBusy || destroyed) return;
    const mine = generation;
    const slug = getSlug();
    saveBusy = true;
    saveBtn.disabled = true;
    const res = await saveRun(slug, state.runId, { question: askedQuestion, preview: true }, fetchFn);
    if (mine !== generation || getSlug() !== slug) return;
    saveBusy = false;
    saveBtn.disabled = false;
    saveArea.hidden = false;
    saveAlert.hidden = true;
    saveDone.hidden = true;
    // A failed preview still leaves the answer on screen: offer it as a plain
    // download, except where the answer must not leave (locked, gone).
    const keep = res.error && FALLBACK.includes(res.error.code) && res.error.status !== 423 && plainText(state.text) !== '';
    saveContent = res.error ? (keep ? plainText(state.text) : '') : res.content;
    savePreview.textContent = res.error ? '' : saveContent;
    saveConfidence.textContent = !res.error && res.confidence ? `Confidence: ${res.confidence}` : '';
    saveConfidence.hidden = saveConfidence.textContent === '';
    saveName.value = res.error ? '' : res.path;
    setEditing(!res.error);
    if (keep) saveDownload.hidden = false;
    if (res.error) showSaveError(res.error.banner);
    render();
  }

  async function confirmSave() {
    if (saveBusy || destroyed) return;
    const mine = generation;
    const slug = getSlug();
    saveBusy = true;
    saveConfirm.disabled = true;
    saveAlert.hidden = true;
    const res = await saveRun(slug, state.runId, { question: askedQuestion, path: saveName.value.trim() }, fetchFn);
    if (mine !== generation || getSlug() !== slug) return;
    saveBusy = false;
    if (res.error) {
      if (res.error.status === 423) {
        setEditing(false);
        saveContent = '';
        savePreview.textContent = '';
      }
      showSaveError(res.error.banner);
      return;
    }
    setEditing(false);
    saveDone.replaceChildren(el('span', { text: `Saved to ${res.path}` }));
    if (safeNotePath(res.path)) {
      const open = el('button', { type: 'button', class: 'ai-save-open', text: 'Open', 'aria-label': `Open ${res.path}` });
      open.addEventListener('click', () => { if (getSlug() === slug) openNoteAt(res.path); });
      saveDone.append(' ', open);
    }
    saveDone.hidden = false;
    if (reviewOpen) loadReview();
  }

  function downloadNote() {
    if (!saveContent) return;
    const name = saveName.value.trim().split(String.fromCharCode(47)).pop() || 'answer.md';
    const url = URL.createObjectURL(new Blob([saveContent], { type: 'text/markdown' }));
    const a = el('a', { href: url, download: name });
    document.body.appendChild(a);
    a.click();
    a.remove();
    // revoking at once can cancel the download in some browsers
    setTimeout(() => URL.revokeObjectURL(url), 10000);
  }

  // Drop the run, the answer and the question: they belong to a notebook or
  // lock state that no longer holds.
  function reset() {
    cancel();
    state = createChatState();
    askedQuestion = '';
    input.value = '';
    usageGen += 1;
    usageEl.hidden = true;
    usageEl.textContent = '';
    closeReview();
    if (!destroyed) render();
  }

  async function refresh() {
    if (lastSlug !== null && getSlug() !== lastSlug) reset();
    lastSlug = getSlug();
    const status = await aiAvailable(getSlug(), fetchFn);
    if (destroyed) return;
    ready = status === 'ready';
    root.hidden = status === 'unavailable';
    notice.hidden = status !== 'no_provider';
    notice.textContent = status === 'no_provider' ? 'No AI provider is configured' : '';
    input.disabled = !ready;
    render();
    if (ready) refreshUsage();
  }

  const onSubmit = (e) => { e.preventDefault(); ask(input.value); };
  const onStop = () => cancel();
  form.addEventListener('submit', onSubmit);
  stopBtn.addEventListener('click', onStop);
  const onSaveCancel = () => { clearSave(); render(); };
  reviewToggle.addEventListener('click', toggleReview);
  saveBtn.addEventListener('click', openPreview);
  saveConfirm.addEventListener('click', confirmSave);
  saveCancel.addEventListener('click', onSaveCancel);
  saveDownload.addEventListener('click', downloadNote);

  function destroy() {
    if (destroyed) return;
    cancel();
    destroyed = true;
    form.removeEventListener('submit', onSubmit);
    stopBtn.removeEventListener('click', onStop);
    reviewToggle.removeEventListener('click', toggleReview);
    saveBtn.removeEventListener('click', openPreview);
    saveConfirm.removeEventListener('click', confirmSave);
    saveCancel.removeEventListener('click', onSaveCancel);
    saveDownload.removeEventListener('click', downloadNote);
    root.remove();
  }

  return { refresh, ask, cancel, reset, destroy };
}
