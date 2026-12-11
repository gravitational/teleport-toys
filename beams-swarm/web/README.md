# Swarms dashboard

The observer presents swarms, experiments and Beams in Teleport's cluster resource
layout. It imports actual Teleport components and uses the Go JSON/SSE API.
Writes from the dashboard are `POST /api/experiments` (create a file),
`POST /api/runs` (launch a swarm via `swarm run --no-dashboard`) and
`POST /api/runs/{id}/{hold|resume|stop}` (the same control commands as the CLI).
See [Running the supervisor on a controller Beam](../docs/USAGE.md#running-the-supervisor-on-a-controller-beam) for who may write.

## Component provenance

Teleport currently mixes its published Chakra-based design system with legacy
styled-components UI. The observer uses the same theme bridge: `TELEPORT_THEME`
supplies CSS tokens, while `resolveTheme` supplies the legacy theme. Both light
and dark modes use those tokens and the bundled Ubuntu font.

| Surface | Reused source |
| --- | --- |
| Tables, sorting, pagination, inputs, buttons, typography, icons, tooltips, cards, alerts, dialogs | Official `@gravitational/design-system` release **v0.2.0**, also used by Teleport's Beams table |
| Main layout and 84px product rail | Public `teleport/Main/MainContainer.tsx` |
| Direct Swarms, Experiments and Beams navigation | Public `teleport/Navigation/Section.tsx` category button |
| Navigation background and researcher inspector | Public `teleport/Navigation/Navigation.tsx`, `components/SlidingSidePanel`, and the resource status panel's 450px width and margin transition |
| Header and page layout | Public `teleport/TopBar/TopBar.tsx` and `components/Layout/Layout.tsx` |
| Resource search and underlined tabs | Public `components/ServersideSearchPanel/SearchInput.tsx` and `shared/components/UnifiedResources/ResourceTab.tsx` style primitives |
| Status badges and metadata tags | Public `design/Status` and `design/Tag` |
| Segmented choices in Create experiment | Public `design/SlideTabs` |
| Switches and the controller badge popover | Design system `ComposedToggle` and `ComposedPopover` |
| Avatar, user-menu trigger and dropdown | Public `components/UserMenuNav/UserMenuNav.tsx` presentation primitives and `components/Dropdown/Dropdown.tsx` |
| Loading skeletons and shimmer animation | Public `UnifiedResources/shared/LoadingSkeleton.tsx`, `ListView/LoadingListItem.tsx` and `design/ShimmerBox` |
| Beams logos and category icon | Public `design/assets/images/beams-*.svg` and `design/Icon/Icons/Beams.tsx` |
| Fonts | Design system `ubuntu.css` and `@fontsource/ubuntu`, bundled in the Go binary |

Public source is pinned to
[`1283425b60ec5f60d509ba4c791183d452923ff7`](https://github.com/gravitational/teleport/tree/1283425b60ec5f60d509ba4c791183d452923ff7).
`vendor/teleport/manifest.json` records every file's upstream path, selection, and
SHA-256. Most files are copied whole. Shell containers are extracted with their
original styles; imports and exports make them usable outside the full Teleport
application. One optional `isExpanded` type accommodates Teleport's own call
pattern without changing the rendered styles. The local `design` barrel exports
only the primitives needed by those components.

Only public Teleport source is used; no Teleport Enterprise code or services are
included in this project.
This observer is a standalone CLI dashboard; it does not install a new route in
the Teleport server. Its domain-specific content connects the shared components
to Beam Swarm experiments, researchers, local workers, and saved evidence.

The 84px rail links directly to each workspace, without a permanently expanded
secondary sidebar. Pages use the cluster resource page's 24px desktop gutters,
56px header, 48px search field, and underlined tabs. Buttons, the search field,
tags and status badges use square 4px corners, matching the Beams screens. Swarm telemetry is a
compact definition list. Researcher tables use the available width and the main
page's vertical scroll instead of a capped nested scroll area. Selecting a Beam
opens the native right-hand panel and reserves 450px on large screens; on smaller
screens it overlays the workspace while leaving the rail accessible. Closing it
restores the full table width and keyboard focus. Selection deep links and
expanded worker results survive live snapshots, tab switches, and closing and
reopening the same inspector.

## Development

Use Node 24 and npm. From this directory:

```sh
npm ci
npm run verify-upstream
npm run build
```

The installation generates the design system's custom token and recipe typings.
The build writes deterministic production assets and a source archive to
`../internal/swarm/dashboard/`. Commit generated assets with source changes so
`go build ./cmd/swarm` continues to work without Node. No CDN is used at runtime.

For hot reload, start `swarm dashboard` on port 7777, then `npm run dev`. Vite
proxies only the observer API to that local server. Browser regressions start the
Vite dev server and answer `/api` from the fixtures in `tests/fixtures.ts`:

```sh
npm exec -- playwright install --with-deps chromium
npm test
```

The fixtures never start a Beam or invoke a model. Coverage includes the Swarms
home (Active and History), creating an experiment, creating and launching in one
step, launching and controlling a swarm, the launch audit trail, the controller
badge, the Beams list, Help, Add New, historical, original and `/runs` deep
links, live-update state retention, local
viewed state, keyboard selection, disconnects, partial usage, full-window board
filtering, evidence text rendering, theme switching, mobile navigation, full-width
resource layout, and pending-data skeletons.
`PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH` optionally selects an existing Chromium
binary for local testing.

To update public vendored components, check out the desired upstream revision,
update `revision` in `scripts/vendor-teleport.mjs`, then run:

```sh
node scripts/vendor-teleport.mjs /path/to/teleport
npm run verify-upstream
npm run build
npm test
```

Review the manifest and component changes together. Vendoring never requires an
Enterprise checkout.

## License notices and source access

Public Teleport source retains its original copyright and license headers;
`vendor/teleport/LICENSE` contains the upstream AGPLv3 license. Individual icon
files retain their upstream MIT notices. The published design system is Apache
2.0. Vite generates `THIRD_PARTY_NOTICES.txt` for bundled dependencies; the build
appends the Ubuntu Font License and Teleport's AGPLv3 license, and the user menu's
**About Swarms** dialog exposes that file. The dashboard, like the rest of Swarms,
is AGPL-3.0.

The **About** dialog exposes **Dashboard source** at `/ui-source.tar.gz`. It
contains this UI's source, vendored public components, manifest, tests, lockfile,
build scripts, dependency notices, and instructions. The archive is embedded with the application.
After extraction, `npm ci` installs the pinned dependencies. To build from an
extracted archive, place the directory at `web/` next to an
`internal/swarm/dashboard/` output directory or adjust Vite's output path.
