/**
 * The crash pad: the unsaved text of the note being edited, kept in
 * localStorage (`nr.pad.<slug>.<path>`, see app.js) so a crash or a failed save
 * does not lose it.
 *
 * Since #357 the text is sealed with the device key of the offline store
 * (device-codec.js `sealText`): localStorage holds ciphertext, with the tab id
 * and the time beside it in the clear (the crash-pad import and the drafts list
 * need them without the key). Where WebCrypto is missing (an http page) the pad
 * stays plain, like the offline store, and says so in Settings; where the key
 * cannot be set up no pad is written at all rather than a plain one. A plain pad
 * left by an earlier version still reads, and is replaced by a sealed one on the
 * next write.
 *
 * Sealing is asynchronous. A clear that comes while a write is sealing wins: the
 * write is dropped instead of bringing a saved note's pad back, and a write that
 * has been overtaken by a newer one is dropped too, so the older text never
 * lands over the newer.
 */

/**
 * @param {object} o
 * @param {Storage} o.storage
 * @param {() => Promise<{sealText, openText}|null>} o.getCodec  null: no WebCrypto here; rejects: the key failed
 * @param {() => string} o.tab  names this tab (the import leaves the pad of a live tab alone)
 * @param {() => number} [o.now]
 * @param {{warn: Function}} [o.log]
 */
export function createPadStore({ storage, getCodec, tab, now = () => Date.now(), log = console }) {
  const generation = new Map();

  return {
    /** The pad stored under `key` ({tab, baseSha, content, savedAt}) or null (none, unreadable). */
    async read(key) {
      try {
        const raw = storage.getItem(key);
        if (!raw) return null;
        const codec = await getCodec().catch(() => null);
        return codec ? await codec.openText(raw) : JSON.parse(raw);
      } catch (e) {
        // A corrupted draft is effectively lost — worth knowing why, since the
        // symptom (no recovery prompt where one was expected) otherwise looks
        // the same as never having had a draft at all.
        log.warn(`[draft] could not read the saved draft "${key}"`, e?.name);
        return null;
      }
    },

    /** Keep `content` (written over `baseSha`) under `key`. Resolves to whether it was stored. */
    async write(key, { baseSha, content }) {
      const gen = (generation.get(key) ?? 0) + 1;
      generation.set(key, gen);
      try {
        let codec;
        try {
          codec = await getCodec();
        } catch (e) {
          // A locked tab (passphrase lock, #356) keeps no draft, quietly.
          if (e?.name !== 'LockedError') log.warn(`[draft] no draft kept for "${key}": the device key could not be set up`, e?.name);
          return false;
        }
        const meta = { tab: tab(), savedAt: now() };
        const text = codec
          ? await codec.sealText({ baseSha, content }, meta)
          : JSON.stringify({ ...meta, baseSha, content });
        if (generation.get(key) !== gen) return false; // cleared or overtaken while sealing
        storage.setItem(key, text);
        return true;
      } catch (e) {
        // Quota or privacy mode: editing continues without a pad, so a
        // crash/close here loses unsaved work with no other trace of why.
        log.warn(`[draft] could not save a draft "${key}"`, e);
        return false;
      }
    },

    clear(key) {
      generation.set(key, (generation.get(key) ?? 0) + 1);
      try {
        storage.removeItem(key);
      } catch {
        /* ignore */
      }
    },
  };
}

/**
 * Re-seal the crash pads in `storage` from the codec `from` to `to` (#356). A pad
 * `to` already opens is left; a plain one is sealed; one neither opens is kept
 * untouched and counted. Resolves to `{resealed, unreadable}`.
 */
export async function rekeyPads(storage, from, to, prefix = 'nr.pad.') {
  const out = { resealed: 0, unreadable: 0 };
  const keys = [];
  for (let i = 0; i < storage.length; i += 1) {
    const k = storage.key(i);
    if (k?.startsWith(prefix)) keys.push(k);
  }
  for (const key of keys) {
    const raw = storage.getItem(key);
    let pad;
    try {
      const parsed = JSON.parse(raw);
      if (parsed?.nrEnc === 1) {
        try {
          await to.openText(raw);
          continue; // already under the new key
        } catch {
          pad = await from.openText(raw);
        }
      } else {
        pad = parsed; // a plain pad (no WebCrypto when it was written)
      }
    } catch {
      out.unreadable += 1;
      continue;
    }
    const { tab, savedAt, ...value } = pad;
    storage.setItem(key, await to.sealText(value, { tab, savedAt }));
    out.resealed += 1;
  }
  return out;
}
