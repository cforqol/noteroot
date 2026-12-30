# ADR 0018 — Compact icon chrome and a per-device "Show icon labels" setting

**Status:** accepted, implemented in #400
**Date:** 2026-12
**Scope:** web UI. Sizes: desktop and phone (≤ 720 px, `body[data-phone]`).
Labels: every control that shows an icon **and** text, plus the phone dock.
Related: ADR 0017 (icon set, `setIcon`), ADR 0011 (phone dock).

## Context

After #399 every button draws an SVG sized by its `font-size`, but the boxes
around them are unchanged. Measured from `web/style.css` (before):

| Element | Rule | Size |
|---|---|---|
| `.btn` (also `#q`, `select`) | `min-height: 32px; padding: 4px 12px` | 32 px high |
| `.icon-btn` | `min-width: 32px; padding: 2px 6px; font-size: 17px` | 32 × 32, icon 17 |
| `.btn.small`, `.btn.small.icon-btn` | `min-height: 26px`, `min-width: 26px`, `font-size: 14px` | 26 px, icon 14 |
| `.sync-status` | `min-height: 26px` | 26 px |
| `header.topbar` | `padding: 8px 14px` (phone `8px 8px`) | 8+32+8+1 border = **49 px** (both) |
| `.search-popup` | `top: 49px` (hard-coded) | tied to the top bar height |
| `--dropdown-size` | 28 px; 44 px at ≤ 720 px or coarse pointer | split buttons, `#notebooks` |
| `.tree-tools` | `padding: 8px` + 28 (44 phone) + 1 | **45 px** (phone **61 px**) |
| `.dock-tab` | `min-height: 56px; padding: 6px 2px; gap: 3px`, icon 20, label 11 px | 56 + 1 border = **57 px** (+ safe area) |

Text next to icons today: the dock labels (`.dock-label`, a span) and the
labelled buttons whose text is a bare text node after the icon (list below).
A text node cannot be styled, so hiding needs an element around it.

## Decision

### 1. Smaller chrome (CSS only)

| Element | After |
|---|---|
| `.icon-btn` | `min-width: 28px; padding: 2px 4px; font-size: 16px` |
| top bar controls (`header.topbar .btn`, `#q`, `#notebooks`) | `min-height: 28px`; `.sync-status` 24 |
| `header.topbar` desktop | `padding: 5px 12px` gives 5+28+5+1 = **39 px** (−10, −20 %) |
| `header.topbar` phone | `padding: 4px 6px`, visual height 32 gives 4+32+4+1 = **41 px** (−8, −16 %) |
| `.search-popup` | `top: var(--topbar-h)`; 39px, 41px on phone (replaces the literal 49) |
| `.btn.small` | `min-height: 24px`; `.btn.small.icon-btn` `min-width: 24px` (icon stays 14) |
| `.tree-tools`, `.multi-bar` | `padding: 5px 8px`: desktop 28+10+1 = **39 px** (−6); phone and coarse `--dropdown-size: 40px` gives **51 px** (−10) |
| `.dock-tab`, labels on | `min-height: 44px; padding: 4px 2px; gap: 2px`, icon 18: **45 px** (−12, −21 %) |
| `.dock-tab`, labels off | `min-height: 40px`: **41 px** (−16, −28 %) |

These are targets the tests pin (plus or minus 1 px); the commit that lands
them states the measured before and after.

**Touch target at least 40 px (phone only).** The visual box may be smaller
than the hit area. On `body[data-phone]` every control in `header.topbar`,
`.note-bar`, `.toolbar`, `.tree-tools` and `.multi-bar` gets
`position: relative; min-width: 40px` and an invisible extension:

```css
body[data-phone] :is(header.topbar, .note-bar, .toolbar, .tree-tools, .multi-bar) :is(.btn, .sync-status)::after {
  content: ""; position: absolute; left: 0; right: 0; top: 50%; height: 40px; transform: translateY(-50%);
}
```

The width is real (`min-width: 40px`; ghost buttons are transparent), the
vertical extension is the pseudo-element, which receives its button's pointer
events. Wrapped rows may overlap by a few px; the later control wins. This also
closes an existing gap (26 px small buttons on a phone). Dock tabs are
full-height flex children (40 or 44 px) and need no extension.

### 2. Preference

- Registry entry in `web/lib/prefs.js` `SETTINGS`:
  `iconLabels: { key: 'nr.iconLabels', choices: ['on', 'off'], fallback: 'on' }`.
  Like `treeCounts` and `statusBar` it is per browser (localStorage), is reset
  by `resetPreferences`, and travels only through the explicit preference
  export and import, never to the server. Default `on` keeps today's look.
