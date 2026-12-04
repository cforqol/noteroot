// Phone-width Plugins menu (#82, #168): one top bar icon replaces the
// individual plugin buttons and lists only the plugins that are enabled
// and not hidden in the top bar layout.
import { TOPBAR_ITEMS } from '/lib/prefs.js';

/** Registry items for plugins that are enabled, shown and already mounted. */
export function availablePluginEntries(isEnabled, layout, doc = document) {
  return TOPBAR_ITEMS.filter((i) => i.plugin
    && isEnabled(i.plugin)
    && !layout.hidden.includes(i.id)
    && doc.getElementById(i.elementId));
}

/** showMenu() items; choosing one clicks the plugin's own toggle button. */
export function pluginMenuItems(entries, doc = document) {
  return entries.map((i) => ({
    label: `${i.icon} ${i.label}`,
    onSelect: () => doc.getElementById(i.elementId)?.click(),
  }));
}
