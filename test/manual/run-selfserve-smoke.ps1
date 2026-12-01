<#
.SYNOPSIS
Self-serve end-to-end smoke test for SofCat (Workstream C).

.DESCRIPTION
Drives the running SofCat service over the named pipe (via `sofcat.exe -S ...`)
against the selfserve fixture set and asserts the reconciling-run behavior on
disk: default_installs assertion, authorized install, write-time authorization,
deselect -> uninstall with prune, the once-only default state machine, and
installable_condition with an admin condition script.

Run AFTER bootstrap-vm.ps1 has installed and started the service against
-Manifest selfserve_manifest -Catalogs selfserve_catalog.

Exits non-zero on the first failed assertion; prints each step.
PowerShell 5.1 compatible.
#>

[CmdletBinding()]
param(
    [string]$SofCat   = "$env:ProgramFiles\SofCat\sofcat.exe",
    [string]$Config    = "$env:ProgramData\SofCat\config.yaml",
    # The data directory (app_data_path), beside config.yaml.
    [string]$DataDir   = "$env:ProgramData\SofCat\Data",
    [string]$SelfServe = "$env:ProgramData\SofCat\Data\service-manifest.yaml",
    [string]$MarkerDir = "C:\ProgramData\sofcat-c-smoke",
    [int]$TimeoutSec   = 120
)

$ErrorActionPreference = "Stop"
$stepNum = 0

function Write-Step {
    param([string]$Message)
    $script:stepNum++
    Write-Host ("[{0}] {1}" -f $script:stepNum, $Message) -ForegroundColor Cyan
}

function Fail {
    param([string]$Message)
    Write-Host "ASSERTION FAILED: $Message" -ForegroundColor Red
    exit 1
}

# Invoke-SofCat runs a service command. Returns @{Code=<int>; Out=<string[]>}.
# By default a non-zero exit is a hard failure; pass -AllowFail to inspect it.
function Invoke-SofCat {
    param([string]$Spec, [switch]$AllowFail)
    # 2>&1 turns native stderr lines into ErrorRecords; with EAP=Stop that
    # becomes a terminating NativeCommandError. Relax EAP around the call so
    # stderr flows into $out as strings and we still check $LASTEXITCODE.
    $savedEAP = $ErrorActionPreference
    $ErrorActionPreference = "Continue"
    try {
        $out = & $SofCat -c $Config -S $Spec 2>&1
    } finally {
        $ErrorActionPreference = $savedEAP
    }
    $code = $LASTEXITCODE
    $lines = @($out | ForEach-Object { "$_" })
    Write-Host ("    sofcat -S {0} (exit {1})" -f $Spec, $code) -ForegroundColor DarkGray
    $lines | ForEach-Object { Write-Host "      $_" -ForegroundColor DarkGray }
    if (-not $AllowFail -and $code -ne 0) {
        Fail "sofcat -S $Spec exited $code"
    }
    return @{ Code = $code; Out = $lines }
}

# Get-YamlList parses a top-level YAML sequence value ("key:\n  - a\n  - b").
# Good enough for the flat self-serve manifest; returns @() when absent.
function Get-YamlList {
    param([string]$Path, [string]$Key)
    if (-not (Test-Path $Path)) { return @() }
    $items = @()
    $inKey = $false
    foreach ($raw in Get-Content -LiteralPath $Path) {
        if ($raw -match '^\s*#') { continue }
        if ($raw -match "^${Key}:\s*(.*)$") {
            $inKey = $true
            $inline = $Matches[1].Trim()
            if ($inline -and $inline -ne '[]') {
                # inline flow list e.g. key: [a, b]
                $inline.Trim('[',']').Split(',') | ForEach-Object {
                    $v = $_.Trim(); if ($v) { $items += $v }
                }
                $inKey = $false
            }
            continue
        }
        if ($inKey) {
            if ($raw -match '^\s*-\s*(.+?)\s*$') {
                $items += $Matches[1].Trim()
            } elseif ($raw -match '^\S') {
                # next top-level key ends the sequence
                $inKey = $false
            }
        }
    }
    return @($items)
}

