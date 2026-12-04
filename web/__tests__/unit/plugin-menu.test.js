import { jest } from '@jest/globals';
import { availablePluginEntries, pluginMenuItems } from '../../lib/plugin-menu.js';
import { TOPBAR_ITEMS } from '../../lib/prefs.js';

const layout = (hidden = []) => ({ order: TOPBAR_ITEMS.map((i) => i.id), hidden });

describe('plugin top bar items (#82, #168)', () => {
  test('the registry knows the calendar and pomodoro buttons', () => {
    const plugins = TOPBAR_ITEMS.filter((i) => i.plugin);
    expect(plugins.map((i) => [i.id, i.plugin, i.elementId])).toEqual([
      ['calendar', 'calendar', 'cal-toggle'],
      ['pomodoro', 'pomodoro', 'pomo-toggle'],
    ]);
  });
});

describe('availablePluginEntries / pluginMenuItems (#168)', () => {
  beforeEach(() => {
    document.body.innerHTML = '<button id="cal-toggle"></button><button id="pomo-toggle"></button>';
  });

  test('lists enabled plugins whose button exists', () => {
    const all = availablePluginEntries(() => true, layout());
    expect(all.map((i) => i.id)).toEqual(['calendar', 'pomodoro']);
    expect(availablePluginEntries((id) => id === 'pomodoro', layout()).map((i) => i.id)).toEqual(['pomodoro']);
    expect(availablePluginEntries(() => false, layout())).toEqual([]);
  });

  test('a plugin hidden in the top bar layout stays hidden', () => {
    expect(availablePluginEntries(() => true, layout(['calendar'])).map((i) => i.id)).toEqual(['pomodoro']);
  });

  test('a plugin whose button is not in the page (not started) is skipped', () => {
    document.getElementById('cal-toggle').remove();
    expect(availablePluginEntries(() => true, layout()).map((i) => i.id)).toEqual(['pomodoro']);
  });

  test('choosing an entry activates the plugin by clicking its button', () => {
    const fn = jest.fn();
    document.getElementById('pomo-toggle').addEventListener('click', fn);
    const items = pluginMenuItems(availablePluginEntries(() => true, layout()));
    expect(items.map((i) => i.label)).toEqual(['📅 Calendar', '🍅 Pomodoro']);
    items[1].onSelect();
    expect(fn).toHaveBeenCalledTimes(1);
  });
});
