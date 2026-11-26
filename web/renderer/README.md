# Laravel for Go exception renderer

The HTML in `page.html` is ported from Laravel Classic's `show.blade.php` and
components under `src/Illuminate/Foundation/resources/exceptions/renderer` in
[laravel/framework at 01ac36d](https://github.com/laravel/framework/tree/01ac36d93ae87e0f95b860bdba62675841a40228/src/Illuminate/Foundation/resources/exceptions/renderer).
The upstream MIT notice is in `LICENSE.md`.

`dist/styles.css` is the unmodified compiled stylesheet from that revision.
It retains Tailwind's MIT notice. It also includes styles from Tippy and
tw-animate-css; their notices are in `THIRD-PARTY-LICENSES.txt`.
To regenerate the upstream asset, check out that pinned revision and run
`npm ci && npm run build` in its renderer directory, then copy `dist/styles.css`.
Laravel's small adaptations, and the styles of the built-in status page, are in
`page.css` and need no build.
If adding utility classes, ensure they exist in the compiled stylesheet or
rebuild it with the new markup included in Tailwind's source scan.

Go embeds both stylesheets, the HTML template, and the highlighting script
with `//go:embed` in `../debug.go`. Go builds and applications do not need
Node or an asset server. There are no external fonts, scripts, or stylesheets.

To rebuild `dist/scripts.js`, run `npm ci && npm run build` here. The bundle
contains only Shiki's Go grammar, GitHub light/dark themes, and JavaScript
regex engine: no WebAssembly download or dynamically fetched modules. Keep
`package-lock.json` and the compiled script together when updating it.
`HIGHLIGHT-LICENSES.txt` records its dependencies' notices and is included in
the script's banner; update it when changing bundled dependencies.

Adaptations:

- The caller's or panic's location replaces the stack-frame inspector, and a
  panic's stack is shown as text in a collapsed panel.
- Go source is syntax-highlighted by Shiki, preserving the numbered lines
  and failing-line background. If scripts are blocked or highlighting fails,
  server-rendered source remains readable.
- Native `<details>` replaces Alpine's source disclosure.
- Values wrap rather than truncate, avoiding a JavaScript tooltip dependency.
- No database queries, PHP runtime metadata, or clipboard controls.
- Cookie and authorization headers are omitted.
- Production status pages and JSON error responses retain their existing behavior.
