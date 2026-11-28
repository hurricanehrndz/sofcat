<p align="center">
  <img alt="SofCat: a catalog for anything you can put on disk or run" src="assets/readme/banner.png" width="100%">
</p>

<p align="center">
  <a href="https://github.com/hurricanehrndz/sofcat/actions/workflows/checks.yml"><img alt="checks" src="https://github.com/hurricanehrndz/sofcat/actions/workflows/checks.yml/badge.svg?branch=main"></a>
  <a href="https://github.com/hurricanehrndz/sofcat/actions/workflows/go-test.yml"><img alt="go-test" src="https://github.com/hurricanehrndz/sofcat/actions/workflows/go-test.yml/badge.svg?branch=main"></a>
  <a href="https://github.com/hurricanehrndz/sofcat/actions/workflows/windows-integration-tests.yml"><img alt="Windows integration tests" src="https://github.com/hurricanehrndz/sofcat/actions/workflows/windows-integration-tests.yml/badge.svg?branch=main"></a>
  <a href="https://scorecard.dev/viewer/?uri=github.com/hurricanehrndz/sofcat"><img alt="OpenSSF Scorecard" src="https://api.scorecard.dev/projects/github.com/hurricanehrndz/sofcat/badge"></a>
  <a href="https://github.com/hurricanehrndz/sofcat/releases"><img alt="Latest release" src="https://img.shields.io/github/v/release/hurricanehrndz/sofcat?sort=semver"></a>
  <a href="LICENSE"><img alt="License: Apache-2.0" src="https://img.shields.io/github/license/hurricanehrndz/sofcat"></a>
</p>

SofCat is a catalog for anything you can put on disk or run: installers,
packages, scripts, AI skills. You publish manifests and catalogs on any web
server. An agent on each machine keeps the required items in place, and a
self-service app, branded as your own, lets people add the optional ones
without admin rights.

