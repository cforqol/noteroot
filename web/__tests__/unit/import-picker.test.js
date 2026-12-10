import { IMPORT_ACCEPT, classifyImport, describeImportFiles } from '../../lib/transfer.js';

describe('import picker (#191)', () => {
  const f = (name, size = 1, type = '') => ({ name, size, type });

  test('IMPORT_ACCEPT offers every supported archive and note type', () => {
    for (const ext of ['.zip', '.tar', '.gz', '.tgz', '.md', '.markdown', '.txt']) {
      expect(IMPORT_ACCEPT.split(',')).toContain(ext);
    }
  });

  test('classifyImport routes archives ahead of notes, zip/tar first', () => {
    expect(classifyImport([f('a.md'), f('b.zip')])).toMatchObject({ kind: 'foreign-archive', file: { name: 'b.zip' } });
    expect(classifyImport([f('x.TAR')]).kind).toBe('foreign-archive');
    expect(classifyImport([f('x.tar.gz')])).toMatchObject({ kind: 'archive', file: { name: 'x.tar.gz' } });
    expect(classifyImport([f('a.md'), f('p.png')])).toMatchObject({ kind: 'markdown' });
    expect(classifyImport([f('n.txt')]).kind).toBe('markdown');
  });

  test('classifyImport rejects everything else, and an empty selection', () => {
    expect(classifyImport([f('photo.png')]).kind).toBe('unsupported');
    expect(classifyImport([]).kind).toBe('unsupported');
    expect(classifyImport(null).kind).toBe('unsupported');
  });

  test('describeImportFiles lists name, size and type without content', () => {
    expect(describeImportFiles([f('a.zip', 10, 'application/zip')])).toEqual([
      { name: 'a.zip', size: 10, type: 'application/zip' },
    ]);
    expect(describeImportFiles(null)).toEqual([]);
  });
});
