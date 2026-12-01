# Web libraries served by the gallery

The gallery loads nothing from other sites: it works without internet, and no outside code
runs in a signed-in page. `ui_test.go` holds that.

| File | From | Checked when added (2026-12-01) |
|---|---|---|
| `vue-3.5.44.global.prod.js` | npm `vue@3.5.44`, `dist/` | tarball matches npm's published sha512 |
| `lucide-1.66.0.min.js` | npm `lucide@1.66.0`, `dist/umd/` | tarball matches npm's published sha512 |
| `tailwind-3.4.17.js` | https://cdn.tailwindcss.com/3.4.17 | no published checksum; two downloads identical |

Licences are beside the files. To update one, add the new file under its version in the
name, change `../index.html` and `SHA256SUMS`, and look at every page, without internet.
