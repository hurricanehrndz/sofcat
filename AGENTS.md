# AGENTS.md

Guidance for coding agents working in this repository.

## Scope

- Applies to the entire repository unless a deeper `AGENTS.md` overrides it.

## Project Context

- Project: `sofcat` (Windows-focused application/package management tool in Go).
- Main entrypoint: `./cmd/sofcat`.
- SofCat deploys to Windows and macOS. Windows is first-class (SYSTEM service plus named pipe); macOS is a launchd daemon plus an app bundle.
- CI runs in GitHub Actions and primarily targets Windows (`windows-latest`) to match deployment expectations.
- Development often happens on macOS: keep macOS build/test/dev workflows working where practical, but do not add major complexity solely to preserve parity.
- Where appropriate, macOS/non-Windows stub or no-op behavior is acceptable if it keeps development workflows usable.

## Preferred Workflow

1. Read relevant package(s) before editing.
2. Make minimal, focused changes.
3. Run broad local validation with `just test` (tests are fast/lightweight in this repo).
4. Keep changes ready for PR review (clear commits, no unrelated edits).
5. For each task, create and use a new branch named `agent/<task-slug>` (do not work on `main`).
6. Before any commit, verify the current branch was created by this agent for this task; if not, stop and create a new `agent/<task-slug>` branch.
7. Do not commit to or push a branch you did not create unless explicitly asked to.

## Build & Test Commands

- Helpful just recipes (`just` alone lists them all):
  - `just build`
  - `just test`
  - `just ui-lint`
  - `just ui-test`
  - `just site-screenshots`: rebuild the demo and recapture the Customization pages' light and dark screenshots (`site/scripts/screenshots.mjs`); needs a Chromium (`CHROMIUM=...`)
  - `just clean`
  - `just bootstrap`
  - `just bootstrap-run`
  - `just test-zip-only`: Go tests under the `zip_only` tag
  - `just bootstrap-tapas`: build the Tapas Test zip-item fixture brand and repository for a Windows VM
  - `just bootstrap-tapas-macos`: the same for a Mac, with a `.pkg` and config
  - `just bootstrap-harness-macos`: the harness fixture repository for a Mac, with the Tapas Test `.pkg` and config
  - `just bootstrap-nupkg`: build `sofcat.exe` and an embala-built nupkg repository for the nupkg smoke on a Windows VM
  - `just build-macos`: build the CLI, the per-user helper and `.app` for the host Mac
  - `just pkg`: wrap those into an unsigned `.pkg`
  - `just archive-windows`, `just archive-macos`, `just makecatalogs-archives`: the release archives (`.zip` for Windows, `.tar.gz` for macOS and Linux); `archive-macos` follows `pkg`

`just build-macos`, `just pkg`, `just archive-macos`, `just bootstrap-tapas-macos`
and `just bootstrap-harness-macos` run only on macOS.

Prefer `just test` as the default local validation step, even for small changes.
When changes include SofCat UI code, run `just ui-lint` and `just ui-test`.
When changes span Go service/CLI and UI protocol layers, run `just test`, `just ui-lint`, and `just ui-test`.

