# Vendored Font Awesome Free 6.7.2 (icons only)

`../../icons.js` holds the SVG path data of the **solid** icons the UI uses
(ADR 0017), copied unmodified from the `svgs/solid/<name>.svg` files of
Font Awesome Free **6.7.2**. Only the icons listed below are included: no
webfont, no CSS, no brand or regular icons.

- Icons: CC BY 4.0 (https://creativecommons.org/licenses/by/4.0/), copyright
  Fonticons, Inc. Attribution: "Font Awesome Free 6.7.2 by @fontawesome -
  https://fontawesome.com - License: https://fontawesome.com/license/free".
- `LICENSE.txt` is the unmodified `LICENSE.txt` of the release (the Font
  Awesome Free licence).
- The rest of the project is under its own licence; the icon paths stay CC BY 4.0.

## Source

Official GitHub release tag (not a CDN or npm mirror):

    https://github.com/FortAwesome/Font-Awesome/archive/refs/tags/6.7.2.zip

SHA-256 of that archive (`6.7.2.zip`):

    08b6e6b524dbb2cf489f761a228f053aed7ae1ad68879f12ba5feb1483789ed9

SHA-256 of `LICENSE.txt` (from the archive, identical to the file here):

    9b914eae88817d63b576eab5aafde7068c7a1abae125d7cdfb034f1da43a9afc

Verify:

    curl -sL -o fa.zip https://github.com/FortAwesome/Font-Awesome/archive/refs/tags/6.7.2.zip
    sha256sum fa.zip                      # must match the archive hash above
    unzip -q fa.zip -d fa                 # into an empty directory
    sha256sum fa/Font-Awesome-6.7.2/svgs/solid/<name>.svg   # must match the table

Each `path` in `icons.js` is the single `d` attribute of the matching file and
its `vb` is that file's `viewBox`.

To upgrade: one commit that changes the version here and in `icons.js`, the
archive and per-file checksums, and the paths together.

## Icons

<!-- BEGIN ICONS -->
| Icon | Source file | SHA-256 of the source file |
|---|---|---|
| `arrow-down` | `svgs/solid/arrow-down.svg` | `fb89af96142a126828555419bc32b92ebf9a93f79bab570730152ab0eb114643` |
| `arrow-up` | `svgs/solid/arrow-up.svg` | `7520187e5d6be7145b9a45b776b4beb4a061c96dbac77397dbc858182f1a76be` |
| `arrows-rotate` | `svgs/solid/arrows-rotate.svg` | `0d0ead6a88be1d99e76d16886f91a2582984012a9b929764169f8d4080baf084` |
| `bars` | `svgs/solid/bars.svg` | `2befb3dfad1c92d1099119de4dcc8145d88279a2825108d3df23910952437403` |
| `book` | `svgs/solid/book.svg` | `6c41dbf9aee64f39b1bbd3305bced7aee86353a8078470cd0f7ce5d159e2162e` |
| `box-archive` | `svgs/solid/box-archive.svg` | `89bb8d388031dbfe2cdcaee3a7cda6befbc18aad784ec0a6387ca59895d44fba` |
| `calendar-day` | `svgs/solid/calendar-day.svg` | `594d69012ef1884caaff3e33e8e5ba003d05b0c2a2ee98589520a03bc57668ea` |
| `calendar-days` | `svgs/solid/calendar-days.svg` | `7977c71e0b6214af19e802f8cffefab138b1ee774dbe636811ab9b73c4be7f60` |
| `caret-down` | `svgs/solid/caret-down.svg` | `ecf2642058710291910c0aefa6e1f6d648d0d64f93379777f6bf1188e577ec81` |
| `caret-right` | `svgs/solid/caret-right.svg` | `f9a727c76f6b5599465968cc23b3fc6de92759e334047732a6f11177f04dddab` |
| `caret-up` | `svgs/solid/caret-up.svg` | `fea94f264e7ade5ea436b0fec1a1ab39a7a896ada5cc3fbcdd78395fe40ecf04` |
| `check` | `svgs/solid/check.svg` | `238257f08a1167f608209d7ef44fa3eaa59859811a2cedeab34cd9b63667e410` |
| `chevron-left` | `svgs/solid/chevron-left.svg` | `14f510f679e05abc31317c754c890ccac79e7780d9adb15f7cc9b0ed43a791ab` |
| `chevron-right` | `svgs/solid/chevron-right.svg` | `4fac1f4b7bead300d2bf49b8bf6f0984ac4fce3fe870116cd54637072a9376b7` |
| `circle-check` | `svgs/solid/circle-check.svg` | `c2c10f625e45e8a918a6d74a063670394ad0a5078b6dd88d92f9a5ac7cb6d612` |
| `circle-half-stroke` | `svgs/solid/circle-half-stroke.svg` | `7a66a3750d7df6c744babbba0dd8861d1f02876d151638ba3bf78cab2655a4cb` |
| `circle-info` | `svgs/solid/circle-info.svg` | `76a4160cf2229bdb5e2a24cf9028a13425e87bb496d46ca5ace4a91b7531d1d0` |
| `circle-question` | `svgs/solid/circle-question.svg` | `f410a7c686468fe959f5ce92a69c35583486a1049e4f4515bd9f64bb55fe6f5f` |
| `circle-xmark` | `svgs/solid/circle-xmark.svg` | `86a4505a783e8162642e11d0d7ad58acf0d9fde76ec040539bfe2203979a8123` |
| `clock-rotate-left` | `svgs/solid/clock-rotate-left.svg` | `fd68973d039b960835d942bf7f43b3f509ee4daf5d4067d8d9ddead8efd8716b` |
| `comments` | `svgs/solid/comments.svg` | `e1f0a7ce49db93093d1d9ec7f23b71feb47d1ceb0be17b670bb1d71315f41537` |
| `copy` | `svgs/solid/copy.svg` | `d983dbfe6de7e2c4750267fb35feb0c843b74b3fa2e8e3f8d3a2dce944bd2b85` |
| `ellipsis` | `svgs/solid/ellipsis.svg` | `806b54151d67522356d3240a4e0fec0692bccc4e389ebc7d18cf7c4a7683c391` |
| `ellipsis-vertical` | `svgs/solid/ellipsis-vertical.svg` | `4286488759cb39480ea49e30ee4c4d1c560c37b2b442b63f3d9e4b45dbd1122d` |
| `eraser` | `svgs/solid/eraser.svg` | `14567e4b595e23d1379e577b3b9f7b993099df33a6a868b24c621946e88b7dbf` |
| `folder` | `svgs/solid/folder.svg` | `34439b2ff127204490027ba3d452301d9e241f50706131c9b159636ad0106f33` |
| `folder-open` | `svgs/solid/folder-open.svg` | `a41c1daeea1542925ec914134b4e97e86b830f50898e5ce7f889de92341b4370` |
| `folder-tree` | `svgs/solid/folder-tree.svg` | `757fbeeb0fb13c250f9a38f84248be21e34a87fae03bd3a270fa62d55a20bacb` |
| `gear` | `svgs/solid/gear.svg` | `b9a38444d7af356e89bb9b2d11852847f969e8b9a45981ca0a1387477247ae81` |
| `image` | `svgs/solid/image.svg` | `e7e5d63b9fa0b26f56dde7d3b1f6d918fbb2d3cfc93322aff57ed968f19700c4` |
| `key` | `svgs/solid/key.svg` | `ccb59b45b388c7183fbd2542da80d41d5941f180e0556bf440f3938474d6b80e` |
| `layer-group` | `svgs/solid/layer-group.svg` | `2258d9c85ad933a36f5c2c8ffe3674b16446294c6bb4b83b7b98c7fece601ad3` |
| `link` | `svgs/solid/link.svg` | `457e42a7322ec454c3ae81e07d998e7521726a805b61515c6b29443f0f0bbc21` |
| `lock` | `svgs/solid/lock.svg` | `c235ecb8a5bfed86989c97d9be37b9647cb3f3ae3218c2f8afcbcc4e13289218` |
| `lock-open` | `svgs/solid/lock-open.svg` | `eaa06380a14fe2712df5c0629005ee6ed2f96a25f063e6413a14bdcb8ae68bf5` |
| `magnifying-glass` | `svgs/solid/magnifying-glass.svg` | `3cc27edf236a3897050eda88c5e700c1d713dbd90270f9b52560184c162bcc2e` |
| `moon` | `svgs/solid/moon.svg` | `05d1bbe1770543053e5e0baf8d41c0600aad05ce8e3d1e7a2315b8557a7883cd` |
| `note-sticky` | `svgs/solid/note-sticky.svg` | `e728947607772c164f722e387f26532c0b041c7b7fa6f47f304d59462da5a017` |
| `paperclip` | `svgs/solid/paperclip.svg` | `830be1674aa37b63e36cee237f1b8c84d6e38544ddc447104f2b97bb063c5cfe` |
| `pause` | `svgs/solid/pause.svg` | `4b15ab1213bb3101628d4ab50da5bf91d28b8ec202fb878eef131237db000bdf` |
| `pen` | `svgs/solid/pen.svg` | `e5f608b0a297d4b113dbbe846450a0e5ace73643ee564bdaed8e5ae7305a247d` |
| `play` | `svgs/solid/play.svg` | `2450714e90ceba7026b56f3a926a73b13772210cb9b4ec50b7f3baeacaa439c9` |
| `plus` | `svgs/solid/plus.svg` | `8c1c05a38a072f42156542c6f3c6f91f0188e7bf27990f81ff42f42e0719c7e5` |
| `right-left` | `svgs/solid/right-left.svg` | `25de5b436b6bb0be2334f28950f7a31d44ae1322688d42d5d01473a198bfc994` |
| `rotate-left` | `svgs/solid/rotate-left.svg` | `272514051c88e8ff5bab6cad40915a306966cfe07a822a06c308478448c31fcb` |
| `rotate-right` | `svgs/solid/rotate-right.svg` | `4d323caa7b0621d7d9096e2b994f5b93ae29a377635fca0742630e046401bc50` |
| `sort` | `svgs/solid/sort.svg` | `7c86a4350239672998f1e48a1da32ec9efbafcaa6eb2054fb907166a0ca7bcb6` |
| `square-minus` | `svgs/solid/square-minus.svg` | `3f381b8e59fcbde82a5534d5da9ff9a99b3e8dd4aba0b46f203ab8306e2856c5` |
| `square-plus` | `svgs/solid/square-plus.svg` | `21d4c6a99a2c20b40a196bb365637822cb8b2f3ddc0bd8482ef340bab2d811ac` |
| `stopwatch` | `svgs/solid/stopwatch.svg` | `424fb86bc01883873b96a0d0ceb07d7419b7015923ccc8851360437942964a1a` |
| `sun` | `svgs/solid/sun.svg` | `46cd7adf3ea370040ae7b0599eee42efccb0ab86f6d0d876c7a63985f7e32fcc` |
| `table` | `svgs/solid/table.svg` | `aa27143fe8cc224c46e087c482f053d3f9374ee7b2afe38d5e439408e154432b` |
| `table-columns` | `svgs/solid/table-columns.svg` | `d05ef82e61e258e50bad02e934401a64758462b176934e6166bdf9e245d722ce` |
| `table-list` | `svgs/solid/table-list.svg` | `212e075f51f82d0d0e9defbc47bb24837e33da39b6ad305bc56fca258b73fd93` |
| `tag` | `svgs/solid/tag.svg` | `99218918acc10f42982237a2d639801bc058834b6441a03f691f5002706099dd` |
| `thumbtack` | `svgs/solid/thumbtack.svg` | `088d40be7f75784a596ad63d78ca5f1d3ae5ea1e866b533320389599de37a7ba` |
| `tower-broadcast` | `svgs/solid/tower-broadcast.svg` | `9109ebfdf8297ea322e5a11cd3fcb79940b29391a2ff7aab034a72c9ef298be1` |
| `trash-can` | `svgs/solid/trash-can.svg` | `7c444ba60f651ff33afaf6fad8d9b995cf3f921f8c67d99ca6033ae1711d02c6` |
| `triangle-exclamation` | `svgs/solid/triangle-exclamation.svg` | `277b0431b4288040ea7e2ec6a39da21f6136c058c64f31c9e2f9e909b96da82c` |
| `xmark` | `svgs/solid/xmark.svg` | `591fea2ae19d968cac870da11a403068f083a84bb909ee248e11353ed319ec8d` |
<!-- END ICONS -->
