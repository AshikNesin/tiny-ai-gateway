# 0036. A top bar with two pages; everything else under Settings

- Status: Accepted
- Date: 2026-12-13
- Learn: [14 The admin UI](../../learn/14-the-admin-ui.md), section
  "Finding your way: the top bar and Settings"

## Context

The admin page used the groot shell's left sidebar (ADR-0024) with nine
rows: Overview, Keys, Connect, Playground, Requests, Providers, Models,
Routes, Status, plus Settings in the account menu. Day to day the owner
watches two of them, Overview and Requests; the rest are set up once and
then rarely opened. Nine equal rows hid that difference and took a column
of width from the Requests table.

## Decision

The shell's sidebar is replaced by a top bar (`web/src/components/TopNav.tsx`,
passed as `<Layout header={…}>`, which the vendored shell supports, so
`web/vendor/groot/` is not edited). It shows **Overview** and **Requests**,
and on the right search (⌘K), a Settings gear and the account menu.

Every other page moves under **Settings** at `/settings/<id>`, drawn by
`SettingsShell` (`web/src/pages/settings/SettingsShell.tsx`): a grouped menu
(Access: Keys, Connect, Playground; Routing: Providers, Models, Routes;
Gateway: Status, Limits, Backup; Personal: Appearance) beside the page. The
page lists live in one place, `MAIN` and `SETTINGS` in `web/src/App.tsx`;
both feed the routes and ⌘K. The old paths (`/keys`, `/routes`, ...)
redirect to the new ones and keep the query string.

## Alternatives considered

- **Keep the sidebar, with fewer rows.** Still spends a column on two
  links.
- **Groot's full-page `Settings` component** (its own top bar with "Back
  to ..." and a search box). Each section gets a title from the shell, but
  our pages already render their own `PageLayout` title and action buttons
  (Create key, Add provider), so they would have shown two titles or lost
  their buttons; and the app's top bar would disappear inside Settings.
- **Put every page in the top bar.** Eleven items do not fit on a phone.

## Consequences

- Requests and Overview get the full width.
- Keys, Providers and the rest are two clicks away instead of one; ⌘K and
  ⌘, keep them one keystroke away.
- The app's navigation no longer matches release-hub's sidebar exactly;
  the components and styles still come from groot.
- The Playground sits under Settings although it is a tool, not a setting,
  because the owner asked for only two pages in the top bar.

## Revisit when

A third page becomes something the owner opens daily, or the settings menu
grows past what fits on one screen.
