---
name: release-and-deploy
description: Use when cutting, publishing or announcing an incoda release, when updating the Homebrew tap or Scoop bucket, or when installing a release on a machine. The tag push triggers the release workflow; this covers the tag, verification, the packaging in three repositories, and how each fleet machine updates.
---

# Release and deploy

A release is four steps, and only the first is one command. Doing the first
without the others leaves machines behind: v0.15.0 was published on
2026-12-07 without the packaging step, so `brew` and `scoop` kept installing
v0.14.0 until v0.15.1 fixed it.

1. Push the tag. The release workflow builds and publishes.
2. Verify what the release now holds.
3. Regenerate the packaging, and land it in three repositories.
4. Install on each machine, and confirm the version it reports.

Nothing is announced, and no machine is updated, until the release exists and
its checksums have been read back.

## Before the tag is pushed

- **Cut from `main`, at a commit with a green CI run on all three lanes.**
  Use a throwaway worktree at `origin/main`, never a working branch:
  `git worktree add --detach <path> origin/main`.
- **Choose a version that exists nowhere.** `gh release view <TAG>` must say
  `release not found` and `git ls-remote --tags origin <TAG>` must be
  empty. A version is never overwritten.
- **A dry run when asked for one.** `just` has no dry-run flag. `just dist
  <TAG>` builds into `dist/` and touches nothing public; verify with
  `cd dist && sha256sum -c SHA256SUMS` and by running the built binary
  against a private state directory (`INCODA_DIR` set to a temp dir, then
  unset). Heavy work goes through the lane: `incoda run --queue
  wintty-build --reason "..." -- just dist <TAG>`. Unset `INCODA_DIR`
  first, or a stale value sends the lane run to a state directory where
  no lane is linked and it exits 120 in under a second.

## Step 1: the tag is the release

`.github/workflows/release.yml` runs on any pushed tag matching `v*`: it
runs `just ci`, then `just dist <TAG>`, `just publish <TAG>` (which uses
`--clobber`), then `just packaging <TAG>`. Pushing the tag therefore
**publishes the release**, with artifacts CI builds.

```
git tag -a <TAG> -m "incoda <TAG>" <commit>
git push origin <TAG>
```

Tags up to v0.15.0 were lightweight; v0.15.1 was annotated, so `ls-remote`
shows two refs for it, the tag object and the commit. Either kind works
with `gh release`; annotated records who cut the release and when.

**Never publish by hand and then push the tag.** The workflow runs on the
tag push and overwrites the assets, and a CI build is not byte-identical
to a local one, so every hash changes. That happened with v0.15.1: a local
build was published at 18:23, the tag was pushed, and at 18:30 the
workflow replaced all seven assets. The taps and the packaging files then
pointed at hashes that no longer existed.

**When CI cannot run**, build and publish by hand instead, and accept that
a later tag push would overwrite it: `just dist <TAG>` and `just publish
<TAG>`. Check `sha256sum -c SHA256SUMS` and run the built binary before
uploading. In that case the tag is created by `gh release create` or by
hand, and it should not be pushed again.

## Step 2: verify the published release

Whatever published it, the release is the source of truth from here on.
Seven assets, `isDraft` false, listed as Latest, and a `SHA256SUMS` asset:

```
gh release view <TAG> --repo deblasis/incoda --json isDraft,assets
gh release download <TAG> --repo deblasis/incoda --pattern SHA256SUMS --output published-SHA256SUMS --clobber
```

If you published by hand, `diff published-SHA256SUMS dist/SHA256SUMS` must
be empty. If the workflow published, there is no local `dist/` that
matches; the published `SHA256SUMS` is the authority for step 3.

The darwin binaries are ad hoc signed only where `codesign` exists, so not
on Windows. `install.sh` re-signs them on the Mac, which changes the
installed file's hash while leaving the release asset as published.

## Step 3: packaging, in three repositories

`./packaging/update.sh <TAG>` downloads the published `SHA256SUMS` and
rewrites `packaging/homebrew/incoda.rb` and `packaging/scoop/incoda.json`
from it. With `OUT_TAP` and `OUT_BUCKET` unset it writes only inside the
checkout. Run it **after** the workflow has finished, or the hashes will be
those of an earlier build.

1. **incoda**: commit the two files as `chore: regenerate packaging for
   <TAG>`, open a PR against `main`, and merge it when its lanes are
   green. Check the four hashes against the published `SHA256SUMS`.
2. **deblasis/homebrew-tap**: copy the formula to `Formula/incoda.rb`.
3. **deblasis/scoop-bucket**: copy the manifest to `bucket/incoda.json`.