`just build` produces the three raw Windows executables, all pure Go,
cross-built (`GOOS=windows GOARCH=amd64 CGO_ENABLED=0`) and stripped
(`-ldflags "-s -w"`): `build/sofcat.exe`, the windows-GUI storefront
`build/sofcat-ui.exe`
(`go build -tags production -ldflags "-s -w -H windowsgui" ./ui`) and the
per-user helper `build/sofcat-useragent.exe` (`cmd/sofcat-useragent`, also
`-H windowsgui`, no Wails).
`just setup` wraps them in embala's `setup.exe` (`installer/embala.toml`,
`install.lua` and `uninstall.lua`, embala 0.15.0); it builds on Linux. The
installer copies them into `C:\Program Files\SofCat`, adds the Start-menu
shortcut and the Add or remove programs entry, then runs
`sofcat.exe -serviceinstall`, which registers and starts the service (like
`-servicestart`, it returns once the service reports running, fails as soon
as it stops and gives up after 30 s of starting) and
writes the HKLM `Run` value `<slug>-user-sync` that starts the per-user
helper, `<slug>-useragent.exe`, at logon. The service also starts the helper
in every signed-in session whenever the user-placement plan changes. Its
`uninstall.exe` runs `sofcat.exe -serviceremove`, which stops and deletes
the service, removes the value and ends any running helper and storefront
(an open storefront window closes, even under `/S`), then reverses the
copies. sofcat owns both on every platform, so
the installer scripts only call it. `setup.exe /S` and `uninstall.exe /S` are
the unattended forms. Over an existing install, `setup.exe` upgrades in place:
after the wizard (if any) it runs the installed `sofcat.exe -serviceremove`,
then the fresh-install steps, with `-c` and the config path the service was
registered with. The service comes back Automatic and LocalSystem, whatever
they were changed to, and the same version again restarts it (a repair).
An error rolls back the files and the Add or remove programs entry, and
reinstalls the previous service with that config path, except when a
handle to it (the Services console) left it marked for deletion: then there
is no service until that handle closes, and the next `setup.exe` installs
afresh over the old files; a stop timeout leaves it registered, perhaps
stopped, until a reboot. It refuses a `<slug>` service that runs another
binary or whose command line is not the form `-serviceinstall` writes
(`"<exe>" -c <config> -service`, each path quoted when it has a space), a
config that `<exe> -c <config> -servicestatus` cannot read or parse, a
newer installed version (the Add or remove programs
`DisplayVersion`) and a `/D=` directory other than the installed one, so an
install made with `/D=` is not upgraded in place. A `<slug>` service whose
installed `sofcat.exe` is missing is deleted with `sc.exe` and installed
afresh.
The four `-service*` management commands log each step to stderr and to the
Windows Application log under the source `<slug>`, which `-serviceinstall`
registers and nothing removes
(`site/src/content/docs/reference/event-log.md`); the running service logs
to `sofcat.log` only.
With `SIGN_CMD` set (environment or `just SIGN_CMD=... setup`), `build` runs
it on the three executables, `makecatalogs` on its two Windows ones and `setup` has embala run it on `setup.exe` and the
uninstaller stub (`site/src/content/docs/reference/code-signing.md`); unset,
nothing is signed.
Everything the service writes lives under `C:\ProgramData\SofCat`, as under
`/Library/Application Support/<Name>` on a Mac: `config.yaml`, the `Data`
directory (the default `app_data_path`, SYSTEM and Administrators only
except `Data\user-artifacts`, which Users read) and any placement of its own
(`site/src/content/docs/reference/data-directory.md`).
A brand with `INSTALLERS=zip` in its `brand.env` adds the `zip_only` tag to all
three binaries, which compiles out the command installers (`pkg/installer/installer_command.go`
and `nupkg*.go` versus `installer_zip_only.go`); catalog scripts
(`pkg/status/status_script.go`, `pkg/installer/script.go`) are in every build.
Test that set with `just test-zip-only` and
`golangci-lint run --build-tags zip_only ./...`.

