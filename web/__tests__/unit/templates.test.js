import { applyTemplate, extractVariables, defaultNoteContent } from '../../lib/templates.js';

describe('applyTemplate', () => {
  test('substitutes built-in variables', () => {
    const out = applyTemplate(
      { content: '{{title}}|{{date}}|{{time}}|{{datetime}}|{{id}}|{{path}}|{{folder}}' },
      { title: 'T', path: 'a-T.md', folder: 'a' },
    );
    const [title, date, time, datetime, id, path, folder] = out.split('|');
    expect(title).toBe('T');
    expect(date).toMatch(/^\d{4}-\d{2}-\d{2}$/);
    expect(time).toMatch(/^\d{2}:\d{2}:\d{2}$/);
    expect(datetime).toMatch(/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}$/);
    expect(id.length).toBeGreaterThan(0);
    expect(path).toBe('a-T.md');
    expect(folder).toBe('a');
  });

  test('missing context fields and unknown variables become empty', () => {
    expect(applyTemplate({ content: '[{{title}}{{path}}{{folder}}{{nope}}]' })).toBe('[]');
  });

  test('custom variables override built-ins', () => {
    expect(applyTemplate({ content: '{{title}}-{{x}}', variables: { title: 'custom', x: 1 } }, { title: 'T' }))
      .toBe('custom-1');
  });

  test('empty or missing template yields empty string', () => {
    expect(applyTemplate(null)).toBe('');
    expect(applyTemplate({})).toBe('');
    expect(applyTemplate({ content: '' })).toBe('');
  });
});

describe('extractVariables', () => {
  test('returns unique names in order', () => {
    expect(extractVariables({ content: '{{a}} {{b}} {{a}}' })).toEqual(['a', 'b']);
  });
  test('no template or content gives empty list', () => {
    expect(extractVariables(null)).toEqual([]);
    expect(extractVariables({})).toEqual([]);
  });
});

describe('defaultNoteContent', () => {
  test('uses the file name without .md', () => {
    expect(defaultNoteContent('dir/My Note.md')).toBe('# My Note\n\n');
    expect(defaultNoteContent('X.MD')).toBe('# X\n\n');
  });
  test('falls back to Untitled for an empty basename', () => {
    expect(defaultNoteContent('dir/')).toBe('# Untitled\n\n');
  });
});
