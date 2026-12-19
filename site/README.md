# Brewlet website

The static landing page preserves main's Brewlet brand/story structure while
replacing Java-specific claims and unsupported release commands with the current
contracts. A single light theme, keyboard-accessible language examples, copy controls
and responsive navigation require no npm runtime package, remote font or CDN.

The video section includes the Devoxx Belgium 2026 recording and slides, plus
Alex Soto's Brewlet video, with locally hosted thumbnails, and links to
Abdellfetah Sghiouar's article on running Brewlet on GKE.

MkDocs Material supplies the searchable documentation at `/docs/`, including
Mermaid diagrams rendered by the locally bundled Mermaid JavaScript. Python
dependencies are pinned in `site/requirements.txt`; the renderer is pinned in
`site/notices/package-lock.json`. The configured production
`site_url` also generates canonical page URLs and the documentation sitemap at
`https://brewlet.sh/docs/sitemap.xml`, which can be submitted to Google Search
Console after deployment. The comparison
draft is rendered without modifying its source; repository-file links become
branch-specific GitHub source links through the documented hook.

Diagrams use an inline Mermaid SVG viewer with locally bundled `svg-pan-zoom`.
Drag to pan, use the zoom buttons, or choose Fit to restore the full diagram.
Focus the diagram to pan with arrow keys, zoom with `+` / `-`, and fit with `0`.
Page scrolling remains available over the viewer; the mouse wheel does not zoom.
The toolbar also links to the original SVG in a new tab.
`docs/javascripts/brewlet-mermaid.js` renders the SVGs without a remote service;
both browser libraries are pinned in `site/notices/package-lock.json`.

Documentation navigation state lives in `docs/javascripts/brewlet-nav.js`.
`site/overrides/main.html` loads it synchronously after the navigation markup,
before Material initializes, to preserve expanded sections between pages.
`docs/javascripts/brewlet-source.js` loads before Material's bundle and expires
its session-cached GitHub release, star and fork counts after an hour, so a
restored tab shows a new release instead of the one cached when it was opened.

The landing page includes responsive desktop/mobile SVG architecture diagrams,
in main's schematic style but with the current runtime-infrastructure contract.
They distinguish CRI application pulls, operator reconciliation of node workers,
fenced runtime provisioning and the shim's local validation/lease/composition.
`assets/images/architecture.excalidraw` is the editable desktop topology source;
the mobile SVG rearranges the same flow for narrow screens. Both SVGs have
accessible descriptions and use the site's light color scheme.

## Release notes

The standalone `/release-notes/` page links each published version to GitHub
and renders `release-notes/X.Y.Z.md` when available. The Pages build supplies
`BREWLET_RELEASE_TAGS`, the path to a file of published GitHub tags (one per
line, newest first). Offline previews use the historical release list and
newer local stable tags, which may include unpublished builds.

## Documentation versions

`/docs/` serves the documentation of the latest release, built from its tag,
while `/docs/main/` serves the current `main` branch. Every page header has a
version menu ("Latest release (vX.Y.Z)" / "Development (main)") that opens the
same page in the other version, or that version's home page when the page does
not exist there. Pages under `/docs/main/` also carry a banner pointing readers
back to the released documentation. The menu is static HTML injected at build
time and verified by the link check, so it needs no runtime version index.

The Pages workflow resolves the release from GitHub's latest-release API and
passes it as `BREWLET_DOCS_RELEASE`; site deployment also reruns after each
successful Release workflow. Locally, `build.py` uses the newest stable
`vX.Y.Z` tag unless `--release-ref` or `BREWLET_DOCS_RELEASE` selects another,
so fetch tags first (`git fetch --tags`).

## Build and preview

```sh
python3 -m venv site/.venv
site/.venv/bin/python -m pip install -r site/requirements.txt
npm ci --ignore-scripts --prefix site/notices
make site-build SITE_PYTHON=site/.venv/bin/python
python3 -m http.server 8080 --bind 127.0.0.1 --directory site/_site
```

Open `http://127.0.0.1:8080`. The output follows main's Pages layout:
`site/_site/index.html`, static assets, license/notices and `site/_site/docs/`.
All internal navigation works under a subdirectory as well as at a domain root.

```sh
make site-contract-check
```

The build runs MkDocs in strict mode, generates third-party notices from
installed dependency license texts, removes unused non-English search
extensions as main does, and verifies every built local link/fragment.
Contract checks cover the build tooling (source-link hook, link parser,
tutorial observer), interactive launch examples and notices, not the wording
of other site content.

## Printable cheat sheet

The landing page links to the online cheat sheet and a one-page, A3 landscape
infographic PDF. The editable source is `docs/assets/cheat-sheet/print.html`.
It is self-contained, uses the site's coffee/cream/blue palette, and has no
remote fonts or rendering dependencies. Edit the source and regenerate the
checked-in PDF and PNG preview with a local Chromium or Google Chrome:

```sh
make cheat-sheet-pdf SITE_PYTHON=site/.venv/bin/python
```

Pillow is already included in the site requirements. If the browser is not
discovered automatically, run the renderer with an explicit executable:

```sh
site/.venv/bin/python site/scripts/cheat_sheet.py --browser /path/to/chromium
```

Review the PDF at full size after editing; it must remain one page with no
clipped code. The regular site build copies the checked-in assets into
`docs/assets/cheat-sheet/` without requiring a browser or regenerating the PDF.
The source HTML is also published there for direct printing.

## Social previews

The site build renders a shared 1200 x 630 PNG at
`/assets/images/social-card.png` using `scripts/social_card.py`, Pillow's bundled
font and the site's coffee/cream/blue palette. No font downloads or external
rendering service are needed. The generated notices include Pillow's licenses
and attribution for the bundled CC0 Aileron font.

The landing page and documentation supply Open Graph and Twitter large-image
metadata with absolute production URLs. Documentation previews use each page's
title and its front-matter `description` when provided, otherwise the site
description. Edit the renderer to update the shared artwork; `make site-build`
regenerates it with the rest of the site.

## Deployment

`.github/workflows/site-pages.yml` is the read-only build used by Pages deployment
and manual preview runs on `main`, not routine CI. It checks the exact source SHA,
builds the site through `.github/actions/site-build` and uploads
`brewlet-website-preview`.

Pull requests call `.github/workflows/site-pr-pages.yml` when website files
change. It checks out only the pull request head and uses the same shared build
action; it never deploys.

`.github/workflows/site-deploy.yml` publishes to the existing `brewlet.sh`
GitHub Pages site after relevant changes reach `main`, or through manual
dispatch on `main`. It reuses the same checked build and deploys its artifact
without rebuilding. Only the deployment job has Pages and OIDC write
permissions, and it uses the `github-pages` environment. Runs on other branches
or forks cannot deploy.

The repository must keep Pages configured to use GitHub Actions and retain its
existing custom-domain configuration; this workflow does not change the domain
or create a CNAME file. No old-release installer or release smoke test is
presented as a working release workflow.