On a Mac, `just build-macos` builds the CLI and the per-user helper for the
host architecture (`build/<slug>`, cgo for the System keychain, and
`build/<slug>-useragent`, pure Go) and
the UI as `build/<Name>.app` (cgo, so the Xcode command line tools), and
`just pkg` has embala wrap them with the launchd plists (the
`[[pkg.component]]` tables in `installer/embala.toml`) into
`build/<slug>-<version>.pkg`, unsigned by default. With `CODESIGN_IDENTITY` set,
`build-macos` codesigns the CLI, the helper and the app (hardened runtime; `-` is
ad-hoc), with `PRODUCTSIGN_IDENTITY` set `pkg` signs the product archive, and
with `NOTARIZE=1` plus `NOTARY_AUTH=api-key`, `NOTARY_API_KEY_PATH`,
`NOTARY_API_KEY_ID` and `NOTARY_API_ISSUER_ID` it runs `just notarize` on it
(`site/src/content/docs/reference/code-signing.md`). It installs the app in `/Applications`,
the CLI and the helper in `/Library/Application Support/<Name>/bin/`, the
plist, labelled with the brand's `IDENTIFIER`, in `/Library/LaunchDaemons`
and the helper's LaunchAgent, `<IDENTIFIER>.useragent`, in
`/Library/LaunchAgents`; its postinstall script bootstraps the daemon.
launchd runs the helper at each GUI login, and the daemon kickstarts it (or
bootstraps it) in every signed-in user's session when the user-placement plan
changes; `-serviceremove` boots it out of them, deletes its plist and quits
an open storefront app. The daemon reads
`/Library/Application Support/<Name>/config.yaml`, keeps its state in the
root-only `.../<Name>/Data` (0700) and serves
`/var/run/<slug>/<slug>-service.sock`. The service and `-serviceinstall` make
the config root-owned and 0600, since it can hold `auth_pass`.
`<slug> -serviceinstall|-servicestart|-servicestop|-serviceremove` drive
`launchctl` as the SCM actions do on Windows.

The darwin lint from Linux is `GOOS=darwin golangci-lint run ./pkg/... ./cmd/...`:
`GOOS=darwin golangci-lint run ./...` cannot typecheck `ui/` there, because
Wails needs cgo on macOS. On the Mac itself, `just lint` covers the whole tree.

## Code Style

- Use idiomatic Go and keep code gofmt-clean.
- Prefer small, explicit functions over broad refactors.
- Preserve existing package boundaries (`cmd/`, `pkg/`, `test/`, `installer/`).
- Keep SofCat UI code and related docs under `ui/` unless there is a clear reason to place files elsewhere.
- Do not add new dependencies unless necessary, and explicitly call out/review any dependency additions in the PR.

## Windows & Integration Notes

- Be careful with path handling, newlines, and shell behavior differences.
- Changes that affect service behavior should include/adjust tests in `pkg/service` and `cmd/sofcat` when appropriate.
- When changing Windows named-pipe/service code paths, add or update Windows-only tests (`//go:build windows`) and validate on a Windows VM.
- Keep diagnostics pragmatic: prefer debug-level logging or explicit debug toggles over always-on high-volume tracing.
- Manual/integration helpers live under:
  - `test/integration/`
  - `test/manual/`

## Config & Examples

- If behavior/config changes, update examples and tests together:
  - `examples/example_config.yaml`
  - `examples/example_catalog.yaml`
  - `examples/example_manifest.yaml`
  - `examples/example_package-info.yaml`
- For UI protocol/data shape changes, keep the JSON contract aligned with the YAML model represented in:
  - `examples/example_manifest.yaml`
  - `examples/example_package-info.yaml`

## UI & Protocol Notes

- SofCat UI is a Wails v3 application (`package main` in `ui/`) inside
  this repository's root Go module. Its frontend is vanilla TypeScript + Vite.
- Local tooling prerequisites: `mise install` (see `mise.toml`) supplies Go, Node 24,
  `just` and the lint and format tools. No other SDK is needed; the shipped Windows
  binary is a pure-Go cross-build. Native Linux builds of `ui/` need GTK 4 and
  WebKitGTK 6.0; on nix, mise sources `nix-env.sh`, which loads `flake.nix` for
  exactly those, and the toolchain stays in mise.
- Generated Wails TypeScript bindings under `ui/frontend/bindings/` are
  committed and must never be hand-edited. Regenerate them from `ui/` with
  the pinned command and commit the result:

      go run github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0 generate bindings -clean -ts -noevents -d frontend/bindings .

  `just ui-lint` fails when the committed tree and a fresh generation differ.
