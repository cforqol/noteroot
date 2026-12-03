import { jest } from '@jest/globals';
import {
  isForeignArchive, looksLikeNoterootExport, archiveEntries, describeArchiveImport, summarizeImport,
} from '../../lib/transfer.js';
import { importForeignArchive } from '../../lib/notes-api.js';

describe('isForeignArchive (#140)', () => {
  test('accepts zip and tar case-insensitively', () => {
    for (const n of ['a.zip', 'A.ZIP', 'b.tar']) expect(isForeignArchive(n)).toBe(true);
  });
  test('rejects tar.gz (the noteroot export path), rar and 7z (disabled), notes and nullish', () => {
    for (const n of ['a.tar.gz', 'a.tgz', 'a.rar', 'a.7z', 'a.md', 'a.zip.txt', null, undefined]) expect(isForeignArchive(n)).toBe(false);
  });
});

describe('looksLikeNoterootExport', () => {
  test('true when any entry is not an error', () => {
    expect(looksLikeNoterootExport([{ status: 'error' }, { status: 'created' }])).toBe(true);
    expect(looksLikeNoterootExport([{ status: 'skipped' }])).toBe(true);
  });
  test('false for all-error or empty plans', () => {
    expect(looksLikeNoterootExport([{ status: 'error' }, { status: 'error' }])).toBe(false);
    expect(looksLikeNoterootExport([])).toBe(false);
    expect(looksLikeNoterootExport()).toBe(false);
  });
});

describe('archiveEntries', () => {
  test('maps notes to plan entries and summarises attachments and skipped links', () => {
    const entries = archiveEntries({
      notes: [
        { path: 'a.md', status: 'created', attachments: 1, skippedRefs: ['x.png', 'y.png'] },
        { path: 'b.md', status: 'created', attachments: 2 },
        { path: 'c.md', status: 'error', message: 'note too large' },
        { path: 'd.md', status: 'created', attachments: 0, skippedRefs: ['z'] },
      ],
    });
    expect(entries.map((e) => e.message)).toEqual([
      '1 attachment, 2 links skipped', '2 attachments', 'note too large', '1 link skipped',
    ]);
    expect(summarizeImport(entries)).toMatchObject({ created: 3, error: 1 });
  });
  test('tolerates an empty response', () => {
    expect(archiveEntries()).toEqual([]);
    expect(archiveEntries({})).toEqual([]);
  });
});

describe('describeArchiveImport', () => {
  test('lists notes, attachments, skipped links and failures', () => {
    expect(describeArchiveImport({ notes: 2, attachments: 3, skippedRefs: 1, errors: 1 }))
      .toBe('2 new notes, 3 attachments added, 1 link skipped, 1 failed');
  });
  test('uses future tense for a dry run', () => {
    expect(describeArchiveImport({ notes: 1, attachments: 1, errors: 2 }, { dryRun: true }))
      .toBe('1 new note, 1 attachment to add, 2 cannot be imported');
  });
  test('says so when there is nothing to import', () => {
    expect(describeArchiveImport()).toBe('Nothing to import in this archive');
    expect(describeArchiveImport({})).toBe('Nothing to import in this archive');
  });
});

describe('importForeignArchive', () => {
  const ok = (body) => jest.fn(async () => ({
    ok: true, status: 200, headers: { get: () => '' }, clone() { return this; }, json: async () => body,
  }));

  test('POSTs the raw file with name, dest and dry_run in the query', async () => {
    const f = ok({ summary: { notes: 1 } });
    const file = { name: 'my notes.zip' };
    const res = await importForeignArchive('my nb', file, { dest: 'In box', dryRun: true }, f);
    expect(res).toEqual({ summary: { notes: 1 } });
    const [url, init] = f.mock.calls[0];
    expect(url).toBe('/n/my%20nb/import/archive?name=my+notes.zip&dest=In+box&dry_run=true');
    expect(init.method).toBe('POST');
    expect(init.body).toBe(file);
    expect(init.headers['Content-Type']).toBe('application/octet-stream');
  });

  test('omits dest and dry_run by default', async () => {
    const f = ok({});
    await importForeignArchive('nb', { name: 'a.tar' }, undefined, f);
    expect(f.mock.calls[0][0]).toBe('/n/nb/import/archive?name=a.tar');
  });

  test('surfaces the server error', async () => {
    const f = jest.fn(async () => ({
      ok: false, status: 415, statusText: '', headers: { get: () => '' }, clone() { return this; },
      json: async () => ({ error: 'unsupported archive type' }),
    }));
    await expect(importForeignArchive('nb', { name: 'a.pdf' }, {}, f)).rejects.toThrow('unsupported archive type');
  });
});