function Wait-For {
    param([ScriptBlock]$Condition, [string]$Description)
    $deadline = (Get-Date).AddSeconds($TimeoutSec)
    while ((Get-Date) -lt $deadline) {
        if (& $Condition) { return }
        Start-Sleep -Seconds 3
    }
    Fail "timed out after ${TimeoutSec}s waiting for: $Description"
}

function Stop-Notepad {
    Wait-For {
        Stop-Process -Name notepad -Force -ErrorAction SilentlyContinue
        -not (Get-Process -Name notepad -ErrorAction SilentlyContinue)
    } "notepad to stop"
}

$optionalTxt = Join-Path $MarkerDir "optional.txt"
$defaultTxt  = Join-Path $MarkerDir "default.txt"

# --- Step 1: the service startup run asserts the default -> default.txt appears
Write-Step "Waiting for the default install (default.txt) from the startup run"
Wait-For { Test-Path $defaultTxt } "default.txt to exist"
Write-Host "    default.txt present" -ForegroundColor Green

# --- Step 2: DemoDefault recorded in both managed_installs and default_installs
Write-Step "Self-serve manifest records DemoDefault in managed_installs and default_installs"
if ((Get-YamlList $SelfServe "managed_installs") -notcontains "DemoDefault") {
    Fail "DemoDefault missing from managed_installs"
}
if ((Get-YamlList $SelfServe "default_installs") -notcontains "DemoDefault") {
    Fail "DemoDefault missing from default_installs"
}
Write-Host "    DemoDefault recorded in both lists" -ForegroundColor Green

# --- Step 3: ListOptionalInstalls offers DemoOptional
Write-Step "ListOptionalInstalls lists DemoOptional"
$list = Invoke-SofCat "ListOptionalInstalls"
if (-not ($list.Out -match "DemoOptional")) {
    Fail "DemoOptional not listed by ListOptionalInstalls"
}
Write-Host "    DemoOptional offered" -ForegroundColor Green

# --- Step 4: InstallItem:DemoOptional -> optional.txt appears
Write-Step "InstallItem:DemoOptional installs the marker (optional.txt)"
Invoke-SofCat "InstallItem:DemoOptional" | Out-Null
Wait-For { Test-Path $optionalTxt } "optional.txt to exist after InstallItem"
Write-Host "    optional.txt present" -ForegroundColor Green

# --- Step 5: InstallItem for an unavailable name is rejected, file unchanged
Write-Step "InstallItem:NotARealItem is rejected and leaves the manifest unchanged"
$before = (Get-Content -LiteralPath $SelfServe -Raw)
$bad = Invoke-SofCat "InstallItem:NotARealItem" -AllowFail
if ($bad.Code -eq 0) {
    Fail "InstallItem:NotARealItem unexpectedly succeeded"
}
$badText = $bad.Out -join "`n"
if ($badText -notmatch 'NotARealItem' -or $badText -notmatch 'not available for self-service') {
    Fail "InstallItem:NotARealItem did not report the service rejection: $badText"
}
$after = (Get-Content -LiteralPath $SelfServe -Raw)
if ($before -ne $after) {
    Fail "self-serve manifest changed after a rejected InstallItem"
}
Write-Host "    rejected and manifest unchanged" -ForegroundColor Green

# --- Step 6: RemoveItem:DemoOptional -> optional.txt gone, uninstalls pruned empty
Write-Step "RemoveItem:DemoOptional uninstalls the marker and prunes managed_uninstalls"
Invoke-SofCat "RemoveItem:DemoOptional" | Out-Null
Wait-For { -not (Test-Path $optionalTxt) } "optional.txt to be removed"
Wait-For { (Get-YamlList $SelfServe "managed_uninstalls").Count -eq 0 } "managed_uninstalls to be pruned empty"
Write-Host "    optional.txt gone and managed_uninstalls pruned" -ForegroundColor Green

