import { htmlToMarkdown, looksLikeRichText, getPlainText, getHtml } from '../../lib/paste.js';

describe('htmlToMarkdown', () => {
  test('converts headings, lists and emphasis to clean markdown', () => {
    const md = htmlToMarkdown('<h1>Title</h1><ul><li>one</li><li>two</li></ul><p><strong>b</strong></p>');
    expect(md).toContain('# Title');
    expect(md).toMatch(/-\s+one/);
    expect(md).toMatch(/-\s+two/);
    expect(md).toContain('**b**');
  });

  test('unwraps span/div/font and drops script/style', () => {
    const md = htmlToMarkdown('<div><span>keep</span><font>me</font><script>evil()</script><style>p{}</style></div>');
    expect(md).toBe('keepme');
  });

  test('empty input yields empty string', () => {
    expect(htmlToMarkdown('')).toBe('');
    expect(htmlToMarkdown(null)).toBe('');
  });

  test('converter failure yields empty string', () => {
    expect(htmlToMarkdown(42)).toBe('');
  });
});

describe('looksLikeRichText', () => {
  test.each([
    ['<p>x</p>', true],
    ['<span style="a">x</span>', true],
    ['plain text', false],
    ['', false],
    [undefined, false],
  ])('%p -> %p', (html, want) => {
    expect(looksLikeRichText(html)).toBe(want);
  });
});

describe('clipboard accessors', () => {
  const cd = { getData: (t) => ({ 'text/plain': 'txt', 'text/html': '<b>h</b>' })[t] };
  test('read plain and html', () => {
    expect(getPlainText(cd)).toBe('txt');
    expect(getHtml(cd)).toBe('<b>h</b>');
  });
  test('missing clipboard or type gives empty string', () => {
    expect(getPlainText(null)).toBe('');
    expect(getHtml(undefined)).toBe('');
    expect(getPlainText({ getData: () => '' })).toBe('');
    expect(getHtml({ getData: () => undefined })).toBe('');
  });
});
