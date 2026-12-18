/**
 * Front-end plugin contract and registry (#179, ADR 0010).
 *
 * A plugin is an object with a manifest and a lifecycle:
 *
 *   {
 *     id, name, description,          // id: lowercase letters, digits, '-'
 *     kind: 'ui',
 *     contributes: {                  // only these three are allowed
 *       topbarItem?:    { id, elementId, label, icon },
 *       panel?:         { id },
 *       floatingWidget?: { id },
 *     },
 *     capabilities?: { integration?: string },  // server integration it needs
 *     init(slug), destroy?()          // lifecycle, see ui-plugins.js
 *   }
 *
 * Sidebar sections and status-bar fields are core UI, not contributions: a
 * manifest that names them (or anything else) is rejected. A rejected
 * manifest is logged with its reason and never stops other plugins.
 * Capabilities are documentation plus host gating, not a sandbox (ADR 0010).
 *
 * Top bar items come from the contract: registering adds the item to the
 * top bar registry through the `topbar` adapter, unregistering removes it.
 * Nothing is logged beyond the plugin id and the reason.
 *
 * The host builds and removes the top bar button itself from `topbarItem`
 * (ui-plugins.js) and passes the plugin a `host` as init's second argument:
 * `host.onClick(fn)` and `host.setRunning(bool)`. Plugins do not touch the header.
 */

export const CONTRIBUTION_TYPES = ['topbarItem', 'panel', 'floatingWidget'];
export const PLUGIN_KINDS = ['ui'];

const ID_RE = /^[a-z][a-z0-9-]*$/;
const isText = (v) => typeof v === 'string' && v.trim() !== '';
const isObject = (v) => v !== null && typeof v === 'object' && !Array.isArray(v);

/** Reason a manifest is not valid, or null when it is. */
export function validateManifest(p) {
  if (!isObject(p)) return 'the manifest is not an object';
  if (!isText(p.id) || !ID_RE.test(p.id)) return 'id must be lowercase letters, digits and dashes';
  if (!isText(p.name)) return 'name is required';
  if (!isText(p.description)) return 'description is required';
  if (!PLUGIN_KINDS.includes(p.kind)) return `kind must be one of: ${PLUGIN_KINDS.join(', ')}`;
  if (typeof p.init !== 'function') return 'init(slug) is required';
  if (p.destroy !== undefined && typeof p.destroy !== 'function') return 'destroy must be a function';
  if (!isObject(p.contributes)) return 'contributes is required (it may be empty)';
  for (const key of Object.keys(p.contributes)) {
    if (!CONTRIBUTION_TYPES.includes(key)) {
      return `contribution "${key}" is not allowed; only ${CONTRIBUTION_TYPES.join(', ')}`;
    }
    if (!isObject(p.contributes[key])) return `contribution "${key}" must be an object`;
  }
  const tb = p.contributes.topbarItem;
  if (tb && !['id', 'elementId', 'label', 'icon'].every((k) => isText(tb[k]))) {
    return 'topbarItem needs id, elementId, label and icon';
  }
  if (p.capabilities !== undefined) {
    if (!isObject(p.capabilities)) return 'capabilities must be an object';
    const need = p.capabilities.integration;
    if (need !== undefined && !isText(need)) return 'capabilities.integration must be a name';
  }
  return null;
}

/**
 * @param {object} [o]
 * @param {{warn:Function, info?:Function}} [o.log]
 * @param {{add:(item)=>boolean, remove:(id:string)=>void}} [o.topbar]
 *        the top bar registry: add returns false when the item id is taken
 * @param {(event:{type:'register'|'unregister', id:string})=>void} [o.onChange]
 */
export function createRegistry({ log = console, topbar, onChange } = {}) {
  const plugins = new Map(); // id -> plugin
  const seenItems = new Set(); // every top bar item id registered so far, kept after unregister
  let loaded = false;

  function reject(p, reason) {
    log.warn('[plugin-registry] manifest rejected', { id: isObject(p) ? String(p.id) : undefined, reason });
    return { ok: false, reason };
  }

  function register(plugin) {
    const reason = validateManifest(plugin);
    if (reason) return reject(plugin, reason);
    if (plugins.has(plugin.id)) return reject(plugin, 'a plugin with this id is already registered');
    const item = plugin.contributes.topbarItem;
    if (item && topbar && !topbar.add(item)) return reject(plugin, 'the top bar item id is already in use');
    plugins.set(plugin.id, plugin);
    if (item) seenItems.add(item.id);
    onChange?.({ type: 'register', id: plugin.id });
    return { ok: true };
  }

  /** Remove a plugin and its top bar item; false when it was not registered. */
  function unregister(id) {
    const plugin = plugins.get(id);
    if (!plugin) return false;
    plugins.delete(id);
    const item = plugin.contributes.topbarItem;
    if (item) topbar?.remove(item.id);
    onChange?.({ type: 'unregister', id });
    return true;
  }

  return {
    register,
    unregister,
    get: (id) => plugins.get(id),
    list: () => [...plugins.values()],
    /** The host calls this once every enabled plugin has been started. */
    markLoaded() { loaded = true; },
    /**
     * True when the saved layout id `itemId` belongs to a plugin that is gone for
     * good (#321): loading has finished and no plugin registered in this session
     * ever contributed that id. A plugin that is merely unregistered is not gone.
     */
    isGone: (itemId) => loaded && !seenItems.has(itemId),
    /** The plugin that contributes the top bar item `itemId`, or undefined. */
    pluginForTopbarItem: (itemId) => [...plugins.values()].find((p) => p.contributes.topbarItem?.id === itemId),
  };
}
