# Website and intro assets

The public website is built from the static `site/` directory plus rendered
Markdown from `docs/` via `devtools/sitegen`. Its timed HTML introduction
also supplies the animated images in both READMEs, so changes to the intro must
update the GIFs in the same change.

## Entrypoints and flow

- `site/index.html` and `site/index.zh.html`: English and Chinese homepages.
- `site/getting-started.html` and `site/getting-started.zh.html`: quickstart pages.
- `site/docs.html` and `site/docs.zh.html`: documentation hubs.
- `site/models.html` and `site/models.zh.html`: supported AI models and providers pages.
- `site/vs-claude-code.html` and `site/vs-claude-code.zh.html`: benchmark and feature comparison pages.
- `site/style.css`: shared website styles, including the intro frame, comparison tables, FAQ, blog cards, and rendered docs prose.
- `site/intro.html`: one self-contained HTML animation with nine timed scenes.
- `devtools/sitegen/`: pure-Go static generator (`goldmark`) that builds `_site/` with rendered `docs/**/*.html`, bilingual blog hubs (`blog.html`, `blog.zh.html`), `sitemap.xml` (with per-file Git `lastmod`), RSS feeds (`feed.xml`, `feed.zh.xml`), `llms.txt`, and `llms-full.txt`.
- `assets/san-intro.gif` and `assets/san-intro-dark.gif`: light and dark README exports.
- `devtools/site/export-intro.mjs`: Chrome capture and FFmpeg GIF export.

The website uses the paper-colored intro by default. `?variant=readme` uses a
plain GitHub-colored canvas and follows the browser's preferred color scheme.
`?theme=light` or `?theme=dark` overrides that preference. Both READMEs use a
`picture` element to select the appropriate GIF and link to the README variant
of the HTML intro.

There are no Go package dependencies in this asset pipeline. The site uses the
same teal for branding and a deeper teal for small text. Comic typography,
stickers and foreground motion remain; the intro has no background dot pattern
or grain. Community access uses text and links rather than QR images.

## Local preview

```bash
make build-site
python3 -m http.server 8000 --bind 127.0.0.1 --directory _site
```

Or run `make serve-site` to build and serve on `http://localhost:8080`. Open
`http://127.0.0.1:8000/` or `index.zh.html`. On the intro, click to pause,
use the Pause/Replay buttons, or press Space to pause and R to restart. Append
`?t=33` to freeze a scene for a screenshot; frozen mode disables CSS animation
and transitions so frame capture is deterministic.

## Regenerate the README GIFs

Install Node.js 24+, Google Chrome and FFmpeg, then run from the repository root:

```bash
node devtools/site/export-intro.mjs
```

On macOS the tool uses the normal Google Chrome application path. On other
systems it uses `google-chrome`. Override that path when needed:

```bash
SAN_CHROME=/path/to/chromium node devtools/site/export-intro.mjs
```

The exporter starts a temporary localhost server, waits for the comic font,
then uses `window.sanIntro.duration` and `window.sanIntro.seek(seconds)` to
capture the same 1280×720 timeline at 12 fps for both themes. It generates both
GIFs before replacing the checked-in assets and removes temporary frames.

## Validation and pitfalls

After changes, inspect the opening, a feature scene, session groups and the
closing scene for both variants and both README themes. Check pause/replay,
homepage demo tabs, and narrow-screen layout. Confirm the READMEs and homepages
have no QR image references, and run `git diff --check`.

Google Fonts requires network access for capture. The exporter fails if the
comic display font does not load; fix connectivity before regenerating instead
of checking in a fallback-font animation. Keep screenshot times on the HTML
timeline: elapsed browser time is affected by playback and scene pacing.

`.github/workflows/pages.yml` builds `_site/` with `go run ./devtools/sitegen`
and deploys it to GitHub Pages when changes in `site/`, `docs/`, or
`devtools/sitegen/` reach `main`. Local preview and GIF generation do not
publish the website.
