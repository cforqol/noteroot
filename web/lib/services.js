/**
 * Client-side proxies for server-side external integrations.
 * Credentials never leave the server; these helpers call the server
 * endpoints which proxy out to Karakeep / Slink.
 */

const STATUS_URL = '/api/v1/integrations/status';
const KARAKEEP_URL = '/api/v1/integrations/karakeep/archive';
const SLINK_URL = '/api/v1/integrations/slink/upload';

let _statusPromise = null;

/** Fetch and cache the integration status for the lifetime of the page. */
export async function fetchIntegrationStatus(deps = {}) {
  if (_statusPromise) return _statusPromise;
  const fetchFn = deps.fetchFn || ((...a) => fetch(...a));
  _statusPromise = fetchFn(STATUS_URL).then(r => r.ok ? r.json() : { karakeep: false, slink: false, s3: false });
  return _statusPromise;
}

/** Reset the cached status (useful after config changes or in tests). */
export function resetIntegrationStatus() {
  _statusPromise = null;
}

const LABELS = { s3: 'S3 / MinIO', slink: 'Slink', karakeep: 'Karakeep' };

// Last check result per configured integration (#197). Missing = not
// checked yet, which never blocks a feature.
const _health = new Map();

/** Last check result for an integration, or undefined. */
export function integrationHealth(name) {
  return _health.get(name);
}

/** Forget every check result (tests, config changes). */
export function resetIntegrationHealth() {
  _health.clear();
}

/**
 * True when a feature may use the integration: it is configured and its
 * last check did not fail (#197).
 * @param {object} integ  the status from fetchIntegrationStatus
 */
export function isIntegrationUsable(integ, name) {
  return !!integ?.[name] && _health.get(name)?.state !== 'disabled';
}

/**
 * Log that a feature was skipped because its integration is disabled and
 * return the message to show the user. Reason text is server-redacted.
 * @param {object} [deps]  { log } for testing
 */
export function logIntegrationBlocked(name, feature, deps = {}) {
  const log = deps.log || ((...a) => console.info(...a));
  const reason = _health.get(name)?.reason || '';
  log('[integrations] blocked', { name, feature, reason });
  const label = (LABELS[name] || name).split(' ')[0];
  return `${label} is disabled${reason ? ` (${reason})` : ''}: ${feature} is unavailable.`;
}

/**
 * Check one integration with its server-side test endpoint (#196) and
 * remember the result for feature gating (#197). A not-configured
 * integration is not checked and has no status. Resolves to
 * { state: 'enabled' | 'disabled' | 'none', reason }; never rejects. The
 * reason is server-redacted text, safe to show.
 * @param {'s3'|'slink'|'karakeep'} name
 * @param {boolean} configured
 * @param {object} [deps]  { fetchFn, log } for testing
 */
export async function probeIntegration(name, configured, deps = {}) {
  const fetchFn = deps.fetchFn || ((...a) => fetch(...a));
  const log = deps.log || ((...a) => console.debug(...a));
  const started = Date.now();
  if (!configured) {
    _health.delete(name);
    return { state: 'none', reason: '' };
  }
  let result;
  try {
    const r = await fetchFn(`/api/v1/integrations/${name}/test`);
    const j = await r.json().catch(() => ({}));
    result = r.ok && j.ok
      ? { state: 'enabled', reason: '' }
      : { state: 'disabled', reason: j.error || 'Connection test failed' };
  } catch (err) {
    result = { state: 'disabled', reason: err.message || 'Connection test failed' };
  }
  _health.set(name, result);
  log('[integrations] check', { name, state: result.state, ms: Date.now() - started });
  return result;
}

/**
 * Archive a URL with Karakeep.
 * Returns the bookmark URL on success, throws on error.
 * @param {string} url  the URL to archive
 * @param {object} [deps]  { fetchFn } for testing
 */
export async function karakeepArchive(url, deps = {}) {
  const fetchFn = deps.fetchFn || ((...a) => fetch(...a));
  const res = await fetchFn(KARAKEEP_URL, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ url }),
  });
  if (!res.ok) {
    let msg = `archive failed (${res.status})`;
    try { const j = await res.json(); if (j.error) msg = j.error; } catch (_) {}
    throw new Error(msg);
  }
  const { bookmarkUrl } = await res.json();
  return bookmarkUrl;
}

/**
 * Upload a file to Slink.
 * Returns the hosted URL on success, throws on error.
 * @param {File} file
 * @param {object} [deps]  { fetchFn } for testing
 */
export async function slinkUpload(file, deps = {}) {
  const fetchFn = deps.fetchFn || ((...a) => fetch(...a));
  const form = new FormData();
  form.append('file', file);
  const res = await fetchFn(SLINK_URL, { method: 'POST', body: form });
  if (!res.ok) {
    let msg = `slink upload failed (${res.status})`;
    try { const j = await res.json(); if (j.error) msg = j.error; } catch (_) {}
    throw new Error(msg);
  }
  const { url } = await res.json();
  return url;
}

/** True if the plain text looks like an http/https URL (no whitespace). */
export function isHttpUrl(text) {
  if (!text || /\s/.test(text.trim())) return false;
  try {
    const u = new URL(text.trim());
    return u.protocol === 'http:' || u.protocol === 'https:';
  } catch (_) {
    return false;
  }
}
