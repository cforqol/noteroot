import { jest } from '@jest/globals';
import {
  sidebarRows, initSidebarNav, focusSidebar, focusSwitchTarget,
} from '../../lib/sidebar-nav.js';

// A trimmed copy of the real sidebar markup: pins, the tree (folders are
// buttons with aria-expanded, collapsed children are simply not rendered),
// and the Daily Notes / Tags / Trash sections with their header buttons.
function build({ dailyCollapsed = false } = {}) {
  document.body.innerHTML = `
    <aside id="sidebar">
      <div id="bookmarks-section"><nav id="bookmarks-list">
        <div class="bookmark-item"><a class="bookmark-link" href="#">Pinned</a><button class="bookmark-remove">×</button></div>
      </nav></div>
      <nav id="tree">
        <div class="row"><button class="node dir" data-path="work" aria-expanded="true">work</button><button class="row-menu">⋯</button></div>
        <div class="row"><button class="node" data-path="work/plan.md">plan</button></div>
        <div class="row"><button class="node dir" data-path="work/deep" aria-expanded="false">deep</button></div>
        <div class="row"><button class="node" data-path="welcome.md">welcome</button></div>
      </nav>
      <div id="daily-notes-section"><button id="daily-notes-toggle" aria-expanded="${!dailyCollapsed}">Daily</button>
        <div id="daily-notes-list" ${dailyCollapsed ? 'hidden' : ''}><div class="daily-note-item"><a class="daily-note-link" href="#">2026-01-01</a></div></div></div>
      <div id="tags-section" hidden><button id="tags-toggle" aria-expanded="true">Tags</button>
        <div id="tags-list"><button class="tag-item">#a</button></div></div>
      <div id="collections-section"><button id="collections-toggle" aria-expanded="true">Collections</button>
        <div id="collections-list"><div class="collection-row"><button class="collection-item">Quick</button><button class="collection-edit">✎</button><button class="collection-delete">x</button></div></div></div>
      <div id="trash-section"><button id="trash-toggle" aria-expanded="true">Trash</button>
        <div id="trash-sidebar-list"><div class="trash-item" data-name="x">gone</div></div></div>
    </aside>
    <article id="note" tabindex="-1"><a id="in-note" href="#">link</a></article>
    <button id="topbtn">top</button>`;
  return document.getElementById('sidebar');
}
const labels = (rows) => rows.map((r) => r.textContent.trim());
const press = (el, key, init = {}) => {
  const e = new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true, ...init });
  el.dispatchEvent(e);
  return e;
};
const rowByText = (t) => sidebarRows(document.getElementById('sidebar')).find((r) => r.textContent.trim() === t);

describe('sidebarRows (#185)', () => {
  test('lists visible rows in DOM order across every section', () => {
    expect(labels(sidebarRows(build()))).toEqual([
      'Pinned', 'work', 'plan', 'deep', 'welcome', 'Daily', '2026-01-01', 'Collections', 'Quick', 'Trash', 'gone',
    ]);
  });

  test('a collapsed section contributes its header only; hidden sections nothing', () => {
    const l = labels(sidebarRows(build({ dailyCollapsed: true })));
    expect(l).toContain('Daily');
    expect(l).not.toContain('2026-01-01');
    expect(l).not.toContain('Tags');
  });

  test('inline row buttons are not rows', () => {
    const l = labels(sidebarRows(build()));
    expect(l).not.toContain('⋯');
    expect(l).not.toContain('×');
  });
});

