// Reads a store of the browser's offline database (`noteroot-offline`) from a
// test, decrypting the sealed payloads the way the app does (#158): the device
// key lives in `noteroot-offline-key` and is usable, not exportable, so the
// decryption runs inside the page. Records written without encryption (an
// http page) are read as they are. Resolves to the records with the payload
// fields merged in; `raw: true` returns the records untouched.
export function readOfflineStore(page, storeName, { raw = false } = {}) {
  return page.evaluate(async ([name, wantRaw]) => {
    const idb = (n) => new Promise((resolve, reject) => {
      const o = indexedDB.open(n);
      o.onerror = () => reject(o.error);
      o.onsuccess = () => resolve(o.result);
    });
    const db = await idb('noteroot-offline');
    let recs = [];
    if (db.objectStoreNames.contains(name)) {
      recs = await new Promise((resolve, reject) => {
        const r = db.transaction(name).objectStore(name).getAll();
        r.onsuccess = () => resolve(r.result);
        r.onerror = () => reject(r.error);
      });
    }
    db.close();
    if (wantRaw) return recs;
    let key = null;
    if (recs.some((x) => x.sealed?.nrEnc === 1)) {
      const kdb = await idb('noteroot-offline-key');
      key = await new Promise((resolve) => {
        const g = kdb.transaction('keys').objectStore('keys').get('device-v1');
        g.onsuccess = () => resolve(g.result);
        g.onerror = () => resolve(null);
      });
      kdb.close();
    }
    const out = [];
    for (const x of recs) {
      let payload = x.sealed;
      if (payload?.nrEnc === 1) {
        payload = JSON.parse(new TextDecoder().decode(await crypto.subtle.decrypt({ name: 'AES-GCM', iv: payload.iv }, key, payload.ct)));
      }
      out.push({ ...x, ...payload });
    }
    return out;
  }, [storeName, raw]);
}