# --- Step 7: once-only default -- a removed default does not re-assert
Write-Step "RemoveItem:DemoDefault, then a later run must NOT re-assert the default"
Invoke-SofCat "RemoveItem:DemoDefault" | Out-Null
Wait-For { -not (Test-Path $defaultTxt) } "default.txt to be removed"
# InstallItem:DemoOptional triggers another full run.
Invoke-SofCat "InstallItem:DemoOptional" | Out-Null
Wait-For { Test-Path $optionalTxt } "optional.txt to reappear (run happened)"
if (Test-Path $defaultTxt) {
    Fail "default.txt reappeared -- a user-removed default was re-asserted"
}
if ((Get-YamlList $SelfServe "default_installs") -notcontains "DemoDefault") {
    Fail "DemoDefault dropped from the default_installs record"
}
Write-Host "    default stayed removed and is still recorded (once-only)" -ForegroundColor Green

$blockedTxt = Join-Path $MarkerDir "blocked.txt"
# inventory.json sits in the data directory, so -DataDir also targets a rebrand.
$inventoryPath = Join-Path $DataDir "inventory.json"

# Inventory-Defers returns $true when inventory.json lists $Item in
# ManagedInstalls with status "deferred". The inventory is rewritten at the end
# of every run.
function Inventory-Defers {
    param([string]$Item)
    if (-not (Test-Path $inventoryPath)) { return $false }
    try {
        $inventory = Get-Content -LiteralPath $inventoryPath -Raw | ConvertFrom-Json
    } catch {
        return $false
    }
    $items = $inventory.ManagedInstalls
    if (-not $items) { return $false }
    return @($items | Where-Object { $_.name -eq $Item -and $_.status -eq "deferred" }).Count -gt 0
}

# --- Step 8: a running blocking app defers the install (never killed)
Write-Step "InstallItem:DemoBlocked with notepad running is deferred, not installed"
if (Test-Path $blockedTxt) { Remove-Item -LiteralPath $blockedTxt -Force }
Start-Process notepad | Out-Null
Invoke-SofCat "InstallItem:DemoBlocked" | Out-Null
Wait-For { Inventory-Defers "DemoBlocked" } "inventory.json to list DemoBlocked as deferred"
if (Test-Path $blockedTxt) {
    Fail "blocked.txt was created while notepad was running (item not deferred)"
}
Write-Host "    DemoBlocked deferred and blocked.txt absent" -ForegroundColor Green

# --- Step 9: with the blocker gone, the next run installs (retry works)
Write-Step "Stop notepad, InstallItem:DemoBlocked now installs (blocked.txt appears)"
Stop-Notepad
Invoke-SofCat "InstallItem:DemoBlocked" | Out-Null
Wait-For { Test-Path $blockedTxt } "blocked.txt to appear after the blocker stopped"
Write-Host "    blocked.txt present after retry" -ForegroundColor Green

$optionalUpdateTxt = Join-Path $MarkerDir "optional-update.txt"

# --- Step 10: update_for -- installing a referent rides its updater along
# Earlier runs predate this feature, so the updater may never have been pulled
# in. InstallItem:DemoOptional is idempotent -- it triggers a run that installs
# both the referent (optional.txt) and its updater (optional-update.txt).
Write-Step "InstallItem:DemoOptional rides DemoUpdater along (optional-update.txt appears)"
Invoke-SofCat "InstallItem:DemoOptional" | Out-Null
Wait-For { Test-Path $optionalTxt } "optional.txt to exist"
Wait-For { Test-Path $optionalUpdateTxt } "optional-update.txt to exist (updater rode along)"
Write-Host "    optional.txt and optional-update.txt both present" -ForegroundColor Green

# --- Step 11: removal coupling -- removing the referent removes its updater
Write-Step "RemoveItem:DemoOptional removes both markers (removal coupling)"
Invoke-SofCat "RemoveItem:DemoOptional" | Out-Null
Wait-For { -not (Test-Path $optionalTxt) } "optional.txt to be removed"
Wait-For { -not (Test-Path $optionalUpdateTxt) } "optional-update.txt to be removed (coupled)"
Wait-For { (Get-YamlList $SelfServe "managed_uninstalls").Count -eq 0 } "managed_uninstalls to be pruned empty"
Write-Host "    both markers gone and managed_uninstalls pruned" -ForegroundColor Green

# --- Honest pipe surface helpers (P6) -----------------------------------------

