# Building and installing Spareshelf

Get the source first:

```powershell
git clone https://github.com/catualus/spareshelf
cd spareshelf
```

If you downloaded it as a ZIP file instead, Windows runs none of its scripts until
you unblock them. In the folder you extracted it to:

```powershell
Get-ChildItem -Recurse | Unblock-File
```

Everything goes through `build.ps1`. What has to be installed first is under
[Prerequisites](#prerequisites).

```powershell
.\build.ps1                 # build to gui\bin\Spareshelf.exe
.\build.ps1 -Run            # build, then start it
.\build.ps1 -Dev            # unoptimised, console attached, devtools
.\build.ps1 -Test           # build, then vet and run the whole suite
.\build.ps1 -Package        # build and produce dist\Spareshelf-Setup-x.y.z.exe
.\build.ps1 -Install        # package, install, and start it
.\build.ps1 -Clean          # remove build output
```

The switches compose: `-Test -Install` runs the suite, tries the setup out with
a stand-in, and only installs if both go well. Only `-Dev` goes with neither
`-Package` nor `-Install`: nobody could tell such a build from the real one.

`installer\try.ps1` is that trial of the setup. It installs, updates and removes
a small program that takes Spareshelf's place, with names and a user profile of
its own, and checks what the setup asks, does and leaves behind. It takes two
minutes, shows no window, and leaves the Spareshelf on the PC alone.

**A build that you start uses the real thing**: the same settings, passwords and
storage as the Spareshelf that is installed, for your account. A newer one can
change the settings in a way that the installed one can't read any more. While
the installed one runs, `-Run` only brings up its window, so quit that first. To
look at the interface alone, see
[further down](#looking-at-the-interface-without-the-app).

## Where things are

* `gui` is the app: the window, the schedule, and what the two do together. Its
  pages are in `gui/frontend`.
* `internal` has the parts, one folder each: `restore`, `archive`, `storage`,
  `config` and so on. `internal/restic` is what talks to restic.
* `cmd/spareshelf` is a command line for the same parts. It isn't in the setup:
  `go build ./cmd/spareshelf` makes it, and `spareshelf help` says what it does. It
  works on the real settings and storage as well, and `forget` and `maintain`
  delete backups.
* `installer` has the setup, and `build` the tools for building and testing.
* [docs/space-for-others.md](docs/space-for-others.md) says how giving away space
  works, and why.

## Why installing matters

Running the binary out of `gui\bin` is not an installation. That directory is a
build artifact and is gitignored, so a sign-in entry pointing into it names a
file that every rebuild replaces and `git clean` would delete outright. When
that happens autostart fails silently — no window, no error in any log, and the
backups simply stop. Settings will now say so if it finds the entry pointing at
something that is gone.

`-Install` puts it in `%LOCALAPPDATA%\Programs\Spareshelf`, which is stable
across rebuilds, needs no administrator rights, and is where the sign-in entry
then points.

## What the installer does

* Installs per-user to `%LOCALAPPDATA%\Programs\Spareshelf` — no UAC prompt, and
  for the account that runs it alone. Each account of a PC can have its own.
* Brings restic, the program that makes the backups, so nobody has to install it
  first. Spareshelf uses this one unless its settings name another.
* Adds a Start Menu entry, and a desktop shortcut if asked.
* Registers in Add/Remove Programs, with a working uninstaller.
* Asks at the first installation whether Spareshelf starts at sign-in. After that
  it is the switch in Settings, and an update leaves it as it is. Behind it is a
  task in Task Scheduler that belongs to the account.
* Has a running copy quit first, the way Quit in its own menu does: it says what
  it is doing, asks, and stops that cleanly. A silent setup doesn't ask. A
  version before 0.3.0 can't be asked and is closed.
* Asks before an older version goes over a newer one.
* Puts the licences beside the program: Spareshelf's own, restic's, and those of
  everything by others that is in either of them. `build\licences` makes that last
  file from what is really built in, and stops the build if something has no licence.

`.\build.ps1 -Install` runs the setup silently, so it asks none of this: Spareshelf
starts at sign-in from the first installation on, there is no desktop shortcut, a
running copy quits without a question, and an older version doesn't go over a
newer one.

Spareshelf's window is drawn by Microsoft Edge WebView2, a part of Windows 11 and
of nearly every Windows 10. Where it is missing, Spareshelf says so when it is
started, and where to get it.

Uninstalling has Spareshelf quit in the same way, and removes the program and the
sign-in task. What Spareshelf has kept on the PC is another matter:

* `%APPDATA%\Spareshelf` has the settings and the record of every run,
* `%LOCALAPPDATA%\Spareshelf` has the passwords that open the backups, the lists
  of what is stored, and the log,
* `%APPDATA%\Spareshelf.exe` is what WebView2 keeps for the window.

The uninstaller asks whether to delete these three, and keeps them by default,
because removing the program to install it anew should not also lose which
folders were being backed up. A silent one keeps them without asking. **The
backups themselves are not touched either way.** But without their password
nobody can open them, so say no unless the recovery sheet of every storage is
saved somewhere else than on that PC. restic's own cache, in
`%LOCALAPPDATA%\restic`, stays: other programs that use restic share it.

If Spareshelf made a key to sign in to a server or a Storage Box, that stays too. It is in
`%USERPROFILE%\.ssh`, as `spareshelf_ed25519` and `spareshelf_ed25519.pub`, or as
`filesync_ed25519` if a FileSync made it. Keep it if you might install Spareshelf again.
Otherwise, take its line out of `authorized_keys` on the server first, then delete both files.

## Updating from FileSync

Before its first public version, Spareshelf was called FileSync. That is why the name is
still in some places: in the tags of backups, in the file that says how large a given space
is, and in the folders that a restore fetches files into (`.filesync-restore-…`). They have
to keep it, or older backups and spaces would not be recognised.

The setup updates a FileSync like any older version. It renames the folders with the
settings, and what has the old name in storage or on a USB stick goes on being used. Other
programs are called FileSync too. The setup looks at what is in those folders and leaves
theirs alone.

## Releasing a new version

Edit `VERSION` — one line, `x.y.z`. That single file drives the executable's
Properties panel, the Add/Remove Programs entry, the installer's filename and
what the application reports about itself at the foot of Settings. It has to go
up with every installer that others get, since the setup goes by it when it asks
about an older version. Then:

1. Run `.\build.ps1`, which writes the new version into
   `gui\build\windows\winres.json`, and write what is new into
   `docs/releases/x.y.z.md`. Commit both together with `VERSION`.
2. Once that commit is on `main`, give it the tag `vx.y.z` and push the tag. Don't
   move it once others can see it.
3. GitHub then tests it with the restic that people get, builds the setup, and makes
   a draft of the release with the setup, its SHA-256 and the notes. Nobody else sees
   a draft. Try that setup out.
4. Publish the draft, and not as a pre-release: every Spareshelf looks once a day for
   the version of the latest release, and tells people about it.

`.\build.ps1 -Test -Package` does the same on your own PC, up to the setup. A binary
built by a bare `go build` reports its version as `dev` rather than claiming to be a
release.

## Running the tests

Run `.\build.ps1` once before, since the tests of `gui` need the page that it builds.

```powershell
go run ./build/tests                        # all of them
go run ./build/tests ./gui                  # those of some packages
go run ./build/tests -run Restore ./gui     # some of those
go run ./build/tests -real                  # all, with the restic that people get, but for gui
go run ./build/tests -real ./gui            # those of gui with it
```

`go test` works too and says the same, but takes far longer. restic makes every
password slow to guess, and so every call to it, of which the tests make thousands.
`build/tests` has them use a restic without that, as restic's own tests do. It builds
that from the source of the same release the first time (`build/quickrestic`, which
Go downloads), and runs the tests in several processes, those that took long first.
Nothing of that restic gets into a setup. `-real` leaves it out, and is what
`.\build.ps1 -Test` does together with `-Package` or `-Install`. The tests of `gui`
still use it then, unless they are asked for by name. They take most of the time, and
reach restic through the packages that are tested with the one that people get.

The tests stay on the PC they run on: every server in them is on 127.0.0.1. Those that
put files back in place use a folder at the top of the drive for a moment, and each
process knows its own by the name that it gives the PC (`restore.PCName`). `build/tests`
runs them without the rights of an administrator, also when you start it with those.

### On GitHub

`.github/workflows` has what GitHub runs by itself:

* `ci.yml`, for every change to `main` and every pull request: it looks through the
  code, builds the setup and tries it out, and runs all tests on four machines.
* `codeql.yml` looks for security holes.
* `weekly.yml` does all of `ci.yml` with `-real`, and looks for data races.
* `release.yml` makes the draft of a release, [as above](#releasing-a-new-version).

What they use is pinned, and Dependabot proposes newer versions.

## Looking at the interface without the app

```powershell
npm --prefix gui/frontend ci         # once, unless you have built Spareshelf already
npm --prefix gui/frontend run mock
```

That serves the whole interface at http://localhost:5180 on invented data,
with a switch for the worst case, an empty install, one item and 2,000 rows,
and the shared controls at /kit.html. Nothing reaches the Go side or any
storage. See [gui/frontend/README.md](gui/frontend/README.md).

## Prerequisites

* PowerShell 7.4 or later
* Go, and `wails3` in the version that `go.mod` has of Wails. Without it `build.ps1`
  says how to install it. An older Go fetches the version that `go.mod` names.
* Node 20.19, or 22.12 or later, for the frontend
* Inno Setup 6, for `-Package` (`winget install JRSoftware.InnoSetup`)
* restic 0.20.0, for `-Package` and for tests with `-real`, which don't start
  without it (`winget install restic.restic --version 0.20.0`). The tests look for
  `%LOCALAPPDATA%\Microsoft\WinGet\Links\restic.exe`. WinGet makes that link only
  as an administrator or in Developer Mode. Otherwise, copy the program there from
  `%LOCALAPPDATA%\Microsoft\WinGet\Packages\restic.restic_…`, under the name
  `restic.exe`. The installer gets that exact file: `build.ps1` checks its
  SHA-256, and downloads nothing itself. For another release, change the version
  and the sum there, the version in `build/quickrestic` with
  `go get -tool github.com/restic/restic/cmd/restic@v…`, and `testedMinors` in
  `internal/restic/version.go` once Spareshelf has been tested with it.
* rclone, for the tests with servers of other kinds, which are skipped without it
  (`winget install Rclone.Rclone`)

`go-winres` is installed the first time it is needed, in the one version that
`build.ps1` names: what it makes becomes a part of the program.

## The icon and version metadata

`go build` alone produces a binary with no icon in the taskbar or alt-tab and a
blank Properties panel, and warns about neither. The icon and the version
resource come from a `.syso` that has to be generated first, from
`gui\build\windows\winres.json`.

This uses `go-winres` rather than `wails3 generate syso`, which accepts an
`-info` file and then does not write a version resource from it. The strings
land in the `.syso` as bytes — so searching the file for `CompanyName` finds it
and everything looks correct — but the resource directory has no `RT_VERSION`
entry, and Windows reports "resource type not found" while the Properties panel
shows nothing at all. `internal/winresource` has a test that fails if that ever
comes back.
