/* Global client-side error logging. Uncaught exceptions and rejected
   promises otherwise exist only in the user's devtools; tagging them
   "[global]" in the console (alongside the app's other "[area]" logs)
   makes "it just stopped working" reports diagnosable. With a `send`
   callback (see serverReporter) each one is also reported to the
   server, so it shows up in the server log and diagnostics bundle. */

export function describeError(e) {
  if (e instanceof Error) return e.stack || `${e.name}: ${e.message}`;
  if (e && typeof e === 'object' && 'message' in e) return String(e.message);
  if (e === undefined || e === null) return 'unknown error';
  return String(e);
}

const installed = new WeakMap();

export function installGlobalErrorLogging(target = window, { maxRepeats = 5, send } = {}) {
  if (installed.has(target)) return installed.get(target);
  const counts = new Map();
  const report = (tag, kind, text) => {
    const key = `${tag}|${text.slice(0, 200)}`;
    const n = (counts.get(key) || 0) + 1;
    counts.set(key, n);
    if (n <= maxRepeats) {
      console.error(tag, text);
      // The reporter is a convenience: it must never turn one error into two.
      if (send) try { send(kind, text); } catch { /* ignore */ }
    } else if (n === maxRepeats + 1) console.error(tag, `suppressing further identical reports: ${text.slice(0, 120)}`);
  };
  const onError = (ev) => {
    const where = ev.filename ? ` (${ev.filename}:${ev.lineno}:${ev.colno})` : '';
    report('[global] uncaught error', 'error', `${ev.error ? describeError(ev.error) : ev.message}${where}`);
  };
  const onRejection = (ev) => report('[global] unhandled promise rejection', 'unhandledrejection', describeError(ev.reason));
  target.addEventListener('error', onError);
  target.addEventListener('unhandledrejection', onRejection);
  const uninstall = () => {
    target.removeEventListener('error', onError);
    target.removeEventListener('unhandledrejection', onRejection);
    installed.delete(target);
  };
  installed.set(target, uninstall);
  return uninstall;
}

/* What may leave the browser: only the first line (error name and message,
   no stack), with query strings removed, anything after "path=" dropped and
   at most 200 characters. Note paths and snippets can ride in all of those. */
export function redactReport(text) {
  return String(text ?? '')
    .split('\n', 1)[0]
    .replace(/path=.*/, 'path=')
    .replace(/\?[^\s)'"#]*/g, '')
    .slice(0, 200);
}

/* A `send` for installGlobalErrorLogging that posts each report to the
   server's client-error log. Bounded on this side too (the server
   clips and rate-limits regardless): the text is redacted and cut, and one page
   load sends at most `max` reports. A report that cannot be delivered
   is dropped without a trace, since reporting that failure would loop. */
export function serverReporter(fetchImpl = (...a) => fetch(...a), { max = 20, page = () => location.pathname } = {}) {
  let sent = 0;
  return (kind, message) => {
    if (sent >= max) return;
    sent++;
    try {
      fetchImpl('/api/v1/client-errors', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ kind, message: redactReport(message), page: page() }),
        keepalive: true,
      }).catch(() => {});
    } catch { /* ignore */ }
  };
}