describe('roving tabindex (#185)', () => {
  test('exactly one row is a tab stop, and focusing a row moves it', () => {
    const sb = build();
    initSidebarNav(sb);
    const tabbable = () => sidebarRows(sb).filter((r) => r.tabIndex === 0);
    expect(tabbable()).toHaveLength(1);
    expect(tabbable()[0]).toBe(sidebarRows(sb)[0]);
    rowByText('welcome').focus();
    expect(tabbable()).toEqual([rowByText('welcome')]);
  });

  test('the open note\'s row is the default tab stop', () => {
    const sb = build();
    rowByText('plan').classList.add('active');
    initSidebarNav(sb);
    expect(rowByText('plan').tabIndex).toBe(0);
  });

  test('a re-render keeps the tab stop on the row that was current', async () => {
    const sb = build();
    initSidebarNav(sb);
    rowByText('welcome').focus();
    const tree = document.getElementById('tree');
    tree.innerHTML = tree.innerHTML; // redraw: fresh nodes
    await new Promise((r) => setTimeout(r, 0));
    expect(sidebarRows(sb).filter((r) => r.tabIndex === 0).map((r) => r.textContent.trim())).toEqual(['welcome']);
  });

  test('a redraw does not lose keyboard focus: it returns to the same row', async () => {
    const sb = build();
    initSidebarNav(sb);
    rowByText('welcome').focus();
    const tree = document.getElementById('tree');
    tree.innerHTML = tree.innerHTML;
    expect(document.activeElement).toBe(document.body);
    await new Promise((r) => setTimeout(r, 0));
    expect(document.activeElement.textContent.trim()).toBe('welcome');
  });

  test('focus that moved elsewhere is not pulled back by a later redraw', async () => {
    const sb = build();
    initSidebarNav(sb);
    rowByText('welcome').focus();
    document.getElementById('topbtn').focus();
    const tree = document.getElementById('tree');
    tree.innerHTML = tree.innerHTML;
    await new Promise((r) => setTimeout(r, 0));
    expect(document.activeElement).toBe(document.getElementById('topbtn'));
  });

  test('a click elsewhere on the page forgets the focus, so a redraw does not steal it back', async () => {
    const sb = build();
    initSidebarNav(sb);
    rowByText('welcome').focus();
    document.body.dispatchEvent(new Event('pointerdown', { bubbles: true }));
    document.activeElement.blur();
    const tree = document.getElementById('tree');
    tree.innerHTML = tree.innerHTML;
    await new Promise((r) => setTimeout(r, 0));
    expect(document.activeElement).toBe(document.body);
  });

  test('destroy stops observing', () => {
    const sb = build();
    const nav = initSidebarNav(sb);
    nav.destroy();
    const e = press(rowByText('work'), 'ArrowDown');
    expect(e.defaultPrevented).toBe(false);
  });
});

describe('arrow-key navigation (#185)', () => {
  let sb;
  beforeEach(() => { sb = build(); initSidebarNav(sb); });

  test('Down and Up move between visible rows, and stop at the ends', () => {
    rowByText('Pinned').focus();
    expect(press(document.activeElement, 'ArrowDown').defaultPrevented).toBe(true);
    expect(document.activeElement.textContent).toBe('work');
    press(document.activeElement, 'ArrowUp');
    press(document.activeElement, 'ArrowUp');
    expect(document.activeElement.textContent).toBe('Pinned');
    rowByText('gone').focus();
    press(document.activeElement, 'ArrowDown');
    expect(document.activeElement.textContent).toBe('gone');
  });

  test('Down crosses from the tree into the next section', () => {
    rowByText('welcome').focus();
    press(document.activeElement, 'ArrowDown');
    expect(document.activeElement.textContent).toBe('Daily');
  });

  test('Home and End jump to the first and last row', () => {
    rowByText('plan').focus();
    press(document.activeElement, 'End');
    expect(document.activeElement.textContent).toBe('gone');
    press(document.activeElement, 'Home');
    expect(document.activeElement.textContent).toBe('Pinned');
  });

  test('Right expands a collapsed folder, and steps into an expanded one', () => {
    const deep = rowByText('deep');
    const click = jest.fn();
    deep.addEventListener('click', click);
    deep.focus();
    press(deep, 'ArrowRight');
    expect(click).toHaveBeenCalledTimes(1);
    rowByText('work').focus();
    press(document.activeElement, 'ArrowRight');
    expect(document.activeElement.textContent).toBe('plan');
  });

  test('Left collapses an expanded folder, and goes to the parent from a note or collapsed folder', () => {
    const work = rowByText('work');
    const click = jest.fn();
    work.addEventListener('click', click);
    work.focus();
    press(work, 'ArrowLeft');
    expect(click).toHaveBeenCalledTimes(1);
    rowByText('plan').focus();
    press(document.activeElement, 'ArrowLeft');
    expect(document.activeElement).toBe(work);
    rowByText('deep').focus();
    press(document.activeElement, 'ArrowLeft');
    expect(document.activeElement).toBe(work);
  });

  test('Right on a note, and keys the sidebar does not use, are left alone', () => {
    rowByText('plan').focus();
    expect(press(document.activeElement, 'ArrowRight').defaultPrevented).toBe(false);
    expect(press(document.activeElement, 'a').defaultPrevented).toBe(false);
    rowByText('Pinned').focus();
    expect(press(document.activeElement, 'ArrowRight').defaultPrevented).toBe(false);
  });

  test('Left on a top-level note does nothing', () => {
    rowByText('welcome').focus();
    const e = press(document.activeElement, 'ArrowLeft');
    expect(document.activeElement.textContent).toBe('welcome');
    expect(e.defaultPrevented).toBe(false);
  });

  test('Left and Right fold a section header like a folder', () => {
    const daily = rowByText('Daily');
    const click = jest.fn();
    daily.addEventListener('click', click);
    daily.focus();
    press(daily, 'ArrowLeft');
    expect(click).toHaveBeenCalledTimes(1);
    daily.setAttribute('aria-expanded', 'false');
    press(daily, 'ArrowRight');
    expect(click).toHaveBeenCalledTimes(2);
  });

  test('Enter and Space activate a row that is not natively clickable (trash entry)', () => {
    const gone = rowByText('gone');
    const click = jest.fn();
    gone.addEventListener('click', click);
    gone.focus();
    press(gone, 'Enter');
    press(gone, ' ');
    expect(click).toHaveBeenCalledTimes(2);
    // Real buttons and links keep their native behaviour.
    const plan = rowByText('plan');
    expect(press(plan, 'Enter').defaultPrevented).toBe(false);
  });

  test('Escape is left to the app (close / back), not swallowed by the sidebar', () => {
    rowByText('plan').focus();
    const e = press(document.activeElement, 'Escape');
    expect(e.defaultPrevented).toBe(false);
    // And it still reaches listeners further up, such as the global shortcut handler.
    const seen = jest.fn();
    document.addEventListener('keydown', seen);
    press(document.activeElement, 'Escape');
    document.removeEventListener('keydown', seen);
    expect(seen).toHaveBeenCalled();
  });

  test('keys with modifiers are left alone, so multi-select and shortcuts keep working', () => {
    rowByText('plan').focus();
    for (const init of [{ ctrlKey: true }, { metaKey: true }, { altKey: true }, { shiftKey: true }]) {
      expect(press(document.activeElement, 'ArrowDown', init).defaultPrevented).toBe(false);
    }
    expect(document.activeElement.textContent).toBe('plan');
  });

  test('typing in a form control inside the sidebar is not hijacked', () => {
    const input = document.createElement('input');
    document.getElementById('sidebar').append(input);
    input.focus();
    expect(press(input, 'ArrowDown').defaultPrevented).toBe(false);
  });

  test('inline buttons inside a row (menu, remove) do not trigger row navigation', () => {
    const menu = document.querySelector('.row-menu');
    menu.focus();
    expect(press(menu, 'ArrowDown').defaultPrevented).toBe(false);
  });
});

