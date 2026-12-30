/**
 * Boot guard: a page that cannot start repairs its own service worker and
 * caches instead of staying broken until the user clears site data by hand.
 *
 * A classic script, loaded before app.js and never cached by the service
 * worker, so a broken worker or a stale cache cannot also break the guard. It
 * repairs when
 *  - a script or stylesheet of the app (same origin, /app.js or /lib/...) fails
 *    to load, or a file of the app throws while it loads, or
 *  - app.js has not reported `booted()` within TIMEOUT_MS, or
 *  - the address carries `?nr-reset=1` (the manual way out; the guard itself
 *    does not exist in a page that an old worker serves from its own cache).
 * Repair = unregister every service worker of the origin, delete the caches
 * this app made ("noteroot-*"), reload. IndexedDB (drafts, the outbox of
 * unsynced edits, the device key) is never touched. At most MAX_ATTEMPTS per
 * ATTEMPT_WINDOW_MS (kept in sessionStorage), so a server that is really down
 * does not cause a reload loop; then a note tells the user the manual way. It
 * does nothing while offline, because the cached copy is then all there is.
 */
(function (root) {
  'use strict';

  const KEY = 'nr.recover';
  const TIMEOUT_MS = 20000;
  const MAX_ATTEMPTS = 2;
  const ATTEMPT_WINDOW_MS = 10 * 60 * 1000;
  const RESET_PARAM = 'nr-reset';

  function create(env) {
    let timer = null;
    let started = false;
    let repairing = false;
    let ready = false;
    let memAttempts = 0; // caps repairs within one page load when sessionStorage is unavailable (a reload resets it)

    function readAttempts() {
      try {
        const v = JSON.parse(env.storage.getItem(KEY) || 'null');
        if (v && typeof v.n === 'number' && env.now() - v.at < ATTEMPT_WINDOW_MS) return { n: Math.max(v.n, memAttempts), at: v.at };
      } catch { /* unreadable storage: the in-memory count applies */ }
      return { n: memAttempts, at: env.now() };
    }

    function countAttempt(v) {
      memAttempts = v.n + 1;
      try { env.storage.setItem(KEY, JSON.stringify({ n: v.n + 1, at: env.now() })); } catch { /* private mode: no counter */ }
    }

    // Automatic repair clears only the cached app files (noteroot-static-*): the
    // sealed offline copies (noteroot-offline-*) cannot be rebuilt while the server is
    // unreachable. The manual reset clears every noteroot-* cache.
    async function wipe(all) {
      const prefix = all ? 'noteroot-' : 'noteroot-static-';
      try {
        const regs = (await env.nav.serviceWorker?.getRegistrations?.()) || [];
        await Promise.all(regs.map((r) => r.unregister().catch(() => false)));
      } catch { /* go on to the caches */ }
      try {
        const names = (await env.caches?.keys?.()) || [];
        await Promise.all(names.filter((n) => n.startsWith(prefix)).map((n) => env.caches.delete(n)));
      } catch { /* the reload still helps */ }
    }

    async function repair() {
      if (repairing || ready || env.nav.onLine === false) return;
      repairing = true;
      const attempts = readAttempts();
      if (attempts.n >= MAX_ATTEMPTS) {
        env.showMessage(
          `noteroot could not start. Reset the offline files with the button, or clear this site's data in the browser. (Or open ${env.location.pathname}?${RESET_PARAM}=1.)`,
          { label: 'Reset now', run: () => env.location.assign(`${env.location.pathname}?${RESET_PARAM}=1`) },
        );
        return;
      }
      countAttempt(attempts);
      await wipe(false);
      env.location.reload();
    }

    async function manualReset() {
      repairing = true;
      // Offline, the sealed offline copies cannot be fetched again: keep them
      // (a link from another site can carry the reset parameter).
      await wipe(env.nav.onLine !== false);
      const rest = env.location.search.replace(/^\?/, '').split('&').filter((p) => p && p.split('=')[0] !== RESET_PARAM).join('&');
      env.location.replace(env.location.pathname + (rest ? `?${rest}` : '') + (env.location.hash || ''));
    }

    // A script or stylesheet of this origin that belongs to the app.
    function isAppRef(ref) {
      if (!ref) return false;
      let u;
      try { u = new URL(ref, `http://${env.location.host}`); } catch { return false; }
      return u.host === env.location.host
        && (u.pathname === '/app.js' || u.pathname.startsWith('/lib/') || u.pathname.startsWith('/plugins/'));
    }

    // A resource that failed to load (element error), or a file of the app that
    // threw while loading, e.g. a body the browser could not decode (ErrorEvent).
    function isAppFailure(e) {
      const t = e && e.target;
      if (t && (t.tagName === 'SCRIPT' || t.tagName === 'LINK')) return isAppRef(t.tagName === 'SCRIPT' ? t.src : t.href);
      return isAppRef(e && e.filename);
    }

    function start() {
      if (started) return;
      started = true;
      if (new RegExp(`[?&]${RESET_PARAM}=1(&|$)`).test(env.location.search)) { manualReset(); return; }
      env.win.addEventListener('error', (e) => { if (isAppFailure(e)) repair(); }, true);
      timer = env.setTimeout(() => repair(), TIMEOUT_MS);
    }

    function booted() {
      ready = true;
      if (timer != null) env.clearTimeout(timer);
      if (env.hideMessage) env.hideMessage(); // a slow start that finished: drop the note
    }

    return { start, booted, repair };
  }

  const api = { create, TIMEOUT_MS, MAX_ATTEMPTS, ATTEMPT_WINDOW_MS };
  root.NoterootBootGuard = api;

  if (root.document && root.location && !root.__NR_BOOT_GUARD_MANUAL) {
    const showMessage = (text, action) => {
      const d = root.document.createElement('div');
      d.id = 'nr-boot-guard-note';
      d.setAttribute('role', 'alert');
      d.style.cssText = 'position:fixed;left:0;right:0;top:0;padding:12px;background:#fee;color:#600;font:14px sans-serif;z-index:99999';
      d.textContent = text;
      if (action) {
        const b = root.document.createElement('button');
        b.type = 'button';
        b.textContent = action.label;
        b.style.cssText = 'margin-left:12px;padding:4px 10px;font:inherit;cursor:pointer';
        b.addEventListener('click', action.run);
        d.appendChild(b);
      }
      root.document.body.appendChild(d);
    };
    const hideMessage = () => { const n = root.document.getElementById('nr-boot-guard-note'); if (n) n.remove(); };
    const storage = (() => { try { return root.sessionStorage; } catch { return { getItem: () => null, setItem: () => {} }; } })();
    const guard = create({
      win: root,
      location: root.location,
      storage,
      nav: root.navigator,
      caches: root.caches,
      now: () => Date.now(),
      setTimeout: (fn, ms) => root.setTimeout(fn, ms),
      clearTimeout: (t) => root.clearTimeout(t),
      showMessage,
      hideMessage,
    });
    root.NoterootBootGuard = Object.assign(api, { booted: guard.booted, repair: guard.repair });
    guard.start();
  }
})(typeof globalThis !== 'undefined' ? globalThis : self);