- The service speaks JSON-RPC 2.0 (newline-delimited, one request per connection, plus
  the `streamOperationStatus` notification stream and the one `runResult`
  notification that ends a `run` request); the contract is the "Protocol"
  section of `ui/ARCHITECTURE.md`. Only `pkg/service/transport_*.go` is per
  platform, so keep protocol and runner code portable and its tests running on Linux.
- Keep `cmd/sofcat` service-message commands updated in lockstep with SofCat UI protocol changes for testing/debugging.
- `ListOptionalInstalls` should return JSON-safe subset DTOs, not full internal item objects.
- The bound Wails surface is exactly eight methods, `ListOptionalInstalls`, `InstallItem`,
  `RemoveItem`, `WatchOperation`, `GetBranding`, `CancelOperation`, `GetItemIcon`, and
  `CloseBlockingApps` (local to the UI process, no service call), and one
  `sofcat:operation-status` event; the service's `getServiceInfo` and `run` are not bound.
  Progress percentages are per item, not aggregate; only `Succeeded`, `Failed`,
  `Deferred`, and `Canceled` end an operation, and
  `Canceled` comes from the service (`canceledBy: "service"`) or the user (`"user"`).

## Real Windows Validation Loop

Automated checks do not cover the visible UI. For service/UI changes, validate on
a Windows VM against the real SYSTEM service.

**If `AGENTS.local.md` exists at the repository root, read it before any VM
validation.** It is gitignored and describes this machine's test rig: which VM
to use and the exact commands for each step below.

1. Start from a clean VM. `just bootstrap <url the VM can reach>`
   builds the binaries and the fixture assets. Serve them with
   `./build/manual-test-server -root build/manual-test/server-root -addr <addr>`.
2. Copy `build/manual-test/vm/bootstrap-vm.ps1`, `test/manual/run-selfserve-smoke.ps1`
   and `test/manual/launch-wails-ui.ps1` to the VM, then run
   `bootstrap-vm.ps1 -BaseUrl <url> -Manifest selfserve_manifest -Catalogs selfserve_catalog -InstallService -StartService -NoPause`
   as an administrator.
3. Machine-assertable gate: `run-selfserve-smoke.ps1` must exit 0 and print
   `SELF-SERVE SMOKE PASSED`.
