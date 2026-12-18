# Vendored mermaid 11.17.2

Files are the unmodified `dist/mermaid.esm.min.mjs` and
`dist/chunks/mermaid.esm.min/*.mjs` (source maps left out) of the npm package
`mermaid@11.17.2` (MIT, see LICENSE). `app.js` imports the entry file from this
folder, so no third-party script origin is needed in the CSP (#345). The
diagram types are lazy chunks; the service worker caches each one the first
time it is used, so a diagram type that was shown once online renders offline.
To upgrade, download the same files of the new exact version (`npm pack
mermaid@X.Y.Z`) and replace this folder's `.mjs` files.