- `applyPreferences()` (`app.js`, next to `dataset.counts`) adds
  `document.body.dataset.iconLabels = s.iconLabels;`. The existing
  `[data-setting]` change handler already persists and re-applies, so the toggle
  acts at once and survives a reload; no new wiring.
- Settings UI: **Appearance, Theme and text**, directly after "Text size",
  a checkbox bound like `treeCounts`:

```html
<label class="setting switch">
  <span class="setting-label">Show icon labels<small>Text beside or under icons (phone dock, Edit, Copy, History…). Off keeps icons only; names stay as tooltips.</small></span>
  <input type="checkbox" data-setting="iconLabels">
</label>
```

### 3. How labels are hidden: one body attribute, one visually-hidden rule

`setIcon(el, name, text)` (ADR 0017, amended here) wraps the text in
`<span class="btn-label">` and adds class `with-label` to `el`. The text
fallback for unknown names stays a plain text node and gets neither, so a
control whose "icon" is plugin text is never emptied. `hydrateIcons`,
`showMenu` and the dock go through `setIcon`; the dock keeps its `.dock-label`.

```css
.btn.with-label { position: relative; }
body[data-icon-labels="off"] :is(header.topbar, .note-bar, .toolbar, .tree-tools, .multi-bar, .dock) .btn-label,
body[data-icon-labels="off"] .dock-label {
  position: absolute; width: 1px; height: 1px; margin: -1px; padding: 0;
  overflow: hidden; clip: rect(0 0 0 0); white-space: nowrap; border: 0;
}
body[data-icon-labels="off"] .btn.with-label { min-width: 24px; padding: 2px 5px; }
```

Visually hidden, not `display: none`, so the text stays in the accessibility
tree: the **accessible name is the existing text**; no `aria-label` is added
and none can drift. The scope is by container, never `.btn-label` alone, so menu
items (`.ctx-menu` on `body`) keep their text. A per-element class was rejected:
it needs JS on every button and on every plugin button.

Controls affected (all have a `title` today except the dock tabs):

| Control | Text | Container | Tooltip |
|---|---|---|---|
| `.dock-tab` (every dock view) | view name | `.dock` | `sheet-dock.js` sets `title` to the label (new) |
| `#autoscrollbtn` | Scroll | `.note-bar` | `title` |
| `#copybtn` | Copy | `.note-bar` | `title` |
| `#historybtn` | History | `.note-bar` | `title` |
| `#notereloadbtn` | Reload | `.note-bar` | `title` |
| `#editbtn` | Edit | `.note-bar` | `title` |
| `#undobtn`, `#redobtn` | Undo, Redo | `.toolbar` | `title` |
| `#attachbtn` | Attach | `.toolbar` | `title` |
| `#tablebtn` | Table | `.toolbar` | `title` |

Not hidden, on purpose: text-only buttons with no icon (Save, Done, Sign in,
Use plain text, Copy and Paste in the editor, Edit, Save and Done in a split
pane, dialog buttons), because hiding would leave nothing; `#sync-status-label`
and `.net-status` (they report state, they do not name an icon); the brand; menu
items. Giving the editor buttons icons is a follow-up, not this ticket.
Icon-only controls (`aria-label` and `title`, plugin buttons from
`createTopbarButton`) are unchanged.

### 4. Phone fold-into-menu

`topbar-menu.js` builds the ⋮ menu from the registry label (`c.label`), not
from the button's DOM, so the menu keeps its text whatever the setting says.
`noteActionItems` in `mobile.js` uses its own labels the same way. `showMenu`
items render outside the scoped containers, so a `.btn-label` inside a
`.ctx-item` is never hidden. `#morebtn` and `#noteactionsbtn` are icon-only
(`aria-label` and `title`) in both modes. A plugin item without an icon uses
`el.textContent`, which still contains the visually hidden text.

### Alternatives considered

| Option | For | Against | Verdict |
|---|---|---|---|
| `font-size: 0` on the button, restore on the SVG | no markup change | breaks `em` sizing, fragile | rejected |
| `aria-label` on every button, drop the text | simple CSS | duplicated names that drift | rejected |
| `display: none` on the label | trivial | removes the accessible name | rejected |
| **Wrap text in `.btn-label`, hide by `body[data-icon-labels]`** | one rule, name stays, instant | `setIcon` output gains a span (`textContent` unchanged) | **chosen** |
| Larger visual buttons for the 40 px phone target | no pseudo-element | no height saving on phone | rejected |

## Security and privacy

