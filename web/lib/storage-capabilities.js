/**
 * Settings, Integrations: what the S3 backend was seen to support (#236).
 * The server sends capability names and short classified reasons only, never
 * an endpoint, a bucket or a key, and this renders them as text so the
 * state is not carried by colour alone.
 */

const LABELS = {
  put: 'Write objects',
  get: 'Read objects',
  head: 'Object metadata',
  delete: 'Delete objects',
  'list-v2': 'List objects',
  'conditional-writes': 'Conditional writes (optional)',
};

const ORDER = ['put', 'get', 'head', 'delete', 'list-v2', 'conditional-writes'];

/** True when every probed capability passed. */
export function allCapabilitiesOk(probe) {
  const caps = probe?.caps;
  return Boolean(caps) && ORDER.every((c) => caps[c]?.ok);
}

/** Replace the contents of `container` with the probe result (or a hint). */
export function renderCapabilities(container, probe) {
  if (!container) return;
  if (!probe?.caps) {
    const p = document.createElement('p');
    p.className = 'help-text small';
    p.textContent = 'Not probed yet.';
    container.replaceChildren(p);
    return;
  }
  const ul = document.createElement('ul');
  ul.className = 'capability-list';
  ul.setAttribute('aria-label', 'Storage capabilities');
  for (const c of ORDER) {
    const r = probe.caps[c];
    if (!r) continue;
    const li = document.createElement('li');
    li.dataset.capability = c;
    li.dataset.ok = r.ok ? 'true' : 'false';
    li.textContent = `${LABELS[c] || c}: ${r.ok ? 'works' : `missing${r.reason ? ` (${r.reason})` : ''}`}`;
    ul.append(li);
  }
  const when = document.createElement('p');
  when.className = 'help-text small';
  const t = probe.probedAt ? new Date(probe.probedAt) : null;
  when.textContent = t && !Number.isNaN(t.getTime()) ? `Probed ${t.toLocaleString()}.` : '';
  container.replaceChildren(ul, ...(when.textContent ? [when] : []));
}