4. Visible gate: run `launch-wails-ui.ps1` in the logged-on user's desktop session
   with a standard (non-elevated) token, so `sofcat-ui.exe` runs as the standard
   user. It writes a ready marker under `C:\sofcat-test\`, so create that
   directory first. Screenshot the desktop to judge the Home, progress, terminal,
   Activity and offline-cache states.
5. Clean up afterwards: stop the local test server and anything that exposes it
   to the VM, and remove temporary scheduled tasks.

Zip items (placements, receipts, scope exit) have their own loop on the Tapas
Test fixture brand (`test/manual/fixtures/tapas/`). Start from a clean VM, run
`just bootstrap-tapas <url>`, and serve `build/manual-test/tapas/server-root`.
Copy `build/manual-test/tapas/vm/bootstrap-vm.ps1` and
`test/manual/run-tapas-smoke.ps1` to the VM. As an administrator, run
`bootstrap-vm.ps1 -BaseUrl <url> -Slug tapas-test -ProductName "Tapas Test" -Manifest tapas_manifest -Catalogs tapas -InstallService -StartService -NoPause`,
then `run-tapas-smoke.ps1`. The gate is exit 0 and `TAPAS SMOKE PASSED`.
Then run the authorization check from the host:
`test/manual/run-tapas-authz.sh -v <VM>` drives `test/manual/run-tapas-authz.ps1`
step by step through `rig ps`, as the administrator's SSH session and as a
second SSH session signed in as the rig's standard user (`rig ps --as std`),
and must exit 0 and print `TAPAS AUTHZ PASSED` (the guest log is
`C:\sofcat-test\tapas-authz.log`).
Then copy `test/manual/run-tapas-user-sync.ps1` and run it as the logged-on
standard user (`rig run-it --wait test/manual/run-tapas-user-sync.ps1`; create
`C:\sofcat-test\` first): it runs `tapas-test-useragent.exe` and must
print `TAPAS USER SYNC PASSED` (its log is `C:\sofcat-test\tapas-user-sync.log`).
For the logon path, install the branded installer
(`just brand=test/manual/fixtures/tapas/brand setup`) on a clean VM and write
its config, confirm the HKLM `...\CurrentVersion\Run` value
`tapas-test-user-sync`, wait for the startup run to stage the archive and
store the plan, then reboot (the VM autologs on at boot; a plain sign-out does
not log back in) and check the skill appears without opening the storefront.
`uninstall.exe /S` must remove the value and the service. It leaves
`C:\ProgramData\<Name>` alone, the staged archives in `Data\user-artifacts`
included, as it leaves the config and the `<slug>` event source; remove the
whole directory by hand for a clean slate. Its steps, the ended agents
included, are in the Application log:
`Get-WinEvent -FilterHashtable @{LogName='Application'; ProviderName='<slug>'}`.

Nupkg items (`site/src/content/docs/guides/nupkg-items.md`) have their own
loop, on a clean VM with no Chocolatey. `just bootstrap-nupkg` builds
`build/sofcat.exe` and, with embala 0.15.0 from mise, plain-style packages
`sofcat-nupkg-smoke` 1.0.0 and 2.0.0 (`scripts = "generate"`) and
`sofcat-nupkg-bad` 1.0.0, whose install script calls an unknown command,
into a repository at
`build/manual-test/nupkg/server-root` (`test/manual/build-nupkg-repo.sh`).
Serve it on `127.0.0.1:8080` and tunnel that port into the VM. `rig put`
`build/sofcat.exe` and `test/manual/run-nupkg-smoke.ps1` (both land in
`C:\rig`), then `rig ps test/manual/run-nupkg-smoke.ps1` with no arguments.
It writes its own configs, runs `sofcat.exe -config` as SYSTEM through a
temporary `rig-sofcat-nupkg-smoke` scheduled task for the install, update,
uninstall and bad manifests, and must exit 0 and print `NUPKG SMOKE PASSED`
(its log is `C:\sofcat-test\nupkg-smoke.log`). Its last step, informational
only, logs whether plain `-File` would also have failed the bad script.

To validate the installer instead of the raw executables: `just setup`, `rig
put` `build/sofcat-<version>-x86_64-setup.exe` and
`test/manual/install-setup.ps1` on the VM, then run
`install-setup.ps1 -Setup <path to setup.exe>` under `rig ps` (it runs
`setup.exe /S`, waits for it, since the stub is a GUI executable, and exits
with its code). The service starts with no config. Write
`C:\ProgramData\SofCat\config.yaml` (url, manifest, catalogs),
`Restart-Service sofcat`, then run the two gates above; the service keeps its
state in `C:\ProgramData\SofCat\Data`. `install-setup.ps1 -Uninstall` runs
`"C:\Program Files\SofCat\uninstall.exe" /S` the same way; it must remove
the service, the `Run` value, the shortcut, the Add or remove programs entry
and `C:\Program Files\SofCat`, and leave `C:\ProgramData\SofCat` alone.

Upgrade gate: take the latest released `setup.exe` as the old installer and
build two newer ones from the tree (`just version=v<new> setup`, then
`just version=v<newer> setup`; `version` defaults to `git describe`), `rig
put` all three and `test/manual/run-setup-upgrade.ps1`, then on a clean VM,
elevated, run
`run-setup-upgrade.ps1 -OldSetup <released> -NewSetup <new> -NewerSetup <newer>`
(`-ProductName`, `-Slug` and `-Identifier` for a brand). It covers a foreign
`<slug>` service, a failed upgrade that must roll back to the old version, the
upgrade from the release (both on a service registered with a custom `-c`
config path, which must survive), a repair, the newer upgrade, a service
command line with an extra argument refused, an invalid custom config
refused, a downgrade the version
rule refuses (new over newer), the old release refused and the uninstall
after them, and
must exit 0 and print `SETUP UPGRADE PASSED` (its log is
`C:\sofcat-test\setup-upgrade.log`).

## macOS Validation Loop

The macOS twin of the Tapas loop runs on the `mac1` rig (`macos-test-rig`
skill; see `AGENTS.local.md`). The smoke needs root, and the rig has
passwordless sudo.

1. Sync the working tree to `~/src/sofcat` on the Mac (a tarball of the
   checkout without `.git`, `build` and `node_modules`), and `mise install`
   there once.
2. `just bootstrap-tapas-macos` (default base URL `http://127.0.0.1:8080/`)
   runs `just brand=test/manual/fixtures/tapas/brand build-macos pkg`, lays out
   the fixture repository in `build/manual-test/tapas/server-root` and writes
   `build/manual-test/tapas/mac/config.yaml`.
