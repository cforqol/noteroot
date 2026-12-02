/**
 * Integration test for #128: the attachment manager's row list is
 * paginated (ATTACHMENTS_PAGE_SIZE rows per page) instead of rendering
 * every committed attachment at once — a vault with hundreds of
 * attachments used to mean hundreds of DOM rows (thumbnails, action
 * buttons, listeners) built in one go. Deferred from #122 as a
 * performance item, tracked under #26 (milestone 0.2.0 "Performance").
 */
import { readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { dirname, join } from 'node:path';

const here = dirname(fileURLToPath(import.meta.url));
const html = readFileSync(join(here, '..', '..', 'index.html'), 'utf8');

// 120 resources: three pages at the 50-per-page default (50, 50, 20).
const TOTAL = 120;
const resources = Array.from({ length: TOTAL }, (_, i) => ({
  sha: i.toString(16).padStart(64, '0'),
  filename: `file-${i}.txt`,
  mime: 'text/plain',
  size: 10,
}));

const respond = (status, body) => ({
  ok: status >= 200 && status < 300,
  status,
  statusText: String(status),
  headers: { get: () => '' },
  json: async () => body,
  text: async () => (typeof body === 'string' ? body : JSON.stringify(body)),
});

async function fakeFetch(url) {
  const u = new URL(url, 'http://x');
  const route = `GET ${u.pathname}`;
  switch (true) {
    case route === 'GET /api/v1/notebooks': return respond(200, { notebooks: [{ slug: 'nb' }] });
    case route === 'GET /n/nb/tree': return respond(200, { name: '', path: '', isDir: true, children: [] });
    case route === 'GET /n/nb/resources': return respond(200, { resources });
    default: return respond(200, {});
  }
}

const $ = (id) => document.getElementById(id);
const qa = (sel) => [...document.querySelectorAll(sel)];
const sleep = (ms = 0) => new Promise((r) => setTimeout(r, ms));
async function until(cond, label = 'condition') {
  for (let i = 0; i < 400; i += 1) {
    if (cond()) return;
    await sleep(5);
  }
  throw new Error(`timed out waiting for ${label}`);
}

beforeAll(async () => {
  document.documentElement.innerHTML = html.replace(/<script[\s\S]*?<\/script>/g, '');
  Object.defineProperty(window, 'matchMedia', {
    configurable: true,
    value: (media) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} }),
  });
  global.ResizeObserver = window.ResizeObserver = class {
    observe() {} unobserve() {} disconnect() {}
  };
  globalThis.fetch = fakeFetch;
  window.fetch = fakeFetch;
  await import('../../app.js');
  await until(() => $('tree-status').textContent !== '', 'initial boot (notebook auto-selected)');
});

async function openManager() {
  $('settingsbtn').click();
  $('attachments-manage').click();
  await until(() => !$('attachments-modal').hidden, 'attachments modal open');
  await until(() => qa('.attach-row').length > 0, 'rows loaded');
}

test('renders only the first page of rows, with a "Page 1 of 3" indicator and Prev disabled', async () => {
  await openManager();
  expect(qa('.attach-row').length).toBe(50);
  expect($('attachments-summary').textContent).toBe(`${TOTAL} of ${TOTAL} files`);
  const pager = $('attachments-pagination');
  expect(pager.textContent).toMatch(/Page 1 of 3/);
  expect(pager.querySelector('[data-page-action="prev"]').disabled).toBe(true);
  expect(pager.querySelector('[data-page-action="next"]').disabled).toBe(false);
});

test('Next renders the next page of (different) rows and updates the indicator', async () => {
  const firstPageShas = qa('.attach-row').map((r) => r.dataset.sha);
  $('attachments-pagination').querySelector('[data-page-action="next"]').click();
  await until(() => $('attachments-pagination').textContent.includes('Page 2 of 3'), 'page 2');

  const secondPageShas = qa('.attach-row').map((r) => r.dataset.sha);
  expect(secondPageShas.length).toBe(50);
  expect(secondPageShas.some((s) => firstPageShas.includes(s))).toBe(false);
  expect($('attachments-pagination').querySelector('[data-page-action="prev"]').disabled).toBe(false);
});

test('the last (partial) page shows the remainder and disables Next', async () => {
  $('attachments-pagination').querySelector('[data-page-action="next"]').click();
  await until(() => $('attachments-pagination').textContent.includes('Page 3 of 3'), 'page 3');

  expect(qa('.attach-row').length).toBe(TOTAL - 100); // 20 remaining
  expect($('attachments-pagination').querySelector('[data-page-action="next"]').disabled).toBe(true);
  expect($('attachments-pagination').querySelector('[data-page-action="prev"]').disabled).toBe(false);
});

test('Prev steps back a page', async () => {
  $('attachments-pagination').querySelector('[data-page-action="prev"]').click();
  await until(() => $('attachments-pagination').textContent.includes('Page 2 of 3'), 'back to page 2');
  expect(qa('.attach-row').length).toBe(50);
});

test('filtering to fewer rows than one page resets to page 1 and hides the pager', async () => {
  // Matches file-11 itself plus file-110..file-119: 11 rows, one page.
  $('attachments-search').value = 'file-11';
  $('attachments-search').dispatchEvent(new Event('input'));
  await until(() => $('attachments-summary').textContent.startsWith('11 of'), 'filtered to 11');

  expect(qa('.attach-row').length).toBe(11);
  expect($('attachments-pagination').textContent).toBe(''); // a single page needs no pager
});

test('clearing the filter goes back to page 1 of the full, paginated list', async () => {
  $('attachments-search').value = '';
  $('attachments-search').dispatchEvent(new Event('input'));
  await until(() => $('attachments-summary').textContent === `${TOTAL} of ${TOTAL} files`, 'filter cleared');

  expect(qa('.attach-row').length).toBe(50);
  expect($('attachments-pagination').textContent).toMatch(/Page 1 of 3/);
});

test('reopening the manager resets to page 1', async () => {
  $('attachments-pagination').querySelector('[data-page-action="next"]').click();
  await until(() => $('attachments-pagination').textContent.includes('Page 2 of 3'), 'moved off page 1');

  $('attachments-close').click();
  await openManager();
  expect($('attachments-pagination').textContent).toMatch(/Page 1 of 3/);
  expect(qa('.attach-row').length).toBe(50);
});
