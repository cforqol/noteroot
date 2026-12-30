# ADR 0017 — One bundled SVG icon set (Font Awesome Free) for every UI icon

**Status:** accepted (implemented for #399)
**Date:** 2026-12
**Scope:** web UI, desktop and phone alike. Folder icons chosen by the user
(emoji in the picker, `deco.emoji`) are data and stay emoji.
Related: ADR 0011 (phone dock), ADR 0010 (front-end plugins keep their API).

## Context

Button icons are emoji and Unicode glyphs (`☰ 🔍 ⚙ 📅 🗑 ⋯ ✕ ⊞ ⊟ ▾ ⟳ 🔓 📂 📦`),
set as text in `web/index.html`, `web/app.js`, `web/lib/*.js`; dock
icons are set in `app.js`. Each platform draws them from a different font:
size, weight and presence differ between desktop and phone, and emoji ignore
`color`, so they do not follow the theme.

## Decision

Use **one** icon family, **Font Awesome Free (solid)**, delivered as inline
SVG built by a small module and coloured by `currentColor`:

- `web/lib/icons.js`: a frozen map
  `ICONS = { name: { vb: "0 0 512 512", d: "<path data>" } }` holding **only**
  the icons in the inventory below, plus three helpers. No CDN, no webfont, no
  CSS file, no extra request.
- `icon(name)` returns an `SVGSVGElement` (`class="fa-icon"`, `viewBox`, one
  `<path>` with `fill="currentColor"`, `aria-hidden="true"`,
  `focusable="false"`). An unknown name throws, so a typo fails a test and not
  the UI.
- `setIcon(el, name, text = "")` replaces the children of `el` with the icon
  followed by the text (when given) and records `el.dataset.fa = name`. A name
  that is not an **own** key of `ICONS` (`Object.hasOwn`, so `constructor` or
  `__proto__` are not names) is rendered as plain text through
  `document.createTextNode` (keeps third-party plugin icons working). A state-dependent icon is one call; no text glyph is left.
- `hydrateIcons(root = document)` runs once at the top of `app.js`: every
  element with `data-fa="name"` gets `setIcon(el, name, el.textContent.trim())`,
  so a labelled button stays `<button data-fa="pen">Edit</button>`. (`data-icon`
  is already used by the folder picker, hence `data-fa`.)
- Style: `.fa-icon { width: 1em; height: 1em; fill: currentColor; flex: none;
  vertical-align: -0.125em; }`. The existing `font-size` rules (`.icon-btn`
  17px, `.btn.small.icon-btn` 14px, `.dock-icon` 20px, `.caret` 10px) keep
  sizing the icons, so no layout rule is rewritten. Fold carets switch between
  `caret-down` and `caret-right` instead of two text glyphs.

### Alternatives considered

| Option | For | Against | Verdict |
|---|---|---|---|
| Font Awesome webfont and CSS | one stylesheet | font file, flash of missing glyphs, large precache, thousands of unused glyphs | rejected |
| SVG sprite file with `<use>` | cacheable | an extra fetch and precache entry, `currentColor` through `<use>` is fiddlier, hydration still needed | rejected |
| **Inline path map in a JS module** | no new request, already in the precached module graph, only used icons, testable in jsdom | paths live in JS | **chosen** |
| Another set (Lucide, Material) | nicer | the ticket asks for Font Awesome Free | rejected |

## Security and privacy constraints (review of #399, design mode)

- **No HTML parsing of strings.** `icon()` and `setIcon()` build nodes only
  with `createElementNS`, `setAttribute` and `createTextNode`/`textContent`.
  `innerHTML`, `insertAdjacentHTML`, `outerHTML` and `DOMParser` are never used
  on a plugin, user or server string; the `icons.js` source-scan test fails
  on any of them. `ICONS` values are trusted constants in the bundle, never
  read from plugin input, storage or the network. A plugin `topbarItem.icon`
  or a `showMenu` `item.label` is therefore text, never markup.
- `hydrateIcons` reads `data-fa` only from the shipped `index.html`; it applies
  the same own-key check, so an attribute present in a note's DOM cannot
  select anything but a bundled icon.
- No data is collected, stored, logged or sent: the module is static and makes
  no request. `data-fa` carries an icon name, not user data.
- No new third party at runtime (no CDN, no webfont, no SDK).

## Platform checks

- **CSP** (`internal/httpapi/middleware.go:62-73`): inline SVG built with
  `createElementNS` is DOM, not script or style. `style-src 'self'` only blocks
  `style=` attributes and `<style>` blocks, which the helper never writes
  (sizing is in `style.css`; CSSOM `el.style.x` is not blocked and is not
  used either). **No Go change.** The mask `data:` URI lives in `style.css`
  (a same-origin stylesheet, so `style-src 'self'` is satisfied) and is fetched
  as an image, so it is governed by `img-src 'self' data: blob:`. The existing
  img-src tests in `middleware_test.go` pin `data:` and stay unchanged: they
  are the guard against someone tightening it. An SVG in a `data:` mask image
  is not a document and runs no script.
- **embed.go**: `web/embed.go` embeds `lib` as a whole, so `lib/icons.js`
  and `lib/vendor/fontawesome/` are served. **No change.**
- **Service worker** (`web/sw.js`): `icons.js` is statically imported, so it
  is on the boot graph and `web/__tests__/unit/sw.test.js` fails unless
  `"/lib/icons.js"` is added to `STATIC_ASSETS`. **Add that one entry and
  bump `STATIC_CACHE` from `v18` to `v19`** (style.css and index.html change
  too, so old shells must be dropped). The licence files are not precached.
- **Offline cache** (`OFFLINE_CACHE`, `offline-*.js`): holds notes and
  images, never app assets. **No change.**
- **Plugins**: `topbarItem.icon` stays a string. `ui-plugins.js` calls
  `setIcon(el, item.icon)`; built-ins switch to names (Calendar
  `calendar-days`, Pomodoro `stopwatch`), any other string renders as text.

## Inventory

Names are Font Awesome Free 6 solid names; the implementer confirms each
against the pinned release and records the version in the vendor README.
Line numbers are as of commit 62f6cf6.

### `web/index.html`
| Line | Control | Glyph | FA icon |
|---|---|---|---|
| 20 | `#treebtn` | ☰ | `bars` |
| 22 | `#sync-status` `.sync-icon` | ⟳ | `arrows-rotate` (same for every state, colour carries it) |
| 27 | `#notebook-lock-btn` | 🔓 | `lock-open` (also `lock`) |
| 29 | `#search-btn` | 🔍 | `magnifying-glass` |
| 33, 72, 193, 214, 221, 257 | close and clear buttons | ✕ | `xmark` |
| 39 | `#notemenu` | ⋯ | `ellipsis` |
| 40 | `#splitbtn` | ◫ | `table-columns` |
| 41 | `#readpanebtn` | ▤ | `table-list` |
| 43 | `#themebtn` | ◐ | `circle-half-stroke` |
| 44 | `#helpbtn` | ? | `circle-question` |
| 45 | `#settingsbtn` | ⚙ | `gear` |
| 46 | `#morebtn` | ⋮ | `ellipsis-vertical` |
| 58, 76 | `#new-more`, `#multi-download-more` | ▾ | `caret-down` |
| 60 | `#todays-note` | 📅 | `calendar-day` |
| 66, 67 | `#tree-expand`, `#tree-collapse` | ⊞ ⊟ | `square-plus`, `square-minus` |
| 73 | `#multi-move` | 📂 | `folder-open` |
| 75 | `#multi-download` | 📦 | `box-archive` |
| 78, 130 | `#multi-delete`, `#trash-empty-all` | 🗑 | `trash-can` |
| 81 | Pins header | 📌 | `thumbtack` |
| 85 | `.tree-locked-icon` | 🔒 | `lock` |
| 92, 98, 105, 113, 119, 126 | section `.caret` | ▾ | `caret-down` (folded: `caret-right`) |
| 128 | `#trash-sort-field` | ⇅ | `sort` |
| 129 | `#trash-sort-dir` | ▲ | `caret-up` (descending: `caret-down`) |
| 149 | `#autoscrollbtn` | ▶ | `play` (running: `pause`) |
| 150 | `#copybtn` | ⧉ | `copy` |
| 151 | `#historybtn` | 🕐 | `clock-rotate-left` |
| 152 | `#notereloadbtn` | ⟳ | `arrows-rotate` |
| 153 | `#noteactionsbtn` | ⋯ | `ellipsis` |
| 154 | `#editbtn` | ✎ | `pen` |
| 162, 163 | `#undobtn`, `#redobtn` | ↶ ↷ | `rotate-left`, `rotate-right` |
| 164 | `#attachbtn` | 📎 | `paperclip` |
| 166 | `#tablebtn` | ▦ | `table` |
| 191 | `#split-swap` | ⇄ | `right-left` |
| 1026, 1028 | history newer and older | ◀ ▶ | `chevron-left`, `chevron-right` |

Prose that names a button (`index.html:422,426,772`, `lib/help.js:70,96-99`,
`app.js:2991`, `daily-notes.js:35`) is reworded to words ("the sidebar
button", "the More menu", "Today's note") so it cannot drift from the drawn
icon. `Ctrl/⌘`, the arrow in "Settings → X" and `Alt+↑/↓` are keyboard and
prose text and stay.

### `web/app.js`
| Line | Use | Glyph | FA icon |
|---|---|---|---|
| 1005, 1028, 1082, 1251, 1730, 1755, 3895, 7275 | fold carets | ▾ ▸ | `caret-down`, `caret-right` (one `setCaret(el, folded)` helper) |
| 842 | offline image note | 🖼️ | `image` |
| 1324, 2501, 3045, 3974, 9544 | `emptyState` icon | ⚠️ | `triangle-exclamation` |
| 2306, 2320 | `emptyState` | 📓 🗒 | `book`, `note-sticky` |
| 2479 | `emptyState` encrypted | 🔐 | `key` |
| 2545 | `emptyState` offline | 📡 | `tower-broadcast` |
| 2564 | `emptyState` locked | 🔒 | `lock` |
| 2989 | `emptyState` split | ◫ | `table-columns` |
| 3955 | `emptyState` search | 🔍 | `magnifying-glass` |
| 3729, 3730 | notebook select options "✎ Rename", "🗑 Delete" | ✎ 🗑 | glyph dropped, text only (an option cannot hold SVG) |
| 3739, 7426-7432 | option stamp | 🔒 | text suffix ` (locked)` |
| 7509-7515 | option stamp | 🔐 | text suffix ` (encrypted)` |
| 7240, 9318 | restore and reset-key buttons | ↺ | `rotate-left` |
| 7291 | trash sort direction | ▼ ▲ | `caret-down`, `caret-up` |
| 7308 | sort menu current mark | ✓ | `check` (menu item `icon`) |
| 7899-7909 | notebook lock button | 🔓 🔓 🔒 | `lock-open`, `lock-open`, `lock` |
| 8318-8323 | `THEME_ICON` | ◐ ☀ ☾ | `circle-half-stroke`, `sun`, `moon` |
| 8400-8416 | dock `icon:` | 🗒 📅 🏷 🗂 💬 🗑 ☰ 🔗 | `note-sticky`, `calendar-day`, `tag`, `folder-tree`, `comments`, `trash-can`, `bars`, `link` |
| 8442 | autoscroll button | ⏸ ▶ | `pause`, `play` |
| 8828, 8831 | integration test result | ✓ ✗ | `check`, `xmark` |
| 9641-9645 | attachment status | ● ✕ ○ | `circle-check`, `circle-xmark`, `circle-question` |

Not touched: `app.js:6741-6750` (folder icon picker pool) and
`tree-view.js:355` `deco.emoji`: user data, tagged `// glyph-ok: user data`.

### `web/lib/*.js` and plugins
| File:line | Use | FA icon |
|---|---|---|
| `daily-notes.js:65`, `tree-view.js:216, 313` | row menu | `ellipsis` |
| `tree-view.js:205` | folder row | `folder-open` |
| `tree-view.js:352` | row caret | `caret-right`, `caret-down` |
| `tree-view.js:355` | default folder 📁 📂, lock 🔒 | `folder`, `folder-open`, `lock`; user emoji stays text |
| `tree-view.js:425` | row lock mark | `lock` |
| `sheet-dock.js:48` | dock icon becomes `setIcon(icon, v.icon)` | names above |
| `sync-panel.js:348` | close | `xmark` |
| `table-dialog.js:64, 90` | delete column and row | `xmark` |
| `drawing-ui.js:49, 50, 65, 66` | pen, eraser, undo, redo | `pen`, `eraser`, `rotate-left`, `rotate-right` |
| `topbar-settings.js:87, 90` | move up and down | `arrow-up`, `arrow-down` |
| `prefs.js:592, 593` | `TOPBAR_ITEMS` icons | `circle-half-stroke`, `circle-question` |
| `ui-plugins.js:70`, `topbar-settings.js:72` | plugin item icon | `setIcon` (text fallback) |
| `mobile.js:7-10` | action sheet labels ⧉ 🕐 ⏸ ▶ ✎ | items get `icon: "copy"` and so on; the label loses the glyph |
| `topbar-menu.js:37` | label built from `el.textContent` | pass `icon: el.dataset.fa` |
| `plugins/calendar/plugin.js:15`, `plugins/pomodoro/plugin.js:24` | 📅 🍅 | `calendar-days`, `stopwatch` |

`showMenu` (`dialog.js:217`) gains an optional `item.icon` (a name): the item
renders `setIcon(b, item.icon, item.label)`; without it nothing changes.

### CSS
- `style.css:450, 463` (✓ multi-select mark) and `452` (◫ split mark) are
  pseudo-element text. Replace with a `mask` (plus the `-webkit-mask` twin) using a `data:` SVG on
  `background: currentColor` (`img-src` allows `data:`); the e2e run confirms
  it, and if a browser refuses it the tree row adds a real `<svg>` instead.
  `473` (a bullet dot) stays.
- `.dock-icon` (1282) and `.sync-icon` (1572-1579) keep their rules; the spin
  animation now turns the SVG (`display: inline-block` is already set).

## Light, dark and phone

Icons inherit `color`, so `.ghost`, `.ghost-danger`, `.locked-open`,
`[aria-selected=true]` and the theme variables colour them in both themes. The
same SVG is drawn on desktop and phone. Accessible names stay on the button
(`aria-label`, `title`); icons are `aria-hidden`.

## Licence handling

Font Awesome Free **icons** are CC BY 4.0: attribution and a link to the
licence are required, no share-alike. The project licence (MIT + Commons
Clause) covers the code; the icon paths stay CC BY 4.0.

1. `web/lib/icons.js` starts with the attribution FA asks for
   (`Font Awesome Free <version> by @fontawesome - https://fontawesome.com
   License - https://fontawesome.com/license/free (Icons: CC BY 4.0)`) and states
   the paths are unmodified. The vendor `README.md` pins an exact release
   (for example `6.x.y`, not a range), the download URL, the SHA-256 of the
   release archive the paths came from and of each source `.svg` used. The
   implementer takes the archive from the official GitHub release (not a CDN
   or npm mirror) and records the verification commands. An upgrade is one
   commit changing version, checksums and paths together.
2. `web/lib/vendor/fontawesome/LICENSE.txt` (the icons licence text) and
   `README.md` (version, source, which svg files the paths came from, the icon
   list) follow the existing `vendor/hljs` and `vendor/d2` pattern. `embed.go`
   embeds and serves both, so the notice ships with the binary.
3. Root `README.md`, "License" section: a "Third-party" line (icons by Font
   Awesome Free, CC BY 4.0, link to the vendor folder). The bundled-library
   list in `docs/architecture.md` (about line 695) gets the same line.

## Tests

0. Security tests (same file): `setIcon(el, "<img src=x onerror=1>")` and
   `setIcon(el, "constructor")` leave only a text node (no element child, no
   `data-fa`); the `icons.js` source has no `innerHTML`, `insertAdjacentHTML`,
   `outerHTML` or `DOMParser`; the vendor README names a version and SHA-256.
1. `web/__tests__/unit/icons.test.js`: `icon()` returns an svg with
   `currentColor` fill, `aria-hidden`, a valid `viewBox` and a non-empty path;
   unknown name throws; `setIcon` keeps the text, sets `data-fa` and replaces
   (never stacks) the previous icon; `hydrateIcons` handles bare and labelled
   buttons; the text fallback for plugin strings.
2. **Name integrity** (same file): every `data-fa` in `index.html`, and every
   name given to `icon(`, `setIcon(` or an `icon:` property in `app.js`,
   `lib/*.js` and the plugins (source scan), is a key of `ICONS`; and every
   key of `ICONS` is used at least once, so the map stays minimal.
3. **Glyph guard** `web/__tests__/unit/no-glyph-icons.test.js`:
   - `index.html`: for each button and each `.caret`, `.sync-icon`,
     `.tree-locked-icon` element, the inner text with tags removed must not
     match `GLYPH`: `\p{Extended_Pictographic}` or the ranges U+2190-21FF,
     U+2300-23FF, U+25A0-27BF, U+2B00-2BFF, plus ⋮ ⋯ ⊞ ⊟ ⟳, and a button whose
     whole text is `?`.
   - JS: every non-comment line of `app.js`, `lib/*.js` (not `vendor/`,
     `turndown*`, `help.js`) and `plugins/*/plugin.js` that matches `GLYPH`
     fails, after removing the prose allowlist (`Ctrl/⌘`, `⌘`, ` → `,
     `Settings →`, `↔`, `Alt+↑/↓`, `…`) and skipping lines tagged
     `// glyph-ok: <reason>` (folder picker pool, `deco.emoji`).
   - An icon-only button has an `aria-label` (index.html scan and the jsdom
     integration DOM after boot).
4. About 16 existing test files in `web/__tests__` and `web/e2e` assert
   glyph text (`topbar-menu`, `topbar-settings`, `notebook-lock`, `app-ui`,
   `tree-view`, ...): they switch to `data-fa` or the `svg.fa-icon` child.
   `sw.test.js` passes with the one new entry.
5. One Playwright check, desktop and a 390 px phone project: the top bar, the
   dock and the sidebar toolbar hold `svg.fa-icon` with non-zero boxes and the
   computed `fill` equals the button `color`, in light and dark.

## Consequences

- No new request, dependency, font or build step; one leaf file in the module
  graph (about 8 KB for roughly 70 icons).
- Adding an icon is: copy one path into `ICONS`, use the name. The guard and
  integrity tests keep emoji from creeping back.
- The plugin API is unchanged; unknown icon strings still render as text.
- `<option>` text cannot hold SVG (text suffixes); the three CSS marks use a
  mask.

## Implementation order (small commits, each green)

1. `feat(web): icons module` — `lib/icons.js`, `.fa-icon` CSS, vendor
   LICENSE and README, sw `STATIC_ASSETS` entry and cache bump,
   `icons.test.js`.
2. `feat(web): index.html buttons use data-fa` — HTML inventory, `hydrateIcons`
   first in `app.js`, update the affected tests.
3. `refactor(web): state icons through setIcon` — lock button, theme, carets
   (`setCaret`), sort direction, autoscroll, restore and reset, attachment and
   integration status.
4. `refactor(web): menus, dock, tree and lib buttons` — `showMenu` `item.icon`,
   `mobile.js`, `topbar-menu.js`, dock names, `tree-view.js`,
   `daily-notes.js`, `sync-panel.js`, `table-dialog.js`, `drawing-ui.js`,
   `topbar-settings.js`.
5. `refactor(web): empty states, plugin icons, option stamps` — `emptyState`
   icons, plugin names with the `ui-plugins.js` fallback, option text
   suffixes, prose rewording in `help.js` and `index.html`.
6. `refactor(web): CSS marks` — the ✓ and ◫ pseudo-elements.
7. `test(web): glyph guard and name integrity`, then the Playwright check.
   The guard lands last so earlier commits stay green; `glyph-ok` tags go in
   with commit 5.
8. `docs:` README third-party line, `architecture.md`, `ui-guide.md`.


**Amended by ADR 0018 (#400):** `setIcon` puts the text in `span.btn-label` and adds `with-label` to the element.
