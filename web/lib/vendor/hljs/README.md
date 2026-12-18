# Vendored highlight.js 11.13.0

Files are the jsDelivr minified builds of `highlight.js@11.13.0`
(`lib/core.min.js`, `lib/languages/<lang>.min.js`, BSD-3-Clause, see LICENSE).
jsDelivr serves them as CommonJS; each file is wrapped into an ES module by
prepending `const module = { exports: {} };` and appending
`export default module.exports;`, and the sourceMappingURL comment is removed.
Nothing else is changed. To upgrade, re-download the same files for the new
exact version and repeat the wrapping.