# Get-OptionalItem returns the parsed JSON object for one item from
# ListOptionalInstalls (the client now prints one compact JSON object per item).
function Get-OptionalItem {
    param([string]$Name)
    $res = Invoke-SofCat "ListOptionalInstalls"
    foreach ($l in $res.Out) {
        $t = "$l".Trim()
        if (-not $t.StartsWith('{')) { continue }
        try { $obj = $t | ConvertFrom-Json } catch { continue }
        if ($obj.itemName -eq $Name) { return $obj }
    }
    return $null
}

# Parse-OperationId pulls the operationId the service returned for an accepted
# InstallItem/RemoveItem command ("operationId: <id>").
function Parse-OperationId {
    param([string[]]$Lines)
    foreach ($l in $Lines) {
        if ("$l" -match 'operationId:\s*(\S+)') { return $Matches[1] }
    }
    return $null
}

# Stream-OperationEvents streams an operation to completion and returns every
# parsed status record printed by the CLI as a JSON line.
function Stream-OperationEvents {
    param([string]$OpId)
    $res = Invoke-SofCat "StreamOperationStatus:$OpId"
    $events = @()
    foreach ($l in $res.Out) {
        $t = "$l".Trim()
        if (-not $t.StartsWith('{')) { continue }
        try { $ev = $t | ConvertFrom-Json } catch { continue }
        if ($ev.operationId -eq $OpId -and $ev.state) {
            # Every JSON-RPC status record carries a numeric seq; a record
            # without one means a stale, pre-JSON-RPC sofcat.exe was staged.
            if (-not ($ev.seq -is [int] -or $ev.seq -is [long])) {
                Fail "status record has no numeric seq (stale sofcat.exe staged?): $t"
            }
            $events += $ev
        }
    }
    return $events
}

function Get-TerminalEvent {
    param([object[]]$Events)
    $terminal = $null
    foreach ($ev in $Events) {
        if (@('Succeeded','Failed','Deferred','Canceled') -contains $ev.state) { $terminal = $ev }
    }
    return $terminal
}

function Stream-TerminalEvent {
    param([string]$OpId)
    return (Get-TerminalEvent -Events @(Stream-OperationEvents -OpId $OpId))
}

function Assert-DemoOptionalProgress {
    param([object[]]$Events, [string]$ActionState)
    if ($Events.Count -eq 0) { Fail "no stream events received for DemoOptional" }

    $previous = $null
    foreach ($ev in $Events) {
        if (-not $ev.itemName -or -not $ev.displayName) {
            Fail "stream event missing item identity: $($ev | ConvertTo-Json -Compress)"
        }
        # Only a measured record carries a percent; one without it is no reset.
        if ($null -eq $ev.progressPercent) { continue }
        if ($null -ne $previous -and
            $ev.itemName -eq $previous.itemName -and
            [int]$ev.progressPercent -lt [int]$previous.progressPercent) {
            Fail "progress reset within item '$($ev.itemName)': $($previous.progressPercent) -> $($ev.progressPercent)"
        }
        $previous = $ev
    }

    foreach ($name in @('DemoOptional','DemoUpdater')) {
        $itemEvents = @($Events | Where-Object { $_.itemName -eq $name })
        if ($itemEvents.Count -eq 0) { Fail "$name was not distinguishable in the stream" }
        foreach ($state in @('Downloading', $ActionState, 'ItemCompleted')) {
            if (@($itemEvents | Where-Object { $_.state -eq $state }).Count -eq 0) {
                Fail "$name stream missing mapped state $state"
            }
        }
    }

    $terminal = Get-TerminalEvent -Events $Events
    if (-not $terminal) { Fail "DemoOptional stream had no terminal event" }
    if ($terminal.state -ne 'Succeeded') { Fail "DemoOptional terminal state was '$($terminal.state)', expected Succeeded" }
    if ($terminal.itemName -ne 'DemoOptional') { Fail "terminal item was '$($terminal.itemName)', expected DemoOptional" }
}

