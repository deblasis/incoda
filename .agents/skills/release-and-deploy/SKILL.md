---
name: release-and-deploy
description: Use when cutting, publishing or announcing an incoda release, when updating the Homebrew tap or Scoop bucket, or when installing a release on a machine. Covers just release, the tag, packaging, and how each fleet machine updates.
---

# Release and deploy

A release is four steps, and only the first is one command. Doing the first
without the others leaves machines behind: v0.15.0 was published on
2026-12-07 without the packaging step, so `brew` and `scoop` kept installing
v0.14.0 until v0.15.1 fixed it.

1. Tag the commit.
2. Build and publish the assets.
3. Regenerate the packaging, and land it in three repositories.
4. Install on each machine, and confirm the version it reports.

Nothing is announced, and no machine is updated, until the release page
exists and its checksums have been read back.

## Before anything is published

- **Cut from `main`, at a commit that has a green CI run on all three
  lanes.** Use a throwaway worktree at `origin/main`, never a working
  branch: `git worktree add --detach <path> origin/main`. The build stamps
  the commit it is made from into every binary.
- **Run a dry run first** unless told to publish outright. `just` has no
  dry-run flag, so run the two halves separately: `just dist <TAG>` builds
  into `dist/` and touches nothing public; then check
  `gh release view <TAG>` says `release not found` and
  `git ls-remote --tags origin <TAG>` is empty. A version that already
  exists is never overwritten.
- **Heavy work goes through the lane.** `just dist` is a build of six
  targets: `incoda run --queue wintty-build --reason "..." -- just dist <TAG>`.
  Unset `INCODA_DIR` first. A stale `INCODA_DIR` in the shell points
  `incoda` at another state directory, where the lane is unlinked, and the
  run exits 120 without building anything.
- **Check the artifacts before publishing them.** `cd dist && sha256sum -c
  SHA256SUMS` must be all `OK`; `./incoda_windows_amd64.exe version` must
  report the tag and the commit. If the release fixes a measurable
  behaviour, run the built binary against a private state directory and
  measure it there before anyone installs it.

## Step 1: the tag

The release recipe does not create a tag. Create it at the commit being
built, after checking that commit is `origin/main`:

```
git tag -a <TAG> -m "incoda <TAG>" <commit>
git push origin <TAG>
```

Tags up to v0.15.0 were lightweight; v0.15.1 was annotated, so `ls-remote`
shows two refs for it, the tag object and the commit. Either kind works
with `gh release`. Annotated is preferred: it records who cut the release
and when.

## Step 2: build and publish

`just release <TAG>` runs `dist`, `publish` and `packaging` in sequence. Run
as three commands instead, so each result is checked before the next
starts. `publish` is the step that cannot be undone.

- `just dist <TAG>` builds six binaries and `SHA256SUMS` into `dist/`.
- The darwin binaries are ad hoc signed only where `codesign` exists, so
  not on Windows. `install.sh` re-signs them on the Mac. That path has not
  been tested from a Windows machine; if a Mac refuses the binary, look
  here first.
- Publish with the recipe's own notes, which are the four install commands,
  so the release page matches every earlier one:

```
gh release create <TAG> dist/* --repo deblasis/incoda --title "incoda <TAG>" --notes "$(cat <<'NOTES'
Cross-compiled binaries for windows/amd64, windows/arm64, darwin/arm64, darwin/amd64, linux/amd64 and linux/arm64, plus SHA256SUMS.

Install:

    brew install deblasis/tap/incoda

    scoop bucket add deblasis https://github.com/deblasis/scoop-bucket
    scoop install deblasis/incoda

    curl -fsSL https://raw.githubusercontent.com/deblasis/incoda/main/install.sh | sh

    irm https://raw.githubusercontent.com/deblasis/incoda/main/install.ps1 | iex
NOTES
)"
```

- **Read the release back before going on.** Seven assets, each the size
  of the file in `dist/`, `isDraft` false, and listed as Latest. Download
  the published `SHA256SUMS` and diff it against `dist/SHA256SUMS`: they
  must be identical.

```
gh release view <TAG> --repo deblasis/incoda --json isDraft,assets
gh release download <TAG> --repo deblasis/incoda --pattern SHA256SUMS --output published-SHA256SUMS --clobber
diff published-SHA256SUMS dist/SHA256SUMS
```