describe('focusSidebar (#10)', () => {
  test('goes to the last focused row, else the open note\'s row, else the first', () => {
    const sb = build();
    const nav = initSidebarNav(sb);
    nav.focusSidebar();
    expect(document.activeElement.textContent).toBe('Pinned');
    rowByText('welcome').focus();
    document.getElementById('topbtn').focus();
    nav.focusSidebar();
    expect(document.activeElement.textContent).toBe('welcome');

    const sb2 = build();
    rowByText('plan').classList.add('active');
    const nav2 = initSidebarNav(sb2);
    nav2.focusSidebar();
    expect(document.activeElement.textContent).toBe('plan');
  });

  test('returns false when the sidebar has no rows', () => {
    document.body.innerHTML = '<aside id="sidebar"></aside>';
    expect(focusSidebar(document.getElementById('sidebar'))).toBe(false);
  });
});

describe('focusSwitchTarget (#10)', () => {
  const ctx = (extra = {}) => {
    const sidebar = build();
    return { sidebar, note: document.getElementById('note'), hasNote: true, ...extra };
  };

  test('from the note pane (or the page body) it targets the sidebar', () => {
    const c = ctx();
    expect(focusSwitchTarget(document.getElementById('note'), c)).toBe('sidebar');
    expect(focusSwitchTarget(document.getElementById('in-note'), c)).toBe('sidebar');
    expect(focusSwitchTarget(document.body, c)).toBe('sidebar');
    expect(focusSwitchTarget(null, c)).toBe('sidebar');
  });

  test('from a sidebar row it targets the note, when a note is open', () => {
    const c = ctx();
    expect(focusSwitchTarget(rowByText('plan'), c)).toBe('note');
    expect(focusSwitchTarget(rowByText('plan'), { ...c, hasNote: false })).toBeNull();
  });

  test('elsewhere (top bar, inputs) Tab keeps its normal meaning', () => {
    const c = ctx();
    expect(focusSwitchTarget(document.getElementById('topbtn'), c)).toBeNull();
    const input = document.createElement('input');
    document.body.append(input);
    expect(focusSwitchTarget(input, c)).toBeNull();
  });

  test('inline buttons inside a sidebar row still count as the sidebar', () => {
    const c = ctx();
    expect(focusSwitchTarget(document.querySelector('.row-menu'), c)).toBe('note');
  });
});