# --- Step 12: honest ListOptionalInstalls -- metadata + real status
Write-Step "ListOptionalInstalls carries DemoOptional R8 metadata and an honest status"
# Step 11 removed optional.txt, so the honest status must be NotInstalled.
$demo = Get-OptionalItem "DemoOptional"
if (-not $demo) { Fail "DemoOptional not present in ListOptionalInstalls payload" }
if ($demo.description -ne "A self-service optional install used by the Workstream C smoke test") {
    Fail "DemoOptional description mismatch: '$($demo.description)'"
}
if ($demo.category -ne "Smoke")   { Fail "DemoOptional category mismatch: '$($demo.category)'" }
if ($demo.developer -ne "SofCat") { Fail "DemoOptional developer mismatch: '$($demo.developer)'" }
$expectStatus = if (Test-Path $optionalTxt) { "Installed" } else { "NotInstalled" }
if ($demo.status -ne $expectStatus) {
    Fail "DemoOptional status '$($demo.status)' does not match marker state (expected $expectStatus)"
}
Write-Host "    DemoOptional metadata present and status=$($demo.status) matches disk" -ForegroundColor Green

# The list call fetched the fixture icon into the service's cache, and
# GetItemIcon hands it over: icons/demo-optional.png, a PNG of 8629 bytes.
if ($demo.iconHash -ne "2c062eb741de425d77d7cec2f43a5dab0518295ea286df8115b6743cc60f29f5") { Fail "DemoOptional iconHash mismatch: '$($demo.iconHash)'" }
$icon = (Invoke-SofCat "GetItemIcon:demo-optional.png").Out | Where-Object { $_ -like "{*" } | Select-Object -First 1 | ConvertFrom-Json
if ($icon.mime -ne "image/png" -or $icon.bytes -ne 8629) { Fail "GetItemIcon returned '$($icon.mime)', $($icon.bytes) bytes" }
$noIcon = (Invoke-SofCat "GetItemIcon:../config.yaml").Out | Where-Object { $_ -like "{*" } | Select-Object -First 1 | ConvertFrom-Json
if ($noIcon.mime -ne "" -or $noIcon.bytes -ne 0) { Fail "GetItemIcon served a file outside the icon cache" }
Write-Host "    DemoOptional icon cached and served" -ForegroundColor Green

# --- Step 13: honest terminal event for a failing install
Write-Step "InstallItem:DemoFailing then StreamOperationStatus reports terminal Failed/item_failed"
$installOut = Invoke-SofCat "InstallItem:DemoFailing"
$opId = Parse-OperationId $installOut.Out
if (-not $opId) { Fail "no operationId returned for InstallItem:DemoFailing" }
$terminal = Stream-TerminalEvent $opId
if (-not $terminal)                        { Fail "no terminal event received for DemoFailing" }
if ($terminal.state -ne "Failed")          { Fail "expected terminal Failed, got '$($terminal.state)'" }
if ($terminal.errorCode -ne "item_failed") { Fail "expected errorCode item_failed, got '$($terminal.errorCode)'" }
Write-Host "    DemoFailing terminal event Failed/item_failed" -ForegroundColor Green

# --- Step 14: honest terminal event for a deferred install
Write-Step "notepad running + InstallItem:DemoBlocked then stream reports terminal Deferred"
# blocked.txt exists from step 9; delete it so the install is actually needed and
# the blocking gate fires (an already-satisfied item is never deferred).
if (Test-Path $blockedTxt) { Remove-Item -LiteralPath $blockedTxt -Force }
Start-Process notepad | Out-Null
try {
    $installOut = Invoke-SofCat "InstallItem:DemoBlocked"
    $opId = Parse-OperationId $installOut.Out
    if (-not $opId) { Fail "no operationId returned for InstallItem:DemoBlocked" }
    $terminal = Stream-TerminalEvent $opId
    if (-not $terminal)                 { Fail "no terminal event received for DemoBlocked" }
    if ($terminal.state -ne "Deferred") { Fail "expected terminal Deferred, got '$($terminal.state)'" }
    # The storefront offers to close exactly these apps, so they must arrive as data.
    if (-not (@($terminal.blockingApps) -match '^notepad')) {
        Fail "expected blockingApps to name notepad, got '$(@($terminal.blockingApps) -join ', ')'"
    }
} finally {
    Stop-Notepad
}
Write-Host "    DemoBlocked terminal event Deferred" -ForegroundColor Green