Both downstream repositories commit as `incoda <version>`, or `incoda
<version>: correct checksums` when fixing a wrong set. Their files are
byte-identical to the ones this repository generates, so copying is safe;
check with `diff` before the first time. Those are two public pushes to
repositories other than this one: ask before making them. Until they land,
`brew install` and `scoop install` serve the previous version.

## Step 4: install on each machine

`incoda peers` lists the fleet with the version each machine reports. A
remote peer shows `CONTROL read-only` unless its token has been added here
and remote control is on there, so incoda cannot update it; SSH to it
instead, with the machine's own account. The fleet on 2026-12-08 used:

| machine | SSH as |
|---|---|
| MacBook Air | `alex` |
| ubuntuxps | `alessandro`, or `root` |
| RYZEN7PRO | `alessandro` |

| machine | command | what the script does |
|---|---|---|
| Windows | `pwsh -NoProfile -ExecutionPolicy Bypass -Command "& ([scriptblock]::Create((irm https://raw.githubusercontent.com/deblasis/incoda/main/install.ps1))) -Version <TAG>"` | verifies SHA-256, then `Copy-Item -Force` over `%LOCALAPPDATA%\Programs\incoda\incoda.exe` |
| Linux and macOS | `curl -fsSL https://raw.githubusercontent.com/deblasis/incoda/main/install.sh -o /tmp/i.sh && sh /tmp/i.sh <TAG>` | verifies SHA-256, installs to `~/.local/bin/incoda` (`INCODA_INSTALL_DIR` overrides), and on a Mac ad-hoc signs it when `codesign` exists |
| macOS (Homebrew) | `brew upgrade incoda` | only after the tap has the new formula |

`install.sh` takes the version as its first argument or from
`INCODA_VERSION`; it does not read `VERSION`. `install.ps1` takes
`-Version`. Both scripts refuse a binary whose hash is not in the
release's `SHA256SUMS`.

**The scripts keep no backup.** `install.ps1` copies over the old file. To
keep the previous binary, copy it aside first.

**A running `incoda.exe` cannot be replaced on Windows.** The copy fails
with "being used by another process" and nothing is installed. Find what
holds it first:

```
Get-CimInstance Win32_Process | Where-Object { $_.ExecutablePath -like '*Programs\incoda\incoda.exe' }
```

On a machine with the fleet enabled that is the fleet server
(`incoda.exe fleet-serve`), any `incoda watch`, and any `incoda run` still
in progress. **Do not stop a run that is doing work.** Windows allows
renaming a running executable, so rename it and copy the new one in:

```
Move-Item incoda.exe incoda.exe.v<old>-running
Copy-Item <verified new binary> incoda.exe
```

The processes already running keep the old binary; anything started later
uses the new one. Then restart only the fleet server, so the peer reports
the new version: `incoda fleet stop` and `incoda fleet start`. A watch
screen is interactive and cannot be reopened from a script; the person at
that machine reopens it.

**Use PowerShell 7 when the script is launched from another shell.**
Windows PowerShell 5.1 started from a shell that carries PowerShell 7's
`PSModulePath` cannot load its own modules, and `Get-FileHash` is "not
recognized". The script then stops at verification and installs nothing.
On Windows 11 `pwsh` is present; use the `pwsh` form above.

**Confirm on every machine.** `incoda version` must report the new tag and
the new commit, and `incoda peers`, run from any machine, must show it for
each row. A machine that still reports the old version was not deployed
to, whatever the install command printed. A peer keeps reporting its old
version until its fleet server is restarted on the new binary.

## What went wrong on 2026-12-08, so it is not repeated

- v0.15.0 was published without step 3. The formula on `main` said 0.14.0
  two releases later.
- The tag was pushed before a manual publish had finished being trusted;
  the workflow then replaced all seven assets and changed every hash. The
  tag is the release. Publish by hand only when the workflow will not run.
- A first draft of this skill said the install script keeps the old binary
  as `incoda.exe.old-<date>`. It does not; that was inferred from files on
  disk. Read the script before describing it.
- A first draft of this skill described `just release` as the normal path
  and the tag as an optional step. The workflow makes the tag the release.
- `INCODA_DIR` left set in the shell sent one lane run to the wrong state
  directory; it exited 120 in under a second and built nothing.
- Staging with plain `git add` in a checkout: use the selective commit
  tool, as for every other commit in this repository.
- `install.sh`'s usage comment claimed `VERSION=` pins the release; the
  code reads the first argument or `INCODA_VERSION`. Fixed in the same
  commit that added this skill.

## Release notes are not written by this skill

The recipe's notes are the install commands only. If a release should carry
a change log, it is written by hand from `git log <previous-tag>..<TAG>`,
and it is the human's decision whether to have one.
