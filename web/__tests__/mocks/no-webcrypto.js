/**
 * The integration tests of the offline store read it with the plain codec (they
 * look at queued operations and note copies directly). The app encrypts the
 * store whenever WebCrypto exists (#158, lib/device-codec.js), so these tests
 * boot it as on an http page: no `crypto.subtle`, the store stays plain.
 * Encryption has its own tests (device-codec.test.js) and Playwright reads the
 * ciphertext and decrypts it (e2e/offline-store-helper.js).
 *
 * The crypto object is shared by every test file of a worker: each file that
 * calls withoutWebCrypto() also calls restoreWebCrypto() in afterAll.
 */
export function withoutWebCrypto() {
  Object.defineProperty(globalThis.crypto, 'subtle', { value: undefined, configurable: true });
}

export function restoreWebCrypto() {
  delete globalThis.crypto.subtle; // back to the prototype's getter
}