# --- Step 15: full regression -- re-verify the still-standing invariants on the
# final code. Defaults are once-only (cannot be reset in-script), so this replays
# the round-trips that remain repeatable rather than resetting markers.
Write-Step "Regression: self-serve manifest shape is Munki's three sorted lists"
$installs = Get-YamlList $SelfServe "managed_installs"
$sortedInstalls = @($installs | Sort-Object)
if (-not ($installs -join ',').Equals(($sortedInstalls -join ','))) {
    Fail "managed_installs is not sorted: $($installs -join ', ')"
}
if ((Get-YamlList $SelfServe "default_installs") -notcontains "DemoDefault") {
    Fail "default_installs record lost DemoDefault"
}
Write-Host "    manifest shape intact (sorted installs, defaults recorded)" -ForegroundColor Green

Write-Step "Regression: ListOptionalInstalls still lists DemoOptional with metadata"
$demo = Get-OptionalItem "DemoOptional"
if (-not $demo -or $demo.developer -ne "SofCat") { Fail "DemoOptional metadata regression" }
Write-Host "    DemoOptional still listed with metadata" -ForegroundColor Green

Write-Step "Regression: DemoOptional install/remove streams real item progress incl updater coupling"
$installOut = Invoke-SofCat "InstallItem:DemoOptional"
$opId = Parse-OperationId $installOut.Out
if (-not $opId) { Fail "no operationId returned for InstallItem:DemoOptional" }
$installEvents = @(Stream-OperationEvents $opId)
Assert-DemoOptionalProgress -Events $installEvents -ActionState "Installing"
Wait-For { Test-Path $optionalTxt } "optional.txt to exist"
Wait-For { Test-Path $optionalUpdateTxt } "optional-update.txt to exist (updater rode along)"

$removeOut = Invoke-SofCat "RemoveItem:DemoOptional"
$opId = Parse-OperationId $removeOut.Out
if (-not $opId) { Fail "no operationId returned for RemoveItem:DemoOptional" }
$removeEvents = @(Stream-OperationEvents $opId)
Assert-DemoOptionalProgress -Events $removeEvents -ActionState "Removing"
Wait-For { -not (Test-Path $optionalTxt) } "optional.txt to be removed"
Wait-For { -not (Test-Path $optionalUpdateTxt) } "optional-update.txt to be removed (coupled)"
Wait-For { (Get-YamlList $SelfServe "managed_uninstalls").Count -eq 0 } "managed_uninstalls to be pruned empty"
Write-Host "    DemoOptional item progress + updater coupling + prune OK" -ForegroundColor Green

Write-Step "Regression: DemoBlocked defer-then-retry round-trip"
if (Test-Path $blockedTxt) { Remove-Item -LiteralPath $blockedTxt -Force }
Start-Process notepad | Out-Null
Invoke-SofCat "InstallItem:DemoBlocked" | Out-Null
Wait-For { Inventory-Defers "DemoBlocked" } "inventory.json to list DemoBlocked as deferred"
if (Test-Path $blockedTxt) { Fail "blocked.txt created while notepad running" }
Stop-Notepad
Invoke-SofCat "InstallItem:DemoBlocked" | Out-Null
Wait-For { Test-Path $blockedTxt } "blocked.txt to appear after the blocker stopped"
Write-Host "    DemoBlocked defer-then-retry OK" -ForegroundColor Green

# --- installable_condition -------------------------------------------------------

$labTxt = Join-Path $MarkerDir "lab.txt"
# The admin conditions folder sits in the data directory, like inventory.json.
$conditionsDir = Join-Path $DataDir "conditions"
$conditionScript = Join-Path $conditionsDir "10-smoke.ps1"

# Invoke-Run triggers a full run with an idempotent request (DemoBlocked is
# installed by now) and waits for it to end. A run refreshes the admin facts;
# a list call reuses the last run's.
function Invoke-Run {
    $out = Invoke-SofCat "InstallItem:DemoBlocked"
    $opId = Parse-OperationId $out.Out
    if (-not $opId) { Fail "no operationId returned for InstallItem:DemoBlocked" }
    $terminal = Stream-TerminalEvent $opId
    if (-not $terminal -or $terminal.state -ne "Succeeded") {
        Fail "run for InstallItem:DemoBlocked did not succeed: $($terminal | ConvertTo-Json -Compress)"
    }
}

