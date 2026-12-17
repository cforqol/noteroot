/**
 * Install entry for the PWA (#292). Browsers that can install the app fire
 * `beforeinstallprompt`; iOS Safari never does and needs a hint to use
 * Share > Add to Home Screen. Nothing is offered once the app already runs
 * standalone. This module holds only the decisions; the page renders the
 * state it reports.
 */

export const IOS_HINT_DISMISSED_KEY = 'noteroot.installHintDismissed';

/** True for iPhone/iPad/iPod Safari (iPadOS 13+ reports itself as a Mac with touch). */
export function isIosSafari(nav) {
  const ua = nav.userAgent || '';
  const ios = /iPad|iPhone|iPod/.test(ua) || (/Macintosh/.test(ua) && nav.maxTouchPoints > 1);
  // Other iOS browsers (Chrome, Firefox, Edge) carry a token after Safari's own.
  return ios && /Safari/.test(ua) && !/CriOS|FxiOS|EdgiOS|OPiOS/.test(ua);
}

/** True when the page is already running as an installed app. */
export function isStandalone(win) {
  const matched = typeof win.matchMedia === 'function'
    && ['standalone', 'minimal-ui', 'fullscreen'].some((m) => win.matchMedia(`(display-mode: ${m})`).matches);
  return Boolean(matched || win.navigator.standalone === true);
}

/**
 * @param {object} o
 * @param {Window} o.win
 * @param {Storage} o.storage remembers the dismissed iOS hint
 * @param {(s: {canInstall: boolean, showIosHint: boolean}) => void} o.onChange
 * @param {(msg: string, fields?: object) => void} [o.log]
 */
export function createInstaller({ win, storage, onChange, log = () => {} }) {
  let deferred = null;
  let installed = false;

  const dismissed = () => {
    try { return storage.getItem(IOS_HINT_DISMISSED_KEY) === '1'; } catch { return false; }
  };
  const state = () => {
    const hidden = installed || isStandalone(win);
    return {
      canInstall: !hidden && deferred !== null,
      showIosHint: !hidden && deferred === null && isIosSafari(win.navigator) && !dismissed(),
    };
  };
  const emit = () => onChange(state());

  const onPrompt = (e) => {
    e.preventDefault();
    deferred = e;
    log('install prompt available');
    emit();
  };
  const onInstalled = () => {
    installed = true;
    deferred = null;
    log('app installed');
    emit();
  };
  win.addEventListener('beforeinstallprompt', onPrompt);
  win.addEventListener('appinstalled', onInstalled);
  emit();

  return {
    state,
    /** Shows the browser's install dialog; the saved event is single-use. */
    async prompt() {
      const e = deferred;
      if (!e) return null;
      deferred = null;
      let outcome = null;
      try {
        await e.prompt();
        outcome = (await e.userChoice)?.outcome ?? null;
      } catch (err) {
        log('install prompt failed', { error: String(err) });
      }
      log('install prompt answered', { outcome });
      if (outcome === 'accepted') installed = true;
      emit();
      return outcome;
    },
    dismissIosHint() {
      try { storage.setItem(IOS_HINT_DISMISSED_KEY, '1'); } catch { /* private mode: hint returns next load */ }
      emit();
    },
    dispose() {
      win.removeEventListener('beforeinstallprompt', onPrompt);
      win.removeEventListener('appinstalled', onInstalled);
    },
  };
}
