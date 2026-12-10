/**
 * HTML to Markdown conversion for paste cleanup.
 * Uses turndown.js to convert clipboard HTML to clean Markdown.
 */

import { TurndownService } from './turndown.js';

const turndown = new TurndownService({
  headingStyle: 'atx',
  codeBlockStyle: 'fenced',
  bulletListMarker: '-',
});

// Strip unwanted tags together with their content (not a constructor option).
turndown.remove(['script', 'style', 'meta', 'link', 'head', 'title', 'noscript']);

turndown.addRule('stripClass', {
  filter: ['span', 'div', 'font'],
  replacement: (content) => content, // unwrap
});

/** Convert HTML to clean Markdown. */
export function htmlToMarkdown(html) {
  if (!html) return '';
  try {
    return turndown.turndown(html).trim();
  } catch {
    return '';
  }
}

/** Heuristic: does the HTML look like rich text (Word, Google Docs, web)? */
export function looksLikeRichText(html) {
  if (!html) return false;
  // Check for block tags or common Word/Google Docs markers
  return /<(p|div|h[1-6]|ul|ol|li|table|blockquote|span|font|b|i|u|strong|em)[^>]*>/i.test(html);
}

/** Get plain text from clipboard data, preferring text/plain. */
export function getPlainText(clipboardData) {
  return clipboardData?.getData('text/plain') || '';
}

/** Get HTML from clipboard data. */
export function getHtml(clipboardData) {
  return clipboardData?.getData('text/html') || '';
}

// What to do with a clipboard (#286): images first, then rich HTML as
// Markdown, else the plain text. One decision for the paste event and the
// toolbar's Paste button, so both behave the same. Returns
// {kind: 'images', files} | {kind: 'markdown' | 'text', text} | {kind: 'none'}.
export function decidePaste({ files = [], html = '', plain = '' } = {}) {
  if (files.length) return { kind: 'images', files };
  if (html && looksLikeRichText(html)) {
    const text = htmlToMarkdown(html);
    if (text) return { kind: 'markdown', text };
  }
  if (plain) return { kind: 'text', text: plain };
  return { kind: 'none' };
}
