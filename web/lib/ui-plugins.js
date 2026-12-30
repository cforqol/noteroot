/**
 * Front-end plugin system.
 *
 * Each plugin is a plain object:
 *   { id, name, description, init(slug), destroy() }
 *
 * Two kinds of browser-local state:
 *   - enabled state, per notebook (`noteroot_uiplugins_<slug>`)
 *   - plugin preferences, per user (`noteroot_uipluginprefs`), so a
 *     preference such as the Pomodoro phase lengths follows you across
 *     notebooks and survives a restart
 *
 * Plugins are initialised/destroyed by the host (app.js) when a
 * notebook opens or settings change.
 */

import { setIcon } from "/lib/icons.js";

const STORAGE_PREFIX = "noteroot_uiplugins_";
const PREFS_KEY = "noteroot_uipluginprefs";

export function getUiPluginEnabled(slug, id) {
  try {
    return JSON.parse(localStorage.getItem(`${STORAGE_PREFIX}${slug}`) || "{}")[id] === true;
  } catch {
    return false;
  }
}

export function setUiPluginEnabled(slug, id, enabled) {
  try {
    const key = `${STORAGE_PREFIX}${slug}`;
    const state = JSON.parse(localStorage.getItem(key) || "{}");
    state[id] = Boolean(enabled);
    localStorage.setItem(key, JSON.stringify(state));
  } catch { /* storage unavailable */ }
}

/**
 * Preferences for one plugin, as a plain object. Missing or corrupt
 * storage yields {} so callers can spread defaults over the result.
 */
export function getUiPluginPrefs(id) {
  try {
    const prefs = JSON.parse(localStorage.getItem(PREFS_KEY) || "{}")[id];
    return prefs && typeof prefs === "object" && !Array.isArray(prefs) ? prefs : {};
  } catch {
    return {};
  }
}

/** Replace the stored preferences of one plugin (other plugins untouched). */
export function setUiPluginPrefs(id, prefs) {
  try {
    const all = JSON.parse(localStorage.getItem(PREFS_KEY) || "{}");
    all[id] = prefs && typeof prefs === "object" && !Array.isArray(prefs) ? prefs : {};
    localStorage.setItem(PREFS_KEY, JSON.stringify(all));
  } catch { /* storage unavailable */ }
}

/**
 * The host side of a plugin's top bar item (#322). Builds the button from the
 * `topbarItem` metadata (id = elementId, icon, label) and returns the hooks a
 * plugin gets as `host`: `onClick(fn)`, `setRunning(bool)`; `remove()` is the
 * host's own. The plugin never queries or edits the header.
 */
export function createTopbarButton(item) {
  const el = document.createElement("button");
  el.id = item.elementId;
  el.type = "button";
  el.className = "btn small ghost";
  setIcon(el, item.icon);
  el.title = item.label;
  el.setAttribute("aria-label", item.label);
  const bar = document.querySelector("#topbar") || document.querySelector("header") || document.body;
  bar.append(el);
  return {
    el,
    onClick(fn) { el.addEventListener("click", fn); },
    /** Mark the button as running (class `running`, title says so). */
    setRunning(running) {
      el.classList.toggle("running", running);
      el.title = running ? `${item.label} (running)` : item.label;
    },
    remove() { el.remove(); },
  };
}

const _active = new Map(); // id → { handle, host }
const _starting = new Set(); // ids whose init is still running

/** Destroy one active plugin and remove its host-built button. */
function teardown(id) {
  const { handle, host } = _active.get(id);
  _active.delete(id);
  try {
    if (typeof handle?.destroy === "function") handle.destroy();
  } catch (e) {
    console.error(`[ui-plugin] ${id} destroy failed`, e);
  } finally {
    host?.remove();
  }
}

/**
 * Apply the current enabled-set: destroy plugins that should be off,
 * init plugins that should be on. A plugin with a `topbarItem` gets its
 * button from the host, passed to `init(slug, host)`, and loses it on destroy.
 */
export async function syncUiPlugins(slug, registry) {
  for (const plugin of registry) {
    const want = getUiPluginEnabled(slug, plugin.id);
    const running = _active.has(plugin.id);
    if (want && !running && !_starting.has(plugin.id)) {
      const item = plugin.contributes?.topbarItem;
      const host = item ? createTopbarButton(item) : null;
      // Marked before the await: an overlapping sync must not build a second button.
      _starting.add(plugin.id);
      try {
        const handle = await plugin.init(slug, host);
        _active.set(plugin.id, { handle: handle || {}, host });
      } catch (e) {
        host?.remove();
        console.error(`[ui-plugin] ${plugin.id} init failed`, e);
      } finally {
        _starting.delete(plugin.id);
      }
    } else if (!want && running) {
      teardown(plugin.id);
    }
  }
}

/** Stop one running plugin (it was unregistered); false when it was not running. */
export function stopUiPlugin(id) {
  if (!_active.has(id)) return false;
  teardown(id);
  return true;
}

/** Destroy all active plugins (e.g. on notebook switch). */
export function destroyAllUiPlugins() {
  for (const id of [..._active.keys()]) teardown(id);
}