Nothing leaves the device: one `nr.iconLabels` value (`on` or `off`) in
localStorage, validated by `readChoice`; no log, request or telemetry. Label
text is set with `createTextNode` or `textContent` as in ADR 0017, never
`innerHTML`. CSS only (no `style=`), so the CSP is unchanged. No Go change.

## Consequences

- `sw.js`: `style.css` changes, so bump `STATIC_CACHE` one version; `icons.js`
  is already precached.
- `setIcon` output gains a span: tests that read `textContent` stay green; tests
  using `childNodes` or `firstChild` text need updating.
- The top bar is 8 to 10 px shorter and the dock 12 to 16 px shorter, which
  gives the note area more room on a 390 × 844 screen.

## Tests

Unit (jest, jsdom):
1. `prefs.test.js`: `iconLabels` defaults to `on`; `off` round-trips; invalid
   values fall back to `on`; `resetPreferences` clears it; it is in
   `exportPreferences`.
2. `icons.test.js`: `setIcon(el, 'pen', 'Edit')` gives svg plus
   `span.btn-label` ("Edit"), `with-label` on `el`, `textContent` unchanged;
   a second call does not stack; no text gives no span; an unknown name or
   `constructor` gives a text node with neither span nor class.
3. `sheet-dock.test.js`: each tab has `title` equal to its label and a
   `.dock-label`.
4. Source and CSS scan (`settings-labels.test.js` style): `index.html` has
   `[data-setting="iconLabels"]` in `#set-appearance`; `style.css` scopes every
   `.btn-label` hide rule by container under `body[data-icon-labels="off"]`,
   never uses `display: none` for it, and has no literal `49px`.
5. App integration: toggling the checkbox sets `body.dataset.iconLabels` at once
   and writes `nr.iconLabels`; with it `off`, every `button` holding a
   `.btn-label` or `.dock-label` has a non-empty accessible name (`aria-label`
   or text content) **and** a non-empty `title`; the items from
   `collapsedMenuItems` and `noteActionItems` still carry their text.

E2E (Playwright; extend `mobile-dock.spec.js` and `panes.spec.js`; the config
has one chromium project, so each test sets the viewport itself, 1280×800 or
390×844):
1. **Heights** (labels on): top bar `getBoundingClientRect().height` at most 39
   desktop and 41 phone; dock at most 45; `.tree-tools` at most 39 desktop and
   51 phone. The before values (49, 49, 57, 45, 61) sit in the spec as a comment.
2. **Hit area**: at 390 px, for every visible control in the top bar, dock, tree
   tools and note bar: width at least 40 and, with `document.elementFromPoint`
   at the centre x and centre y ± 19, the point resolves to the control or a
   descendant. Dock tab height at least 40 with labels off.
3. **Setting**: open Settings, Appearance, uncheck "Show icon labels": at once
   `.dock-label` and `#editbtn .btn-label` are clipped (box at most 1×1), the
   dock is at most 41, a reload keeps it; a fresh browser context shows labels
   (per device); `getByRole('tab', { name: 'Tags' })` and
   `getByRole('button', { name: 'Edit' })` still resolve; the ⋮ menu still lists
   "Settings" and "Help" as text.
4. The search popup opens directly below the top bar (`top` equals the top bar
   bottom) in both viewports.
5. Screenshots with labels on and off for `docs/screenshots`.

## Implementation order

1. `refactor(web): setIcon wraps labels in .btn-label`: icons.js, sheet-dock
   `title`, tests 1 to 3.
2. `feat(web): iconLabels setting`: registry, `applyPreferences`, Settings
   checkbox, hide rules, unit tests 4 and 5.
3. `style(web): compact top bar, tools and dock`: sizes, `--topbar-h`, phone hit
   area, `sw.js` cache bump.
4. `test(web): e2e sizes, hit areas and label toggle`.
5. `docs:` ui-guide.md (setting, sizes), README settings list, a note in ADR 0017.

## Measured result (Chromium, `e2e/icon-compact.spec.js`, `NR_MEASURE_ONLY=1`)

| Element | Before | After |
|---|---|---|
| Top bar, 1280x800 | 51 px | 39 px |
| Top bar, 390x844 | 49 px | 41 px |
| `.tree-tools`, desktop | 45 px | 39 px |
| `.tree-tools`, phone | 61 px | 51 px |
| Phone dock, labels on | 57 px | 45 px |
| Phone dock, labels off | 57 px | 41 px |

The desktop top bar was 51, not 49, because `#q` (34) and `#notebooks` (30) were
taller than the 32 px buttons; both are now capped at 28 px. `--dropdown-size`
on phones is 40 px, so the #298 e2e checks 40 instead of 44. `STATIC_CACHE` is v20 (v21 with #403).
