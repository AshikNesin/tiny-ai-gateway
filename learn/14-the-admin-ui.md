# 14. The admin UI

*Built: 2026-12-07. ADR: [0024](../docs/adr/0024-react-admin-ui.md), which
replaced [0017](../docs/adr/0017-vanilla-admin-page.md).*

## The problem

The gateway is one Go binary. Its admin page has to be inside that binary,
work from a fresh install with no internet, never leak a key, and stay
correct while the data under it changes every second (new requests, someone
else editing the config).

The first page was one HTML file of plain JavaScript. It worked, but every
screen was hand-written code that created table rows one by one, and after
700 lines a change in one tab could break another. The owner's other tool,
release-hub, already had a UI built from shared components. This chapter
explains how that kind of UI is built and how the gateway serves it.

## The idea

### A single-page app

A classic website asks the server for a new HTML page on every click. A
**single-page app** (SPA) loads one HTML page once, plus a JavaScript program.
After that, a click changes the address bar and redraws part of the page
without asking the server for HTML again. The program asks the server only
for data (JSON).

The address bar still matters: `/keys` should show the Keys page after a
reload, and a link to `/settings/limits` should work. So the program reads
the address and picks the page itself. This is **client-side routing**;
here, React Router does it (`web/src/App.tsx`, the `PAGES` list).

That puts one rule on the server: for any path it does not know, answer with
the same `index.html`. If the server answered 404 for `/keys`, a reload on
the Keys page would break. Only two kinds of path are different:

- real files (`/favicon.svg`, `/assets/index-Cb9lVfLf.js`): sent as they are;
- a missing file under `/assets/`: a real 404. A browser tab still running an
  old build may ask for a file the new build no longer has; sending it HTML
  instead of JavaScript would fail in a confusing way.

### Components

React builds a page from **components**: functions that take values and
return what to show. `TableCard` is a component that takes columns and rows
and shows a table, or a loading skeleton, or "No keys yet", or an error with
a Retry button. Every list page uses it, so all of them behave the same.
When the values change, React works out what changed on screen and updates
only that.

React also escapes everything it shows. A key named `<script>alert(1)</script>`
appears as that text, never as code. The old page had to remember to use
`textContent` everywhere; here it is the default.

### Finding your way: the top bar and Settings

A page you open every day should be one click away; a page you set once can
sit one level down. So the admin page has two levels:

- **The top bar** (`web/src/components/TopNav.tsx`) holds the pages:
  **Overview**, **Requests**, **Providers**, **Models**, **Routes**,
  **Keys**, **Connect** and **Status** (`MAIN` in `web/src/App.tsx`). On the
  right are search (⌘K), the Settings gear and the account menu (log out).
- **Settings** (`/settings/...`) holds what you set once and then leave
  alone: Limits and defaults, Tailnet, Backup and Appearance (`SETTINGS`).
  `SettingsShell` (`web/src/pages/settings/SettingsShell.tsx`) draws a
  grouped menu on the left and the chosen page beside it; on a phone the
  menu becomes one row you scroll sideways.

This works through **nested routes**: a route can have child routes, and
the parent draws its frame once with an `<Outlet/>` where the child goes.
`/settings` is the parent (the menu), `/settings/tailnet` a child (the
Tailnet page). Moving between settings pages swaps only the child; the menu
stays.

Pages that moved keep their old addresses: `/settings/keys` answers with a
redirect to `/keys` (`Moved` in `App.tsx`), keeping any `?add=1`, so old
bookmarks still work; `/playground`, a page that was removed (ADR-0047),
lands on Requests. Every page is also a ⌘K command, and ⌘, opens Settings.

### Settings > Tailnet

**The problem.** The tailnet node (chapter 12) has state that changes on its
own: it starts, waits for a login, connects. And whether the owner's
machines may call without a key (chapter 06) is a setting that must be easy
to see and change.

