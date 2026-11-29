---
title: Windows packages with embala
description: Build setup.exe, MSI and nupkg installers with embala and deliver them as catalog items.
---

sofcat installs what the repository holds. It does not build installers. For
software that has no vendor installer, such as an in-house tool, a script or
a set of config files, build one with
[embala](https://github.com/hurricanehrndz/embala). embala takes files you
already have and one `embala.toml`, and writes a `setup.exe`, an `.msi` or a
`.nupkg` from Linux, macOS or Windows, with no WiX and no Windows build
host. sofcat's own `setup.exe` is built this way.

The [embala wiki](https://github.com/hurricanehrndz/embala/wiki) documents
every format and config field. This page covers what sofcat needs from each
format and how to write the catalog item for it.

| embala format | Catalog `type` | Fits | Status check |
| --- | --- | --- | --- |
| `.msi` | `msi` | Files under Program Files, a Windows service, a PATH entry | `check.registry` |
| `setup.exe` | `exe` | Install-time logic in Lua, such as registry writes or running commands | `check.registry` or `check.file` |
| `.nupkg` | `nupkg` | Command-line tools on PATH, or your own PowerShell install scripts | The kept copy, no `check` block needed |

Start with the MSI. Windows Installer does the upgrade and the removal, and
the catalog item needs no arguments. Use `setup.exe` when the install needs
logic the MSI cannot express, and a nupkg when PowerShell scripts are how you
already install the thing.

## One config, three formats

All three formats read the same `[package]` table. embala builds each format
that has a section:

```toml
[package]
name = "hello"
display-name = "Hello"
version = "1.2.0"
identifier = "com.example.hello"
publisher = "Example Inc."
description = "A tiny CLI."

[msi]
arch = "x86_64"
main-executable = "hello.exe"
files = [{ src = "hello.exe", dest = "hello.exe" }]

[setup]
arch = "x86_64"
install-mode = "per-machine"
main-executable = "hello.exe"
files = [{ src = "hello.exe", dest = "hello.exe" }]

[nupkg]
style = "plain"
scripts = "generate"
files = [{ src = "hello.exe", dest = "hello.exe" }]
```

```shell
$ embala build
msi: wrote dist/hello-1.2.0-x86_64.msi
nupkg: wrote dist/hello-1.2.0.nupkg
setup: wrote dist/hello-1.2.0-x86_64-setup.exe
```

`embala build --formats msi` builds one of them.
[Getting Started](https://github.com/hurricanehrndz/embala/wiki/Getting-Started)
covers installing embala and the build command, and the
[Configuration Reference](https://github.com/hurricanehrndz/embala/wiki/Configuration-Reference)
lists every field.

Ship one format per product. The MSI and the nupkg install to different
directories, and nothing stops both from landing on one machine.

## Add it to the repository

`makecatalogs import` copies an installer into the repository and writes its
package-info file, as `munkiimport` does for Munki:

```shell
$ makecatalogs import repo dist/hello-1.2.0.nupkg
Copied packages/apps/hello/hello-1.2.0.nupkg
Wrote packages-info/hello.yaml
$ makecatalogs import repo dist/hello-1.2.0-x86_64.msi --name hello --version 1.2.0 --display-name Hello
Copied packages/apps/hello/hello-1.2.0-x86_64.msi
Wrote packages-info/hello.yaml
note: add a check block (registry, file or script) before publishing; sofcat cannot tell otherwise whether the item is installed
```

- The file goes to `<prefix>/<name>/` under the repository, where `<prefix>`
  is `--location-prefix`, by default `packages/apps`. A file already there is
  hashed and left in place.
- The package-info file has the item's `version`, its `catalog` (`--catalog`,
  by default `testing`), and an `installer` with the `type`, `location` and
  sha256 `hash`. An `msi` or `nupkg` item gets the same file as its
  `uninstaller`.
- The type comes from the extension: `.msi`, `.exe`, `.ps1`, `.msix` or
  `.nupkg`. `--type` sets it for any other name.
- A nupkg's `.nuspec` supplies the item name (its id), the version, the
  `display_name` (its title), the `description`, the `developer` (its
  authors) and `installer.package_id`, which is all a nupkg item needs.
  `--name`, `--version` and `--display-name` replace them.
- Other types need `--name` and `--version`. import reads no MSI or
  `setup.exe` metadata, except under `--rules strict` (below). Add the
  `check` block yourself, and any
  `arguments` an `exe` needs, using the sections below.
- It refuses to replace an existing copy or package-info file unless you
  pass `--force`, and it writes nothing when it refuses.

Then run `makecatalogs repo` to compile the catalogs.

### Layout, content and rules

Options for a repository that wants its own layout. Each of `--item-path`,
`--installer-path`, `--uninstaller-script-path`, `--immutable-installers`,
`--rules` and `--validate` is also a key of `import.yaml` in the repository
root (`examples/import.yaml` shows them all). A flag beats the file, and the
file beats the default; a key it does not know is an error.

- `--item-path` and `--installer-path` are templates over `{name}`,
  `{version}`, `{catalog}`, `{ext}` (the extension, dot included) and
  `{basename}`, for example `packages-info/{catalog}/{name}.yaml` and
  `packages/{name}/{name}-{version}{ext}`. With either set, the name and
  version may hold only letters, digits, `.`, `_` and `-`. The installer path
  replaces `--location-prefix`, so the two cannot be combined.
- `--check FILE` and `--uninstaller FILE` take YAML or JSON holding the
  block's contents, such as `registry: {name: Hello}`. `--uninstaller-script`
  copies a ps1 under `--uninstaller-script-path` and makes it the
  uninstaller. `--argument` and `--success-code`, each repeatable, set the
  installer's.
- `--item FILE` merges `display_name`, `description`, `developer`, `category`,
  `icon_name`, `dependencies`, `blocking_apps`, `restart_action`,
  `preinstall_script` and `postinstall_script`. A nuspec supplies the
  defaults, the fragment replaces them and the options replace the fragment.
- The item's keys are written in the order `item_name`, `catalog`, `version`,
  the other fields, `check`, `installer`, `uninstaller`.
- `--immutable-installers` never replaces an installer or uninstaller script
  with other bytes, even with `--force`, which then replaces only the item
  file. The same bytes, or a git-fat stub with their sha1 and size, are
  reused. When the installer's path holds those bytes and an item in any
  catalog already has its location and hash, nothing is written and the
  result is `unchanged`, whatever the other options say: an uninstaller
  script or check edited since the release, or added to it, ships with the
  next version. Put `{version}` in the installer path, or every update is
  refused.
- `--rules strict`: an `exe` or `ps1` needs a check and an uninstaller or
  uninstaller script. An `msi` with no `--check` gets a `registry` check on
  its `ProductName` and `ProductVersion`, read from the file, and keeps its
  own uninstaller; it is refused when the `ProductName` holds a version, a
  year or the item's version, because the check would match one release
  only. An `msix` needs a check with an `appx` name and version, and takes
  no uninstaller. A `nupkg` is as it is without rules.
- `--validate` runs `makecatalogs -check` on the repository after writing. If
  it fails, import removes the files it copied and restores the item file as
  it was.
- `--dry-run` reports what would happen and writes nothing.

`--json` prints one object on stdout, and the notes go to stderr:

```json
{"status":"imported","paths":["packages-info/testing/hello.yaml","packages/hello/hello-1.2.0.msi"],"location":"packages/hello/hello-1.2.0.msi","sha256":"3f1c9a7e..."}
```

`status` is `imported`, `unchanged` or `refused`, which adds a `reason`.
`paths` lists the repository-relative files written, the item first, so a
caller can stage exactly those. The exit code is 0 for `imported`, 1 for
`refused`, 2 for a usage error and 3 for `unchanged`, with or without
`--json`.

## MSI items

embala's MSI is small on purpose. It installs the files under
`C:\Program Files\<display-name>` for all users, adds one Start-menu shortcut
and an Add or remove programs entry, and can register one Windows service and
append its directory to the system PATH. It shows no wizard. The
[MSI page](https://github.com/hurricanehrndz/embala/wiki/MSI) has the
details.

```yaml
hello:
  display_name: Hello
  version: 1.2.0
  check:
    registry:
      name: Hello
      version: 1.2.0
  installer:
    type: msi
    location: packages/apps/hello/hello-1.2.0-x86_64.msi
    hash: 3f1c9a7e52b84d06a1e9c3b7d25f8a64e0b1c7d93a5f2e86b4d0c1a9e7f35b28
  uninstaller:
    type: msi
    location: packages/apps/hello/hello-1.2.0-x86_64.msi
    hash: 3f1c9a7e52b84d06a1e9c3b7d25f8a64e0b1c7d93a5f2e86b4d0c1a9e7f35b28
```

- sofcat runs `msiexec /i <file> /qn /norestart`, followed by any
  `installer.arguments`, and removes the item with
  `msiexec /x <file> /qn /norestart`.
- Exit codes 1641 and 3010, which mean a restart is needed, count as success.
  A `success_codes` list replaces that default.
- `check.registry.name` is the `display-name` from `embala.toml`, which is
  the name Add or remove programs shows. sofcat compares it ignoring case and
  reads the machine-wide entries only. The item counts as installed when that
  entry's version is at least `check.registry.version`.

Keep `identifier` the same across releases. embala derives the MSI's upgrade
code from it, so a newer MSI replaces the older install and leaves one Add or
remove programs entry. An older MSI refuses to install over a newer one, so
lowering the catalog version does not roll a machine back.

## Names that carry a version

Some vendor installers put the version in the Add or remove programs name,
such as `7-Zip 26.06 (x64 edition)` or `WinSCP 6.7.1`. A `check.registry.name`
then matches one release only. Once the catalog moves to the next release, the
older one installed on a machine reads as absent, so an update never runs and
a removal does nothing.

Use `check.registry.name_regex` in place of `name` for these:

```yaml
check:
  registry:
    name_regex: '7-Zip [\d.]+ \(x64 edition\)'
    version: 26.07
```

- It needs sofcat 5.9.0 or later. An older agent ignores the key, finds
  nothing installed and installs the item again on every run.
- The pattern must match the whole name, not part of it. `7-Zip` alone does
  not match `7-Zip 26.06 (x64 edition)`.
- It ignores case, as `name` does. sofcat trims the spaces around the
  installed name, but uses the pattern as written, so `' 7-Zip.*'` never
  matches.
- It uses Go's [RE2 syntax](https://github.com/google/re2/wiki/Syntax).
- Put it in YAML single quotes, so the backslashes stay as written.
- Set `name` or `name_regex`, not both. `makecatalogs -check` reports an item
  with both, or with a pattern that does not compile. An agent that gets such
  an item records its check as failed and neither installs nor removes it.

Match as tightly as the name allows. A loose pattern can match several
entries, such as a product and its helper. Any matching entry makes the item
count as installed, so a removal runs when any one matches. The item is up to
date only when a matching entry is at `version` or above.

An `msi` uninstaller runs `msiexec /x` on the catalog's own MSI. When the
pattern matches an older release with another product code, msiexec does not
know that MSI as installed and exits with 1605, so the removal fails on every
run. To remove older releases too, use a `ps1` uninstaller that finds the
installed entry and runs its uninstall command. Listing 1605 in
`success_codes` only hides the failure: the old release stays.

## Exe items

embala's `setup.exe` is a wizard installer that also runs unattended. sofcat
runs the file with the item's `arguments` and nothing else, so the item must
pass `/S`. Without it the wizard opens in the SYSTEM session, where nobody
can click it, and the install never finishes.

```yaml
hello:
  display_name: Hello
  version: 1.2.0
  check:
    registry:
      name: Hello
      version: 1.2.0
  installer:
    type: exe
    location: packages/apps/hello/hello-1.2.0-x86_64-setup.exe
    hash: 65bf42b15a05b13197e4dd6cdf181e39f30d47feb2cb6cc929db21cd634cd36f
    arguments:
      - /S
      - /mode=per-machine
  uninstaller:
    type: ps1
    location: packages/apps/hello/uninstall-hello.ps1
    hash: 676dcb69da99728feb8af3231e863dbb9639dc09f409749a74dd5c08dc2fb809
```

- Install per machine. Set `install-mode = "per-machine"` in `[setup]`, or
  pass `/mode=per-machine`. embala's default is per user, and sofcat installs
  as SYSTEM, so a per-user install lands in the SYSTEM profile where no user
  finds it and `check.registry` does not look.
- A per-machine install goes to `C:\Program Files\<name>`, the package
  `name`, not the `display-name` the MSI uses. `/D=<dir>` picks another
  directory.
- `exe` items have no default success codes. Only exit code 0 succeeds unless
  the item lists `success_codes`.
- With the declarative `[setup]` fields, the installer writes an Add or
  remove programs entry named after `display-name`, so `check.registry` works
  as for the MSI. A raw Lua `script` writes that entry only if the script
  does. Check a file with `check.file` otherwise.

To remove the item, run the `uninstall.exe` the installer left in its install
directory. sofcat's `exe` uninstaller runs a file from the repository, and
that file is not in the repository, so use a small `ps1` uninstaller that
calls it:

```powershell
$uninstaller = Join-Path $env:ProgramFiles 'hello\uninstall.exe'
if (-not (Test-Path -LiteralPath $uninstaller)) { exit 0 }
$process = Start-Process -FilePath $uninstaller -ArgumentList '/S' -Wait -PassThru
exit $process.ExitCode
```

`Start-Process -Wait` matters. `uninstall.exe` is a GUI executable, and
PowerShell does not wait for one that it calls directly.

The [Setup-Exe page](https://github.com/hurricanehrndz/embala/wiki/Setup-Exe)
lists the flags, the install modes and what the uninstaller removes.
[Lua Scripting](https://github.com/hurricanehrndz/embala/wiki/Lua-Scripting)
covers install-time logic, and
[Porting from NSIS](https://github.com/hurricanehrndz/embala/wiki/Porting-from-NSIS)
maps an existing NSIS installer onto it.

## Nupkg items

A nupkg item installs an embala-built `.nupkg` by running the package's own
PowerShell scripts as SYSTEM. sofcat never runs `choco.exe`, and the machine
needs no Chocolatey.

```toml
[nupkg]
style = "plain"
scripts = "generate"
files = [{ src = "hello.exe", dest = "hello.exe" }]
```

- `scripts` is required, and it needs embala 0.10.0 or later. A package
  without it carries no install script, and sofcat fails it.
- `scripts = "generate"` writes an install and an uninstall script. The
  install copies the files to `C:\Program Files\<display-name> (nupkg)` and
  appends that directory to the machine PATH. A table,
  `scripts = { install = "...", uninstall = "..." }`, packs your own scripts.
- `style = "plain"` builds a package that `choco install` refuses, which
  suits a package meant only for sofcat. `style = "embedded"` with `scripts`
  works under both.
- `style = "download"` does not work. Its script calls Chocolatey commands,
  and sofcat provides none.

The catalog item needs a `hash` and, with no `check` block, a `package_id`
equal to the `name` in `embala.toml`:

```yaml
hello:
  display_name: Hello
  version: 1.2.0
  installer:
    type: nupkg
    location: packages/apps/hello/hello-1.2.0.nupkg
    hash: 3f1c9a7e52b84d06a1e9c3b7d25f8a64e0b1c7d93a5f2e86b4d0c1a9e7f35b28
    package_id: hello
  uninstaller:
    type: nupkg
    location: packages/apps/hello/hello-1.2.0.nupkg
    hash: 3f1c9a7e52b84d06a1e9c3b7d25f8a64e0b1c7d93a5f2e86b4d0c1a9e7f35b28
```

sofcat keeps a copy of each package it installs and reads the item's status
from that copy. [Nupkg items](/guides/nupkg-items/) covers the kept copy, the
order the scripts run in and the move from Chocolatey. On the embala side,
the `scripts` and `plain` keys are in the README under
[nupkg install scripts and shims](https://github.com/hurricanehrndz/embala#nupkg-install-scripts-and-shims).
The wiki's [Nupkg page](https://github.com/hurricanehrndz/embala/wiki/Nupkg)
describes the package as Chocolatey installs it.

## Apps that must be closed

An installer that replaces files an open app holds can fail or leave the app
half updated. List those apps under `blocking_apps`, by process image name
(case is ignored and `.exe` is optional):

```yaml
hello:
  blocking_apps:
    - hello
```

While any of them is running, sofcat skips the item's install or removal and
tries again on the next run, never closing the app itself. An item that
depends on it waits too. In the storefront the item reads "Waiting: close
hello to continue" with a **Close hello and continue** button. The button asks
the user's own open windows of those apps to close, as their close button
would, so an app with unsaved work can ask to save or refuse. Once none is
running, within 10 seconds, the storefront asks again; otherwise it names the
apps still open for the user to close. It never force quits an app, and it
cannot close another signed-in user's.

## Signing

embala signs the `.msi` and the `setup.exe` when `embala.toml` has a `[sign]`
section, and never a `.nupkg`. See
[Code Signing](https://github.com/hurricanehrndz/embala/wiki/Code-Signing).
sofcat does not check signatures. It checks each download against the
catalog's `hash`.

## Zip-only builds

A [zip-only build](/zip-items/building/#zip-only-builds) has no command
installers and rejects `msi`, `exe`, `ps1` and `nupkg` items.