It started as a fork of [Gorilla](https://github.com/1dustindavis/gorilla) and
keeps the [Munki](https://github.com/munki/munki) model: a manifest says what a
machine gets, catalogs say what exists, and both are plain YAML.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="assets/readme/storefront-dark.png">
  <img alt="The SofCat self-service app listing available software with Install, Cancel and Remove actions" src="assets/readme/storefront-light.png">
</picture>

## Where it stands

| | Today | Planned |
| --- | --- | --- |
| Agent | Windows service, macOS launchd daemon | Linux |
| Item types | `.msi`, `.msix`, `.exe`, `.ps1`, `.nupkg` (runs the package's own scripts, see [Nupkg items](https://sofcat.app/guides/nupkg-items/)), zip items (directory trees, from wallpapers to AI skills and plugins) | Files and scripts on any platform, native packages |
| Self-service app | Windows, macOS | Linux |
| `makecatalogs` | Linux, macOS, Windows | |

What already works:

- **Self-service for standard users.** Browse, install, remove and cancel,
  with per-item progress and an Activity log. The app talks to the agent over
  a local named pipe, so nobody needs to elevate.
- **Your branding.** Set the storefront's title, logo, accent colour, banner,
  navigation and item views with MDM or Group Policy managed settings or
  `config.yaml`, with no rebuild. To ship it under your own name, icon,
  service and installer, build a rebrand. See
  [Customization](https://sofcat.app/customization/overview/).
- **Inventory for osquery.** Every run writes a Munki-compatible
  `inventory.json`. See [osquery inventory](https://sofcat.app/guides/osquery-inventory/).
- **Installable conditions.** An item can require an architecture, Windows
  build, model or a fact your own scripts provide, as with Munki's
  `installable_condition`. See [Installable conditions](https://sofcat.app/guides/conditions/).
- **AI categories.** `makecatalogs` can categorize new items with a model
  behind OpenRouter, a Cloudflare AI Gateway or LiteLLM. See
  [AI categories](https://sofcat.app/guides/ai-categories/).
- **Zip items.** Package directory trees, from wallpapers to AI skills, as deterministic
  zips with `makecatalogs`. On Windows a per-user helper
  (`<slug>-useragent.exe`, started at logon and on every plan change) places them in each user's
  profile. See [Zip items](https://sofcat.app/zip-items/overview/).
- **macOS.** A launchd daemon and a self-service app bundle, installed by the
  `.pkg` from `just pkg`, with the same features.
- **Zip-only brands.** `INSTALLERS=zip` in a brand compiles out the command
  installers. See [examples/brand/README.md](examples/brand/README.md).
- **`makecatalogs` anywhere.** Build catalogs on any OS, so your repo's CI
  never needs a Windows runner.

## How it works

```mermaid
flowchart LR
  repo["Web server<br/>manifests, catalogs, items"] -->|HTTPS| agent["sofcat agent<br/>runs as SYSTEM"]
  agent -->|installs, runs, removes| pc["Each machine"]
  ui["Self-service app<br/>your branding"] <-->|local pipe| agent
```

## Quick start on Windows

1. Download `sofcat-<version>-x86_64-setup.exe` from the
   [download page](https://sofcat.app/download/) and install it:

   ```powershell
   .\sofcat-<version>-x86_64-setup.exe /S
   ```

   The installer puts the three executables in `C:\Program Files\SofCat`,
   registers and starts the `sofcat` service, adds a Start-menu shortcut to
   the app and an Add or remove programs entry, and registers the per-user
   helper to run at logon. It ships no config. SofCat never writes under
   `C:\Program Files`: its config, its `Data` directory and any placement of
   its own live under `C:\ProgramData\SofCat`. `"C:\Program
   Files\SofCat\uninstall.exe" /S` removes all of it and leaves
   `C:\ProgramData\SofCat` alone.

2. Write `C:\ProgramData\SofCat\config.yaml` and point it at your repo:

   ```yaml
   url: https://example.com/sofcat/
   manifest: example_manifest
   catalogs:
     - example_catalog
   ```

3. `Restart-Service sofcat`.

[examples/](examples/) has an annotated config, catalog, manifest and
package-info file. [Data directory](https://sofcat.app/reference/data-directory/) explains
what lives in `C:\ProgramData\SofCat` and who can write to it.

Release builds are signed; see [Code signing](https://sofcat.app/reference/code-signing/).
For macOS, see [Install on macOS](https://sofcat.app/getting-started/#install-on-macos).

## Build catalogs with makecatalogs

`makecatalogs` compiles a repo's `packages-info/*.yaml` into
`catalogs/<catalog>.yaml`, like Munki's tool of the same name. It is a
standalone pure-Go binary and reads no SofCat config.

```sh
makecatalogs [--check] <repo_path>
```

- Without `--check` it replaces `<repo_path>/catalogs/`. It skips a
  package-info file with no `catalog`, a catalog name containing a path, or
  one that differs from another only by case, and warns. A duplicate item
  name within a catalog warns, and the later file wins. If nothing is left to
  write it fails and leaves `catalogs/` alone. It ignores dotfiles such as
  `._foo.yaml`. When the repo has fact scripts under `conditions/darwin` or
  `conditions/windows`, it also writes their index, `catalogs/conditions.yaml`,
  which devices sync them from.
- `--check` validates the repo, prints what it would write, and writes
  nothing. It fails on those warnings too, and on a stale
  `catalogs/conditions.yaml`, which makes it a good pull-request gate for a
  package repo.
- Exit codes are `0` for success, `1` for any error (or any problem under
  `--check`) and `2` for a usage error.
- `makecatalogs import <repo_path> <installer>` adds an `.msi`, `.exe`,
  `.ps1`, `.msix` or `.nupkg` to a repo, like Munki's `munkiimport`. It
  copies the file under `packages/apps/<name>/` and writes its
  `packages-info/<name>.yaml` with the hash and version, reading a nupkg's
  nuspec for them. See
  [Windows packages](https://sofcat.app/guides/windows-packages/#add-it-to-the-repository).
- `makecatalogs build <source> -o <out>` builds a whole repo, zip items
  included, from item files and trees, then compiles and checks it. See
  [Building zip items](https://sofcat.app/zip-items/building/).

Releases publish `makecatalogs-<os>-<arch>.tar.gz` (`.zip` for Windows) for
Linux, macOS and Windows on amd64 and arm64, each holding one binary named
`makecatalogs`. See
[examples/example_package-info.yaml](examples/example_package-info.yaml).

A config that still sets the retired `repo_path` key keeps loading.

## Build from source

You need Go, Node and [`just`](https://github.com/casey/just), at the versions
`mise.toml` pins. [mise](https://mise.jdx.dev) installs all three plus the lint
and format tools:

```sh
mise install
just dev-setup   # frontend deps and the pre-commit hook
just build       # build/sofcat.exe, sofcat-ui.exe and sofcat-useragent.exe
just setup       # build/sofcat-<version>-x86_64-setup.exe
```

With mise activated in your shell, entering the repo loads the toolchain. On
Linux with nix, mise also loads `flake.nix` through `nix-env.sh`; the flake only
adds the GTK 4/WebKitGTK 6.0 libraries the UI package
links against for native Linux builds and tests; on other distros install
those from the package manager.

On a Mac, `just build-macos` builds the CLI, the per-user helper and `build/<Name>.app` (cgo, so
the Xcode command line tools) and `just pkg` wraps them in an unsigned `.pkg`.

All three Windows executables are pure Go with no cgo, so they cross-compile from
Linux or macOS. `just setup` uses [embala](https://github.com/hurricanehrndz/embala), so
the installer builds there too. More in [Developer notes](https://sofcat.app/contributing/dev/) and
[ui/README.md](ui/README.md).

## Contributing

Pull requests are welcome. Before you open one, run:

```sh
just fmt-check
just lint
just test
just ui-lint ui-test   # if you touched ui/
```

To try the whole thing on a fresh Windows VM, start with
[test/manual/README.md](test/manual/README.md).

## Credits

SofCat is a fork of [Gorilla](https://github.com/1dustindavis/gorilla) by
Dustin Davis and borrows its model from [Munki](https://github.com/munki/munki).
Licensed under [Apache-2.0](LICENSE).
