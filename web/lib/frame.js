/* Coalesce bursts of calls (one per keystroke, say) into a single run per
   animation frame. The run sees the arguments of the latest call. `flush()`
   runs a pending call right away, for callers that must not leave stale
   output behind (switching notes, saving). */
export function coalesceFrame(fn, schedule, cancel) {
  schedule ??= typeof window.requestAnimationFrame === "function"
    ? (cb) => window.requestAnimationFrame(cb)
    : (cb) => setTimeout(cb, 16);
  cancel ??= typeof window.cancelAnimationFrame === "function" && typeof window.requestAnimationFrame === "function"
    ? (id) => window.cancelAnimationFrame(id)
    : (id) => clearTimeout(id);
  let pending = null;
  let id = 0;
  const run = (...args) => {
    const first = pending === null;
    pending = args;
    if (first) {
      id = schedule(() => {
        const a = pending;
        pending = null;
        if (a) fn(...a);
      });
    }
  };
  run.flush = () => {
    if (pending === null) return;
    const a = pending;
    pending = null;
    cancel(id);
    fn(...a);
  };
  return run;
}