3. Serve it on the Mac:
   `./build/manual-test-server -root build/manual-test/tapas/server-root -addr 127.0.0.1:8080`.
4. Install and configure:
   `sudo installer -pkg build/tapas-test-<version>.pkg -target /`, then
   `sudo install -m 600 -o root -g wheel build/manual-test/tapas/mac/config.yaml "/Library/Application Support/Tapas Test/config.yaml"`
   and `sudo launchctl kickstart -k system/ca.hrndz.tapas-test`.
5. Gate: `sudo test/manual/run-tapas-smoke.sh` must exit 0 and print
   `TAPAS SMOKE PASSED`. It adds `SOFCAT_TEST_MUNKI_REPORT` to the daemon's
   plist, so the real Munki report is never touched, and removes it again at
   the end; a failed run leaves it there until the pkg is reinstalled. That
   variable is a test hook read from the service's own environment, which
   only root can set (launchd's root-owned plist); nothing else honours it.
   It needs a user signed in to the GUI (the rig's SSH user is): it checks
   that the daemon starts the per-user helper's LaunchAgent for them, by
   bootstrap first and by kickstart on a later plan change. It also seeds
   `~/.agents/tapas-claude/settings.json` with the user's own keys and checks
   that the helper's `add_if_absent` merge adds and removes only its own.
   Then, as that user (not root), `test/manual/run-tapas-user-sync.sh` must
   exit 0 and print `TAPAS USER SYNC PASSED`: it runs the installed helper
   and checks `tapas-user-plugin` under `~/.agents/tapas-plugins` and its
   receipt under `~/Library/Application Support/Tapas Test/receipts`, then
   deletes a key sofcat merged into `~/.agents/tapas-claude/settings.json` and
   checks the next run adds it back.
6. Visible gate: open `/Applications/Tapas Test.app` as the logged-on user and
   screenshot it (`mac show`, or VNC if the capture shows only wallpaper).
7. Clean up: stop the test server, then
   `sudo "/Library/Application Support/Tapas Test/bin/tapas-test" -serviceremove`
   (it also boots the helper's LaunchAgent out, deletes its plist and quits
   the open app)
   and remove `/Applications/Tapas Test.app`,
   `/Library/Application Support/Tapas Test` and
   `/Library/Application Support/tapas-test-*`, and, as the user,
   `~/.agents/tapas-plugins`, `~/.agents/tapas-claude` (the merge file the
   smoke seeds) and `~/Library/Application Support/Tapas Test`.
   Run the root removal through
   `sudo sh -c '...'`: the login shell over SSH is zsh, which aborts the
   whole command when a glob such as `tapas-test-*` matches nothing, and a
   smoke on the leftovers fails at step 8 with "not a clean Mac?".

## Harness Validation Loop

The harness fixture (`test/manual/fixtures/harness/`) writes the machine-wide
config files of Claude Code and Codex as placement files whose templates are
named by `template_file`. It runs on the Tapas Test brand, on the same rig as
the macOS loop, starting from a Mac without the brand installed.

**The smoke writes the real harness config paths:**
`/Library/Application Support/ClaudeCode/managed-settings.json`,
`/etc/codex/config.toml` and `/etc/codex/managed_config.toml`. It saves any
file already there and its exit trap puts them back, pass or fail. The trap
leaves the daemon stopped, because a later run would rewrite or remove the
restored files, so do step 5 before the Mac restarts. Do not kickstart the
daemon with the harness config yourself, for the same reason.

1. `just bootstrap-harness-macos` builds the Tapas Test `.pkg`, lays out the
   fixture repository in `build/manual-test/harness/server-root` and writes
   `build/manual-test/harness/mac/config.yaml`. Its arguments are a fixture
   directory (default the generic one) and a base URL (default
   `http://127.0.0.1:8080/`). A fixture directory holds `placements.yaml`,
   `templates/`, `manifests/` (`harness_manifest` and
   `harness_empty_manifest`), `items/` (each item's placements on one line,
   `placements: [...]`, which the smoke reads), `item-trees/<item_name>/`,
   `conditions/darwin/` and
   `cases/<case>/` with an optional `facts.json` and the expected files under
   `expected/`, mirrored by absolute path, and `empty/` in the same form for
   the run under `harness_empty_manifest`: its `expected/` holds only the
   files that stay without items, those of a placement with no `paths`. The
   generic fixture's Claude Code placement is one; its Codex placement holds
   the `codex-models` item.
2. Serve it on the Mac:
   `./build/manual-test-server -root build/manual-test/harness/server-root -addr 127.0.0.1:8080`.
3. Install and configure, without a kickstart:
   `sudo installer -pkg build/tapas-test-<version>.pkg -target /`, then
   `sudo install -m 600 -o root -g wheel build/manual-test/harness/mac/config.yaml "/Library/Application Support/Tapas Test/config.yaml"`.
4. Gate: `sudo test/manual/run-harness-smoke.sh [fixture-dir]` must exit 0 and
   print `HARNESS SMOKE PASSED`. The repository delivers the fixture's
   condition scripts, and the smoke checks the daemon synced them. For each
   case it provides the facts, restarts the daemon and compares
   what its startup run wrote with the expected files (`.json` parsed, others
   byte for byte), owner `root:wheel` and mode 0644, and the placed item trees
   with the fixture's by hash. Last it switches the daemon to
   `harness_empty_manifest` with the facts of `empty/` and checks that the
   files under `empty/expected` remain as there and every other file is gone.
5. Clean up as in step 7 of the macOS loop: stop the test server, run
   `-serviceremove` and remove the brand's directories.

`go test ./pkg/placement -run Fixture` renders the generic fixture's templates
with each case's facts, and those of `empty/`, on any host and compares the
expected files byte for byte, and `just _harness-repo` builds and checks the repository without a Mac.

## Diagnostics

- For diagnostics policy, behavior, and implementation guidance, follow:
  - `ui/ARCHITECTURE.md`
  - `ui/README.md`

## PR Expectations

- Keep PRs focused and explain user-visible behavior changes clearly.
- Call out risks and platform impact (especially Windows).
- Do not include unrelated formatting-only churn.
- After pushing a new branch, open a PR targeting `main`.
- Keep PR title and summary brief but descriptive, and ensure the summary covers all branch changes relative to `main`.
- Only push/open PR for the `agent/<task-slug>` branch created for the current task.

## Safety Rules

- Avoid destructive git commands unless explicitly requested.
- Never remove or overwrite user-authored changes outside the task scope.
- If you encounter unexpected repo state, stop and ask before proceeding.