function Read-Inventory {
    return (Get-Content -LiteralPath $inventoryPath -Raw | ConvertFrom-Json)
}

Write-Step "installable_condition: items whose condition is false are not offered"
if (Test-Path $conditionScript) { Remove-Item -LiteralPath $conditionScript -Force }
Invoke-Run
foreach ($name in @('DemoNotHere', 'DemoLabOnly')) {
    if (Get-OptionalItem $name) { Fail "$name is offered although its installable_condition is false" }
}
$bad = Invoke-SofCat "InstallItem:DemoLabOnly" -AllowFail
if ($bad.Code -eq 0 -or ($bad.Out -join "`n") -notmatch 'not available for self-service') {
    Fail "InstallItem:DemoLabOnly was not refused: $($bad.Out -join ' ')"
}
$inventory = Read-Inventory
foreach ($fact in @('hostname', 'arch', 'os_version', 'os_build', 'os_edition', 'machine_type', 'engine_version')) {
    if ($null -eq $inventory.Conditions.$fact) { Fail "inventory Conditions lacks built-in fact $fact" }
}
if ([int]$inventory.Conditions.os_build -lt 10240) { Fail "os_build is $($inventory.Conditions.os_build)" }
if (@($inventory.Warnings | Where-Object { $_ -match 'DemoNotHere' }).Count -gt 0) {
    Fail "an unchosen, not-installable optional install was warned about: $($inventory.Warnings -join '; ')"
}
Write-Host ("    hidden and refused; facts: arch={0} os_version={1} machine_type={2}" -f `
    $inventory.Conditions.arch, $inventory.Conditions.os_version, $inventory.Conditions.machine_type) -ForegroundColor Green

Write-Step "installable_condition: an admin condition script makes DemoLabOnly installable after the next run"
New-Item -ItemType Directory -Path $conditionsDir -Force | Out-Null
Set-Content -LiteralPath $conditionScript -Encoding ASCII -Value `
    '@{ sofcat_smoke_groups = @("e2e", "smoke"); hostname = "spoofed" } | ConvertTo-Json -Compress'
# The list reuses the last run's facts, so the script has not run yet.
if (Get-OptionalItem "DemoLabOnly") { Fail "DemoLabOnly offered before a run refreshed the admin facts" }
Invoke-Run
$lab = Get-OptionalItem "DemoLabOnly"
if (-not $lab) { Fail "DemoLabOnly not offered after the admin condition script ran" }
$inventory = Read-Inventory
if (@($inventory.Conditions.sofcat_smoke_groups) -notcontains "e2e") {
    Fail "inventory Conditions lacks the admin fact: $($inventory.Conditions | ConvertTo-Json -Compress)"
}
if ($inventory.Conditions.hostname -eq "spoofed") { Fail "an admin script overrode the built-in hostname fact" }
Invoke-SofCat "InstallItem:DemoLabOnly" | Out-Null
Wait-For { Test-Path $labTxt } "lab.txt to exist after InstallItem:DemoLabOnly"
Write-Host "    DemoLabOnly offered and installed; built-in hostname kept" -ForegroundColor Green

Write-Step "installable_condition: an item stays removable after its condition stops holding"
Remove-Item -LiteralPath $conditionScript -Force
Invoke-Run
if (Get-OptionalItem "DemoLabOnly") { Fail "DemoLabOnly still offered after the admin fact went away" }
if (-not (Test-Path $labTxt)) { Fail "lab.txt removed although nothing asked for it" }
Invoke-SofCat "RemoveItem:DemoLabOnly" | Out-Null
Wait-For { -not (Test-Path $labTxt) } "lab.txt to be removed"
Wait-For { (Get-YamlList $SelfServe "managed_uninstalls").Count -eq 0 } "managed_uninstalls to be pruned empty"
Write-Host "    DemoLabOnly left installed, then removed on request" -ForegroundColor Green

Write-Host ""
Write-Host "SELF-SERVE SMOKE PASSED" -ForegroundColor Green
exit 0
