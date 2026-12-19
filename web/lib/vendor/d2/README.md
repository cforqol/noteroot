# Vendored d2.js 0.3.0

`index.js` is the unmodified `dist/browser/index.js` of the npm package
`@terrastruct/d2@0.3.0` (the D2 diagram engine compiled to WebAssembly, embedded
as base64; MPL-2.0, see LICENSE.txt and THIRD_PARTY_NOTICES.txt). `app.js` loads
it only when a note contains a `d2` block (#353).

To upgrade: `npm pack @terrastruct/d2@X.Y.Z`, replace the three files, check the
new `index.js` has no network code (`fetch`, `XMLHttpRequest`, `WebSocket`,
`sendBeacon`, `importScripts`) and, because the service worker caches the file
cache-first once it was used, **bump `STATIC_CACHE` in `web/sw.js`** so installed
clients fetch the new engine.