**The idea.** The page has two cards. **Node** reads `GET
/backstage/api/tailnet` every 5 seconds (`useTailnet`): the state as a badge,
the login link while it waits for one, and once connected the machine name,
tailnet, addresses and the base URL to copy. **Access** is a form over the
`tailnet` part of the config: join on or off, keyless on or off, allow and
deny lists (one address or CIDR prefix per line), the Tailnet caller's
models (the same picker as a key's) and its limits. Saving sends
`PUT /backstage/api/tailnet` with the config version the page loaded, so a
change made elsewhere meanwhile is refused with 409, not overwritten.

**Worked example.** Tick "Join the tailnet" and save. The gateway turns the
node on (`applyTailnet`), the badge goes to "starting", then "waiting for
login" with a link. Open it, approve the machine, and within 5 seconds the
badge says "connected" and the card shows `tiny-ai-gateway.tail1234.ts.net`.

### Building: from many files to a few

The source is about 30 TypeScript files plus the groot kit and the libraries
under `node_modules`. Browsers could load them one by one, but that is slow
and TypeScript needs translating first. A **bundler** (Vite) reads the
source from `main.tsx`, follows every import, and writes a few files to
`web/dist`:

```
dist/index.html                      0.7 kB
dist/assets/index-Bnbcf3O2.css     110   kB
dist/assets/react-vendor-CQ8dZCih.js 258 kB
dist/assets/index-Cb9lVfLf.js      686   kB
```

The odd part of each name is a **content hash**: a short fingerprint of the
file's bytes. Change one character of the source and the name changes. That
allows a simple caching rule: anything under `assets/` can be cached forever
(`Cache-Control: immutable`), because a new version always has a new name.
`index.html` is never cached (`no-cache`), and it names the current files.

### Embedding the build in the binary

Go's `//go:embed` copies files into the binary at compile time. `web/embed.go`
embeds `web/dist`. Two details:

- `go:embed` fails to compile if the folder has no files. `web/dist/.gitkeep`
  is committed, so `go build` works before the UI is built. That binary then
  shows "The admin page is not built into this binary" (`uiNotBuilt` in
  `spa.go`).
- So the order of a build matters: `make build` runs `make web` (pnpm builds
  `web/dist`) and then `make go`. The Dockerfile does the same in two stages.

### Living under a path prefix

The gateway serves the LLM API and the admin page on one port
([ADR-0026](../docs/adr/0026-one-port-admin-under-prefix.md)). The page and
its API live under one **path prefix**, `/backstage/`, so the two never collide
and a reverse proxy can block the whole admin side with one rule.

A prefix has to be known in three places, because three different programs
build URLs:

- **The Go server.** `Server.Handler` in `internal/gateway/server.go` sends
  `/backstage/...` to `http.StripPrefix("/backstage", s.adminHandler())`.
  `StripPrefix` cuts `/backstage` off the path before the inner handler sees
  it, so the admin code is written as if it were at the root (`/api/keys`,
  `/assets/...`) and does not repeat the prefix anywhere.
- **The build.** `index.html` names its script and style files. Vite's
  `base: "/backstage/"` (`web/vite.config.ts`) writes them as
  `/backstage/assets/index-....js`. Without it the browser would ask for
  `/assets/...`, which the main route table treats as the passthrough to a
  provider named `assets`.
- **The browser's router.** React Router is told `basename="/backstage"`
  (`web/src/App.tsx`). In the address bar the Keys page is
  `/backstage/settings/keys`; inside the app it is `/settings/keys`, so links
  and routes do not repeat the prefix.

The API calls add the prefix in one place, the `ADMIN` constant in
`web/src/lib/api.ts`.

### Talking to the API, and keeping it fresh

The pages read data through **React Query** (TanStack Query). You give it a
**query key** (`["keys"]`) and a function that fetches. It then:

- caches the answer under that key, so two components asking for the keys
  share one request;
- refetches on a timer where asked (`refetchInterval: 5000` on Overview,
  Requests and Status), and only while the browser tab is visible;
- refetches after a change: a save calls `invalidateQueries(["config"])`,
  which marks that answer stale and fetches it again.

The changes go through the shell's `useAction`: ask for confirmation if
needed, run, show a success or error toast, invalidate the keys it touched.
Configuration dialogs (`ConfigDialog`) keep a refusal inside the dialog
instead, so nothing typed is lost when the gateway answers 409 ("changed by
someone else") or 422 ("a model on an unknown provider").

### Connecting an app

A gateway nobody points at does nothing. Every client needs the same three
facts: the **base URL** (the address its API calls start with), a key, and
a model name. What differs is *where* each one wants them. Claude Code reads
environment variables from `~/.claude/settings.json`; Pi reads a
`models.json`; OpenCode reads an `opencode.json`; an editor extension has a
settings form. The facts are the same; only the shape of the file changes.

So the Connect page (`web/src/pages/Connect.tsx`, ADR-0029) treats each
agent as a small **template**: a function that takes `{base, key, model}`
and returns numbered steps, some with text to paste. They live in
`web/src/lib/agents.ts`, one object per agent. The picker
(`web/src/components/ConnectAgents.tsx`) only draws them.

Where do the three facts come from?

- **Base URL**: `location.origin`. The page is served by the gateway itself
  (ADR-0026), so whatever address the browser used is one apps can use too,
  also behind a reverse proxy. OpenAI-style clients add `/v1`; Anthropic
  SDKs add `/v1/messages` themselves, so they get the origin alone.
- **Key**: the gateway keeps only a hash of each key (chapter 06), so it
  cannot put a real key into a snippet later. Right after creating a key,
  the "Key created" dialog has the secret and fills it in. The Connect page
  does not ask for one: its snippets say `<your-gateway-key>`, and you
  swap in your own key where you paste them (ADR-0030). One less field
  to fill, and no secret typed into the page at all.
- **Model**: the first that exists of: a route, a configured model, a
  model apps sent in the last 30 days (`used_models` in
  `/api/config/all`), a model the pricing catalog knows for an enabled
  provider (`provider_models`). So even a fresh install with nothing but
  `ZAI_API_KEY` set shows a real `provider/model` name, not `<model>`. The
  box suggests all of them and still takes anything you type.

Each agent's tile shows its own logo, drawn inline as SVG
(`web/src/components/agent-logos.tsx`). Inline means nothing is fetched
from the agents' sites, so the page works offline and the
Content-Security-Policy below needs no change.

### Picking a model

**The problem.** A model in the configuration needs the provider's exact
name for it: `gpt-4.1-mini`, `claude-haiku-4-5-20251001`. Typing that from
memory, or copying it from the provider's docs, is slow and easy to get
wrong, and the mistake only shows up as an error on the first request.

**The idea.** Every provider can already tell you its models. Each wire
format has a *model list endpoint*: a GET that returns the ids the key may
call.

| Format | Request | Answer |
|---|---|---|
| OpenAI-compatible | `GET {base}/models` | `{"data":[{"id":"gpt-4.1"}]}` |
| Anthropic | `GET {base}/v1/models?limit=1000` | `{"data":[{"id":"claude-..."}]}` |
| Gemini | `GET {base}/v1beta/models` | `{"models":[{"name":"models/gemini-..."}]}` |

The gateway holds the key, so it asks on the page's behalf:
`GET /backstage/api/config/providers/{name}/models`. Each id comes back with
its models.dev price when the catalog knows it. If the provider cannot be
asked (a wrong key, a server without the endpoint) the answer is
models.dev's list for that provider instead, with the reason in `error`,
so the page still has something to offer and says why it is not live.

**Worked example.** A provider `openai` with a revoked key:

```json
{"source":"catalog",
 "error":"openai answered 401: Incorrect API key provided: ...",
 "models":[{"id":"gpt-4.1","price":{"input_per_mtok":2,"output_per_mtok":8,...}}, ...]}
```

The "Add models" dialog shows that list with a search box and a checkbox
per model. Tick three, press "Add 3 models", and three models are saved,
each under its own name. Prices stay empty on purpose: an empty price
means "use models.dev" at request time (chapter 09), which stays current
when the catalog refreshes. A copy would not.

**In this codebase.** `internal/llm/models.go` (`ListModels`,
`parseModelList`), `adminProviderModels` in
`internal/gateway/adminconfig.go`, `web/src/components/ModelPicker.tsx`,
and `web/src/components/ModelDialog.tsx`. Decision: ADR-0039.

### Checking a provider's key

**The problem.** A wrong key looks exactly like a right one until a
request fails, and that request usually comes from an app, not from the
form where the key was typed.

**The idea.** Asking for the model list needs the key and costs nothing.
So the same request that fills "Add models" doubles as the key check: a
list means the key works, an error is the provider's own reason. The
Providers table shows it in the **Key** column ("✓ 87 models" or
"401: Incorrect API key provided: [the key]"), and adding a provider goes
straight to "Pick models for <provider>", where you see the result before
you leave. The gateway replaces the key with `[the key]` in these
messages, because some providers echo it back.

**Worked example.** Add OpenAI with a typo in the key. Save. The next
dialog says "Could not ask openai: openai answered 401: Incorrect API key
provided: [the key]" above models.dev's list. Skip, fix the key with
Edit, and the Key column re-checks on its own: "✓ 112 models".

**In this codebase.** `KeyCheck` and the `picking` state in
`web/src/pages/Providers.tsx`; `ModelDialog` in
`web/src/components/ModelDialog.tsx`; the redaction in
`internal/llm/models.go`. The searchable checklist both pickers use
is `web/src/components/Picker.tsx`. Decision: ADR-0040.

### The admin token in the browser

The admin API wants `Authorization: Bearer <token>` when
`TINY_AIGW_ADMIN_TOKEN` is set, and nothing from a browser on the same
machine when it is not. The UI does not know which, so it asks:
`GET /backstage/api/keys` with the token it remembers (or none). 200 means signed in;
401 means show the sign-in page. A remote browser with no token configured
gets 403 and a sentence saying to set one. The token lives in the browser's
`localStorage`; "Log out" deletes it.

### A strict Content-Security-Policy

The server sends `Content-Security-Policy: default-src 'self'; script-src
'self' https://rocket.ashiknesin.com; ...` with the UI. This tells the
browser: run scripts only from files on this server and from the Quickfix
feedback widget's origin (ADR-0058); never run inline `<script>` text or
`eval`. If a bug ever let an attacker's text into the page as HTML, the
browser would still refuse to run it. Inline styles stay allowed because
the components position menus with `style` attributes, which cannot run
code. `frame-ancestors 'none'` stops another site from showing the admin
page inside a frame to trick clicks.

A strict policy finds surprises. Zod (the form validation library) tests
whether `eval` works by calling `new Function("")` inside a `try`. It
catches the failure, but the browser still logs a violation.
`web/src/lib/zod-config.ts` turns that test off, and `main.tsx` imports it
before anything else, because schemas are built while modules load.

### Reading a request

The Requests page is a **log explorer**: a list you narrow down, and rows
you open to read. Its shape follows Cloudflare's AI Gateway logs
(ADR-0031). Five ideas make it work.

- **A time window, chosen on the server.** The time picker sends `since`
  (`15m`, `24h`, `7d`) to `GET /api/requests`, and the key picker sends
  `key`. SQLite does that filtering (`WHERE ts >= ?`), so the browser gets
  only the rows of that window: at most 1,000, newest first.
- **A query language, run in the browser.** The search box reads words
  separated by spaces, and a row must match all of them:

  | You type | It means |
  | --- | --- |
  | `glm` | any text field (model, provider, key, error, id) contains "glm" |
  | `model:glm-5` | that field contains the text |
  | `status:error` | failed or cut short; also `ok`, `4xx`, `429` |
  | `in>30000`, `ms<=500` | a number compared (`>`, `<`, `>=`, `<=`, `=`) |
  | `-provider:zai`, `NOT key:ci` | the opposite |
  | `model:"two words"` | quotes keep a space inside one word |

  `web/src/lib/logQuery.ts` does it in two steps, like any small language:
  `parse` turns the text into a list of **terms** (field, operator,
  value, and whether it is negated), then `matches` checks a row against
  every term. Splitting the two means the text is read once, not once per
  row. Hovering a number in the table offers "greater than" and "less
  than" buttons that add a term for you (`addTerm`), and an empty box
  lists ready-made queries.
- **Filters live in the URL.** `?range=3d&key=wBOGxxw4&q=status:error` is
  the page's state (`useSearchParams`). A link from the Keys page opens it
  already filtered, the back button undoes a filter, and the address can be
  shared. The Share button on a request copies `?id=…`, which opens that
  request full screen.
- **A panel slides in from the right** (ADR-0033). Clicking a row opens
  its detail in a side panel over the list. The panel is **not modal**:
  the list stays usable, so clicking another row shows that one, and `j`
  and `k` step to the older and newer request. Expand widens the panel to
  the whole window. Request and response sit one above the other when the
  panel is narrow and side by side when it is wide: a **container query**
  (`@container`, then `@4xl:grid-cols-2`) asks how wide the *panel* is,
  where a media query (`lg:`) could only ask about the window. The list
  refetches every 5 seconds, but not while a request is open: a new row
  would push the one you are reading down.
- **Bodies as trees.** A stored body is shown by `JsonTree`
  (`web/src/components/JsonView.tsx`): objects and arrays fold, a folded
  one says how many keys it holds, and colours tell strings from numbers.
  It is a **recursive component**: `Node` draws one value, and for an
  object or array it draws a `Node` for each child, one level deeper. The
  filter box **prunes** the tree: it keeps a branch when its key or a
  value inside it contains the text, and drops the rest. A streamed answer
  is not one JSON document but many `data:` lines, so `bodyValue` in
  `conversation.ts` collects them into `{ "streamed_data": [...] }`.

The Conversation tab reads the same bodies differently. A stored body is
what the app sent and what the provider answered, in that provider's
shape: OpenAI `messages`, Anthropic `system` plus content blocks, Gemini
`contents`, or the Responses API `input`. `conversation.ts` turns each into
the same list of turns (role, text, tool calls). For a streamed answer it
replays the `data:` lines and joins the pieces, the same way the app did.
Bodies are stored whole (ADR-0032). One stored before that, cut at
256 KB, is no longer valid JSON; the page says so and Details still shows
the raw text.

### Which app, which machine

The request log has two labels besides the key: **app**, from the
`X-App-Name` header (chapter 09), and **machine**, the tailnet machine of a
keyless call (chapter 06). The Requests page shows them next to the key and
lets you click either to filter (`app:pi`, `machine:laptop`); Overview can
group by `app` and `machine`. Both are plain text columns, filtered on the
server with `?app=` and `?client=` or in the browser with the query language.

### Staying in step with groot-go

The UI's components and shell are not written here: they are groot's,
copied into `web/vendor/groot/`. A copy goes stale. groot fixes a bug, the
copy keeps it; the gateway fixes one, groot never hears of it. Copying the
whole folder again loses any change made here, and copying nothing means
falling behind (the copy was three versions behind when this section was
written).

The idea is a three-way merge, the same thing git does when two branches
meet. Three versions of a file are compared: the base (what groot-go had at
the last sync, recorded in `.groot/boilerplate-sync.json`), ours (the file
here now) and theirs (groot-go's file now). A line changed only in theirs is
taken; a line changed only in ours is kept; a line changed in both is a
conflict, written with `<<<<<<<` markers for a person to settle. groot-go
is the owner's Go twin of groot: it carries the same vendored UI, groot's
packages in Go (`groot/`) and the tool that does this merge (`.groot/`).

A worked example. The last sync recorded groot-go commit `0cda131`. Later,
groot-go changes `ui/src/button.tsx` to fix a focus ring, and nobody here
touched that file. `make groot-sync` finds base = ours, so it takes theirs:
the fix arrives. Had someone here changed the same lines, the file would
come back with markers and be listed in `.groot/needs-review/manifest.json`.
The other direction: fix a bug in `groot/core/spa/spa.go` here, and
`make groot-upstream` opens a pull request on groot-go with just that file.

Two files are the gateway's own on purpose: `shell/src/store/auth.ts`
(the admin token instead of groot's accounts) and
`shell/src/pages/settings/sections.tsx` (no groot default sections). They
are listed under `additional_exclusions`, so sync never touches them. When
groot's shell starts reading something new from the auth store, the
typecheck says so, and the override grows to match: that is how
`isAdmin`, `setup` and `loginWithPasskey` got there (the last two only
refuse, because the gateway never shows groot's sign-in pages).

The Go side uses one groot-go package: `groot/core/spa`, the handler described in
"Embedding the build in the binary", given the gateway's own CSP. The store
keeps its own migrations, because `internal/store` may not import anything
else from this module (ADR-0048), and `groot/` is part of the module.

## A worked example

Reloading the Keys page:

1. The browser asks the gateway for `GET /backstage/keys`.
2. The main route table sends everything under `/backstage/` to the admin table,
   with the prefix cut off: the admin side sees `/keys`. `adminAuth` sees
   the path is not `/api/`, `/metrics` or `/debug/`, so no token is needed.
   The admin table has no `/keys` row; `/` catches it.
3. `spaHandler` finds no file named `keys`, so it sends `index.html` with
   `no-cache`.
4. The browser loads `/backstage/assets/index-Cb9lVfLf.js` (Vite's
   `base: "/backstage/"` puts the prefix on every asset URL in `index.html`) (cached forever after the
   first time).
5. `App` calls `checkAuth`: `GET /backstage/api/keys` with the stored token. 200.
6. React Router, told `basename="/backstage"`, sees `/keys`. The outer route
   draws the top bar and renders `Keys` in its `<Outlet/>`. `useKeys()`
   asks React Query
   for `["keys"]`. Nothing is cached yet (step 5 used plain `fetch` in the
   auth store, outside React Query), so it fetches `/backstage/api/keys` once more and
   draws the table. While it waits, `TableCard` shows a skeleton.

## In this codebase

- `web/`: the UI. `src/App.tsx` (pages, routes, the shell), `src/pages/`
  (one file per screen), `src/components/TableCard.tsx` and
  `ConfigDialog.tsx` (shared pieces), `src/lib/api.ts` (fetch, query keys,
  hooks, the change calls), `src/lib/types.ts` (the API's JSON).
- `web/vendor/groot/`: the groot UI kit and shell, synced from groot-go
  (`make groot-sync`, `docs/groot/sync.md`). Do not edit it, except the two
  overrides listed in `.groot/boilerplate-sync.json`.
  `shell/src/store/auth.ts` is the admin-token store.
- `groot/`, `.groot/`, `groot.mk`: groot-go's Go packages, its sync tool and the
  make targets they share (ADR-0049).
- `web/embed.go`: `go:embed all:dist`.
- `internal/gateway/spa.go`: the gateway's CSP and "not built" page,
  handed to `groot/core/spa`, which holds the handler described above;
  `internal/gateway/spa_test.go` checks each case.
- `internal/gateway/admin.go`: `guarded` decides which paths need the token.
- `web/src/pages/settings/GatewaySettings.tsx` (`TailnetPage`) and
  `internal/gateway/tailnet.go` (`adminTailnet`, `adminPutTailnet`): Settings
  > Tailnet and its API.
- `Makefile` (`go`, `build`; `web` and `web-dev` come from `groot.mk`),
  `Dockerfile` (`ui` stage).

## Try it

1. Build without the UI and look: `rm -rf web/dist/assets web/dist/index.html
   && make go && ./bin/tiny-ai-gateway serve` (with `TINY_AIGW_SECRET_KEY`
   set, as always), then open
   http://127.0.0.1:8080/backstage/. You get the "not built" page; `curl
   127.0.0.1:8080/backstage/api/keys` still works. Run `make build` to get the UI back.
2. Watch the caching: `curl -sI 127.0.0.1:8080/backstage/settings/keys` and `curl -sI
   127.0.0.1:8080/backstage/assets/$(ls web/dist/assets | grep '^index.*js$')`. Compare
   `Cache-Control`.
3. Ask for a chunk that does not exist: `curl -si
   127.0.0.1:8080/backstage/assets/old.js | head -1`. Then `/backstage/no/such/page`. Why does
   one give 404 and the other 200?
4. Live editing: start the gateway, then `make web-dev` and open
   http://localhost:5173/backstage/. Change a word in `web/src/pages/Keys.tsx` and save:
   the page updates without a reload. The Vite dev server sends `/backstage/api` calls
   on to the gateway on :8080 (`web/vite.config.ts`).
5. See React Query at work: open the browser's network panel on the Requests
   page and watch `/backstage/api/requests` repeat every 5 seconds. Switch to another
   browser tab for 20 seconds, then come back. What happened while you were
   away?
6. Forget the prefix on purpose: set `base: "/"` in `web/vite.config.ts`,
   run `make build`, and open http://127.0.0.1:8080/backstage/. The page is
   blank; the network panel shows which requests failed and what the
   gateway answered. Put `base` back.
7. Connect an agent: create a key, pick "Pi" (or your agent) in the "Key
   created" dialog, and follow the steps. Then open the Requests page and
   find the request the agent sent. Which model name did it use?
8. Add an agent yourself: copy the "Other" entry in `web/src/lib/agents.ts`,
   give it a new `id` and `name`, run `make web-dev`, and search for it on
   the Connect page.
9. Break the policy on purpose: in the browser console on the admin page,
   run `eval("1+1")`. Read the error.
10. Read a stream: turn on "Bodies" for a key, send one streamed and one
    plain request with it, and open each on the Requests page. Compare the
    Response pane on Details with the Conversation tab. Type `usage` in the
    Response pane's filter: which event carries the token counts?
11. Query the log: search `status:error`, then add `-key:` and a key name.
    Hover a token count and click "greater than". Read the address bar
    after each step, copy it, and open it in a new tab.
12. Change the language: add a field `served` to `FIELDS` in
    `web/src/lib/logQuery.ts` (copy `upstream`), run `make web-dev`, and
    search with it. Then break `parse` on purpose (drop the `-` handling)
    and see which searches change.

13. Send two requests with `curl ... -H 'X-App-Name: lab-a'` and
    `-H 'X-App-Name: lab-b'`. Group Overview by app, then click `lab-a` on
    the Requests page. What query does the search box show?

14. Open `/backstage/settings/keys` and watch the address bar. Which component
    sends you on, and what happens to `?add=1` in
    `/backstage/settings/keys?add=1`? Then add a page to `SETTINGS` in
    `web/src/App.tsx` and see it appear in the menu, in ⌘K and at its
    old-style address.

- **Ask a provider for its models.** With the gateway running,
  `curl -s 127.0.0.1:8080/backstage/api/config/providers/openai/models | head -c 300`.
  Then give that provider a wrong key on the Providers page and run it
  again: `source` turns to `catalog` and `error` says what the provider
  answered.

- **See what a sync would change.** Without changing anything: `make
  groot-check` (it reads groot-go from `$GROOT_GO_DIR` or a fresh clone)
  and open `.groot/sync-report.json`. Then edit one line of
  `web/vendor/groot/ui/src/badge.tsx`, run `go run ./.groot upstream
  -dry-run`, and see it offered back to groot-go. `git checkout` the file
  afterwards.

## Check yourself

1. Why must the server answer `/keys` with `index.html`, but `/assets/x.js`
   with 404?
2. Why is it safe to cache `assets/index-Cb9lVfLf.js` forever, but not
   `index.html`?
3. `go build` works on a fresh clone with no Node installed. What does
   `/backstage/` show then, and why does it compile at all?
4. After saving a route, the Routes table shows the change. Which line makes
   that happen, and what would you see without it?
5. A browser on another machine opens `/backstage/` on a gateway with no
   admin token set. Which status does `/backstage/api/keys` answer, and what does the
   page show?
6. The admin table has a route `GET /api/keys`, yet the browser asks for
   `/backstage/api/keys`. Which line makes the two meet?
7. Name one thing the Content-Security-Policy stops that React's escaping
   alone does not.
8. Why can the Connect page not show your existing keys' secrets? Which
   screen can, and for how long?
9. Why do the key and the time window go to the server, but the search
   box does not? What would a search for one old request find in a busy
   week if the window were done in the browser too?
10. `in>30000` and `in:30000` both parse. What does each match, and why?

11. `PUT /backstage/api/tailnet` carries the config version the page loaded.
    What happens if you save Settings > Tailnet in two tabs, one after the
    other?

12. You go from Settings › Limits to Settings › Tailnet. Which part of the
    screen React Router redraws, and which stays? Where in the code is
    the line that decides it?

13. groot-go changes `ui/src/dialog.tsx`, and so did someone here, on
    different lines. What does `make groot-sync` do with the file? And if
    it was the same lines?

## Go deeper

- Vite's guide, "Why Vite" and "Building for production".
- TanStack Query's docs, "Important defaults" and "Query invalidation".
- MDN, "Content Security Policy (CSP)".
- release-hub's `web/` folder: the same setup, with sessions instead of a
  token.