## Step 3: packaging, in three repositories

`./packaging/update.sh <TAG>` reads the published release and rewrites
`packaging/homebrew/incoda.rb` and `packaging/scoop/incoda.json`. With
`OUT_TAP` and `OUT_BUCKET` unset it writes only inside the checkout.

1. **incoda**: commit the two files as `chore: regenerate packaging for
   <TAG>`, open a PR against `main`, and merge it when its lanes are green.
   Check the four hashes it wrote against the published `SHA256SUMS`.
2. **deblasis/homebrew-tap**: copy the formula to `Formula/incoda.rb`.
3. **deblasis/scoop-bucket**: copy the manifest to `bucket/incoda.json`.

The copies can be made by setting `OUT_TAP` and `OUT_BUCKET` to local
clones of those repositories. Those are two further public pushes, to
repositories other than this one: ask before making them. Until they land,
`brew install` and `scoop install` serve the previous version.

## Step 4: install on each machine

`incoda peers` lists the fleet with the version each machine reports. A
remote peer shows `CONTROL read-only` unless its token has been added here
and remote control is on there. Without that, it cannot be updated from
this machine; give its operator the command instead.

| machine | command | what the script does |
|---|---|---|
| Windows | `irm https://raw.githubusercontent.com/deblasis/incoda/main/install.ps1 \| iex` | verifies SHA-256, then `Copy-Item -Force` over `%LOCALAPPDATA%\Programs\incoda\incoda.exe` |
| Linux and macOS | `curl -fsSL https://raw.githubusercontent.com/deblasis/incoda/main/install.sh \| sh` | verifies SHA-256, installs to `~/.local/bin/incoda` (`INCODA_INSTALL_DIR` overrides), and on a Mac ad-hoc signs it when `codesign` exists |
| macOS (Homebrew) | `brew upgrade incoda` | only after the tap has the new formula |

Both scripts refuse a binary whose hash is not in the release's
`SHA256SUMS`.

**The scripts keep no backup.** `install.ps1` copies over the old file. To
keep the previous binary, copy it aside before running the script.

**A running `incoda.exe` cannot be replaced on Windows.** The copy fails
with "being used by another process" and nothing is installed. Find what
holds it first, and stop each by pid after confirming it is the installed
binary:

```
Get-CimInstance Win32_Process | Where-Object { $_.ExecutablePath -like '*Programs\incoda\incoda.exe' }
```

On a machine with the fleet enabled that is the fleet server
(`incoda.exe fleet-serve`) and any `incoda watch`. They belong to the
person at that machine: say which were stopped. Start the server again
with `incoda fleet start`; a watch screen is interactive and cannot be
reopened from a script.

**Use PowerShell 7 for the script when it is launched from another
shell.** Windows PowerShell 5.1 started from a shell that carries
PowerShell 7's `PSModulePath` cannot load its own modules, and
`Get-FileHash` is "not recognized". The script then stops at
verification and installs nothing. The same script under `pwsh` runs:

```
pwsh -NoProfile -ExecutionPolicy Bypass -Command "& ([scriptblock]::Create((irm https://raw.githubusercontent.com/deblasis/incoda/main/install.ps1))) -Version <TAG>"
```

Passing `-Version <TAG>` after `iex` hands it to PowerShell, not to the
script; the form above is the one that pins a version.

**Confirm on every machine.** `incoda version` must report the new tag and
the new commit, and `incoda peers` must show it for each row. A machine
that still reports the old version was not deployed to, whatever the
install command printed.

## What went wrong on 2026-12-08, so it is not repeated

- v0.15.0 was published without step 3. The formula on `main` said 0.14.0
  two releases later.
- A first draft of this skill said the install script keeps the old binary
  as `incoda.exe.old-<date>`. It does not; that was inferred from files on
  disk. Read the script before describing it.
- The tag was an afterthought. The recipe leaves it out, so it is step 1
  here.
- `INCODA_DIR` left set in the shell sent one lane run to the wrong state
  directory; it exited 120 in under a second and built nothing.
- Staging with plain `git add` in a checkout: use the selective commit
  tool, as for every other commit in this repository.

## Release notes are not written by this skill

The recipe's notes are the install commands only. If a release should carry
a change log, it is written by hand from `git log <previous-tag>..<TAG>`,
and it is the human's decision whether to have one.
