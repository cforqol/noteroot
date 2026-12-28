// Grounded-chat panel. DOM is built with createElement/textContent only:
// model text and note paths are untrusted.
import {
  aiAvailable, ask as askApi, parseSse, createChatState, reduce, citationTarget, plainText,
  streamUrl,
} from './ai-chat.js';

const el = (tag, props = {}) => {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (k === 'text') e.textContent = v;
    else e.setAttribute(k, v);
  }
  return e;
};

const ACTIVE = ['asking', 'retrieving', 'answering'];

// A note path from the stream is untrusted: only a plain relative path may be opened.
const hasControl = (p) => [...p].some((ch) => ch.charCodeAt(0) < 32 || ch.charCodeAt(0) === 127);
export function safeNotePath(p) {
  return typeof p === 'string' && p.length > 0 && p.length <= 1024
    && !p.startsWith('/') && !p.includes('..') && !p.includes(String.fromCharCode(92)) && !hasControl(p);
}

export function createAiPanel({
  container, getSlug, getAnchor, openNoteAt, fetchFn = globalThis.fetch,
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
  const badge = el('span', { class: 'ai-badge', text: 'lexical only' });
  badge.hidden = true;
  const banner = el('div', { role: 'alert', class: 'ai-banner' });
  banner.hidden = true;
  const sources = el('ul', { class: 'ai-sources', 'aria-label': 'Sources' });
  const answer = el('pre', { class: 'ai-answer', 'aria-live': 'polite' });
  const citations = el('ul', { class: 'ai-citations', 'aria-label': 'Citations' });
  root.append(notice, form, badge, banner, sources, answer, citations);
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
    const streaming = ACTIVE.includes(state.phase);
    stopBtn.hidden = !streaming;
    askBtn.disabled = !ready || streaming;
  }

  function cancel() {
    generation += 1;
    if (controller) controller.abort();
    controller = null;
    if (ACTIVE.includes(state.phase)) state = { ...state, phase: 'done' };
    if (!destroyed) render();
  }

  function fail(code, message) {
    state = reduce(state, { name: 'error', data: { code, message } });
    if (code === 'locked') state = { ...state, text: '', sources: [], citations: [] };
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
      }
    } catch {
      if (mine !== generation) return;
      fail('network', 'network error');
    }
    controller = null;
    render();
  }

  // Drop the run, the answer and the question: they belong to a notebook or
  // lock state that no longer holds.
  function reset() {
    cancel();
    state = createChatState();
    input.value = '';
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
  }

  const onSubmit = (e) => { e.preventDefault(); ask(input.value); };
  const onStop = () => cancel();
  form.addEventListener('submit', onSubmit);
  stopBtn.addEventListener('click', onStop);

  function destroy() {
    if (destroyed) return;
    cancel();
    destroyed = true;
    form.removeEventListener('submit', onSubmit);
    stopBtn.removeEventListener('click', onStop);
    root.remove();
  }

  return { refresh, ask, cancel, reset, destroy };
}
