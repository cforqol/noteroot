// Settings > Plugins > server-side (Lua) plugin rows (#176). The field
// names are those of GET /n/{slug}/plugins (internal/plugins Info):
// name, description, loaded, enabled and, for a broken plugin, problem.

/** 'loaded' | 'error' | 'disabled' for one entry of the plugin list. */
export function luaPluginState(info) {
  if (info.loaded) return 'loaded';
  return info.problem ? 'error' : 'disabled';
}

const BADGE = { loaded: 'badge-ok', error: 'badge-err', disabled: 'badge-off' };

/** One list row: state badge, name and description (or the problem). */
export function luaPluginRow(info) {
  const state = luaPluginState(info);
  const row = document.createElement('div');
  row.className = 'plugin-row';
  const badge = document.createElement('span');
  badge.className = `plugin-badge ${BADGE[state]}`;
  badge.textContent = state;
  const name = document.createElement('span');
  name.className = 'plugin-name';
  name.textContent = info.name || '(unnamed plugin)';
  const desc = document.createElement('span');
  desc.className = 'plugin-desc';
  desc.textContent = state === 'error' ? `Error: ${info.problem}` : (info.description || '');
  row.append(badge, name, desc);
  return row;
}
