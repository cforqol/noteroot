/* Global client-side error logging. Uncaught exceptions and rejected
   promises otherwise exist only in the user's devtools; tagging them
   "[global]" in the console (alongside the app's other "[area]" logs)
   makes "it just stopped working" reports diagnosable. */

export function describeError(e) {
  if (e instanceof Error) return e.stack || `${e.name}: ${e.message}`;
  if (e && typeof e === 'object' && 'message' in e) return String(e.message);
  if (e === undefined || e === null) return 'unknown error';
  return String(e);
}

const installed = new WeakMap();

export function installGlobalErrorLogging(target = window, { maxRepeats = 5 } = {}) {
  if (installed.has(target)) return installed.get(target);
  const counts = new Map();
  const report = (tag, text) => {
    const key = `${tag}|${text.slice(0, 200)}`;
    const n = (counts.get(key) || 0) + 1;
    counts.set(key, n);
    if (n <= maxRepeats) console.error(tag, text);
    else if (n === maxRepeats + 1) console.error(tag, `suppressing further identical reports: ${text.slice(0, 120)}`);
  };
  const onError = (ev) => {
    const where = ev.filename ? ` (${ev.filename}:${ev.lineno}:${ev.colno})` : '';
    report('[global] uncaught error', `${ev.error ? describeError(ev.error) : ev.message}${where}`);
  };
  const onRejection = (ev) => report('[global] unhandled promise rejection', describeError(ev.reason));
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
