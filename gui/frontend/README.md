# Spareshelf frontend

The window is a frameless WebView2 page, all Svelte 5:

- `src/shell/`: the window around the screens. Title bar, navigation pane with
  what is running at its foot, dialogs, toasts, and the router
  (`shell.svelte.ts`). The view table and each screen's host are in `views.ts`.
  Flows that several screens start are in `flows.ts`.
- `src/screens/<name>/`: one folder per screen.
- `src/ui/`: the controls they share.

`src/main.ts` only creates the shell and mounts it.

## Commands

```powershell
npm run check     # svelte-check: type-checks every .ts and .svelte file; the build fails on any error
npm run mock      # the whole app in a browser on invented data, at http://localhost:5180
npm run build     # what build.ps1 runs, after check
```

`npm ci` comes first. `check` and `build` also need the Go bindings, which are
generated and not in the repository: run `.\build.ps1` once in the project's main
folder.

`npm run mock` swaps the Go bindings and the Wails runtime for `src/mock/`.
The switch at the bottom of the page picks the data: Demo, Worst case, Empty,
One, 2,000 rows. "No storage" takes the storage away from any of them.
`?data=pictures`, which is not on the switch, is what the README's pictures
show, at 1200 × 800 with `?theme=light` and `dark`.
`/kit.html` shows the shared controls. WebView2 cannot be screenshotted or
driven by synthetic input, so this is where a screen gets looked at.

## Before a screen or control merges

- It renders without errors in all five scenarios, with nothing wider than
  the window. Worst case is the one that matters.
- `npx @sveltejs/mcp svelte-autofixer <file> --svelte-version <installed>`
  reports no issues.
- It works from the keyboard alone, and every control has a name a screen
  reader can read out.
- `npm run check` is clean.

## Svelte rules

- Runes only (`runes: true` in svelte.config.js). No `export let`, `$:`,
  `on:click`, slots or stores.
- `$state.raw` for data that comes back whole from a binding (folders,
  snapshots, listings, activity): it is replaced, never mutated, and deep
  proxies over thousands of rows cost for nothing.
- `$derived` for anything computed. Never an `$effect` that sets state. In
  markup that is `{const x = $derived(…)}`: without `$derived` it stays at its
  first value, and `{@const}` is outdated.
- Wails events are subscribed once, at the root, into one class with `$state`
  fields (`Shell.init`, `initFiles`). Screens read the fields; they do not
  subscribe in `$effect`.
- Questions go through the shell's dialog: `ask`, `say`, `askSecret`,
  `askText`, `askTyped`, `askChoice` and `askChecks`, all reached through a
  screen's host. Don't build a second one.
- Shared state (jobs, schedule, health) is in the one `Shell`, and a screen's
  own in one model class, `model.svelte.ts` in its folder.
- `{#each}` is keyed by a real identity: snapshot ID, source ID, path. Never by
  index.
- `{@attach}` for anything that needs its element (charts, key bindings,
  resize observers).
- Row cells are snippets, so tables share one component and one truncation
  policy.
- No async Svelte (`await` in templates) yet: it is still experimental. Load
  in event handlers and keep loading states explicit.
- Use Bits UI for dialogs, menus, switches, tooltips and anything else with a
  keyboard model. Do not hand-roll focus traps or arrow-key handling.
- Fields use `src/ui/Field.svelte`. A number field is a text input with
  `inputmode="numeric"`: Svelte binds `type="number"` as a number, which loses
  what was typed ("2.5", an emptied field) and the error that should quote it.
- A field's error shows once the field is left or Save is pressed, never while
  typing, and sits under the field via `aria-describedby`. Save lists every
  wrong field and focuses the first.
- A screen that mounts from `views.ts` returns its unmount function from the
  view's `run`, and reports unsaved edits through its host, as
  `src/screens/settings` does. A screen with header buttons mounts them
  separately on one shared model class, as `src/screens/keys` does.
- A table that can grow past a hundred rows uses `src/ui/VirtualTable.svelte`.
  It draws every row up to its threshold and windows them past it, inside the
  page's own scroll area, measuring each row.
- After a change, a screen reads its data again into its model rather than
  asking the router to rebuild it, so the scroll position holds.

## Text that does not fit

| Field | Rule |
|---|---|
| Source, snapshot and key names | Wrap to two lines, full name on hover |
| Paths, UNC paths, repo URLs, IDs | Truncate in the middle, keeping the drive or share and the last two segments |
| Errors | At most two lines in a row; the full text one click away |
| Sizes, counts, ETAs, dates | Never truncated; tabular numbers |

Every long string wraps somewhere: `overflow-wrap: anywhere` on anything that
can hold a path or an error, and `min-width: 0` on flex children that hold
text.

## Numbers and words

Counts, plurals, sizes and durations go through `src/format.ts` and `human()`
in `dom.ts`. Never `${n} files` by hand: that is how "1 errors" shipped.

## Copy

- Say what happened and what to do next, in that order. "Not stored — that
  password does not open personal." not "Error: invalid credentials."
- Second person ("when you sign in"), sentence case, no "please", no
  exclamation marks.
- Buttons are verbs that name the act: "Delete 3 backups", "Discard changes".
  Not "OK" when something is destroyed.
- A destructive confirmation names exactly what goes, how much, and where it
  is, and its default focus is Cancel.
- Don't say "error" or "failed" when nothing went wrong: a cancelled job is
  cancelled, and an unchanged source was not backed up because nothing changed.
- Comments in this codebase explain why, not what. Keep doing that.

## Tokens

Colours, radii, shadows and durations are CSS custom properties on `:root` in
`public/style.css`. Use those; do not invent new ones in a component. Motion
uses `--t-fast`/`--t`/`--t-slow` with `--ease`, and every transition has a
`prefers-reduced-motion` fallback.
