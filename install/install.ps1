# Charter installer for Windows: checks the machine, installs WSL 2 and Docker Desktop when they are missing,
# writes .env with generated secrets, asks for your model provider and starts the released images. Run it again to upgrade.
#
#   irm https://charterhq.io/install.ps1 | iex
#   & ([scriptblock]::Create((irm https://charterhq.io/install.ps1))) -Yes -Port 8090
#
# Env: CHARTER_DIR (charter in your profile), CHARTER_PORT (8080), CHARTER_VERSION (latest release), CHARTER_YES=1,
#      CHARTER_MODEL_URL, CHARTER_MODEL_KEY, CHARTER_MODEL (the provider, asked otherwise),
#      CHARTER_COMPOSE_FILE (a local compose file, for testing a branch).
# It sends nothing about you or the machine anywhere.
# ASCII only: irm decodes a response without a charset as Latin-1.
param(
  [switch]$Yes,
  [string]$Dir,
  [int]$Port,
  [string]$Version,
  [switch]$HideToken
)

$ErrorActionPreference = 'Stop'
# Invoke-WebRequest in PowerShell 5.1 is many times slower with the progress bar on.
$ProgressPreference = 'SilentlyContinue'
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

$Repo = 'charterhq/charter'
$InstallLine = 'irm https://charterhq.io/install.ps1 | iex'
$MinMemGB = 4
$MinDiskMB = 2048
$DockerBin = Join-Path $env:ProgramFiles 'Docker\Docker\resources\bin'
$DockerDesktop = Join-Path $env:ProgramFiles 'Docker\Docker\Docker Desktop.exe'
$DockerDocs = 'https://docs.docker.com/desktop/setup/install/windows-install/'

if ($env:CHARTER_YES -eq '1') { $Yes = $true }
$ShowToken = -not $HideToken
if (-not $Dir) { $Dir = if ($env:CHARTER_DIR) { $env:CHARTER_DIR } else { Join-Path $env:USERPROFILE 'charter' } }
if (-not $Port -and $env:CHARTER_PORT) { $Port = [int]$env:CHARTER_PORT }
if (-not $Version) { $Version = if ($env:CHARTER_VERSION) { $env:CHARTER_VERSION } else { 'latest' } }
$Version = $Version -replace '^v', ''
$Dir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($Dir).TrimEnd('\')
$EnvFile = Join-Path $Dir '.env'
$Upgrade = $false
$NeedsRestart = $false
$FreshDocker = $false

function Say([string]$Text) { Write-Host $Text }
function Step([string]$Text) { Write-Host ''; Write-Host "==> $Text" -ForegroundColor Cyan }
# Throws instead of exit: under irm | iex, exit would close the user's PowerShell window.
function Fail([string]$Text) { throw $Text }
function Test-Command([string]$Name) { [bool](Get-Command $Name -ErrorAction SilentlyContinue) }

# Native stderr turns into a terminating error under Stop in PowerShell 5.1.
function Test-Native {
  param([Parameter(ValueFromRemainingArguments = $true)][string[]]$Command)
  $ErrorActionPreference = 'Continue'
  $rest = @($Command | Select-Object -Skip 1)
  & $Command[0] @rest *> $null
  $LASTEXITCODE -eq 0
}

function Read-Consent([string]$Question) {
  if ($Yes) { return $true }
  (Read-Host "$Question [y/N]") -match '^(y|yes)$'
}

# Letters and digits only: the passwords go into addresses of the database.
function New-Secret {
  $bytes = New-Object byte[] 24
  [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
  -join ($bytes | ForEach-Object { $_.ToString('x2') })
}

function Write-EnvFile([string[]]$Lines) {
  # No BOM: Compose would read it as part of the first variable name.
  [IO.File]::WriteAllText($EnvFile, ($Lines -join "`n") + "`n", (New-Object Text.UTF8Encoding $false))
}

# The value of a line of .env, without its quotes.
function Get-EnvValue([string]$Key) {
  $line = @([IO.File]::ReadAllLines($EnvFile) | Where-Object { $_.StartsWith("$Key=") }) | Select-Object -Last 1
  if (-not $line) { return '' }
  $line.Substring($Key.Length + 1) -replace "^'(.*)'`$", '$1'
}

# Sets KEY=VALUE in .env and keeps the other lines.
function Set-EnvValue([string]$Key, [string]$Value) {
  $done = $false
  $lines = foreach ($line in [IO.File]::ReadAllLines($EnvFile)) {
    if (-not $line.StartsWith("$Key=")) { $line }
    elseif (-not $done) { $done = $true; "$Key=$Value" }
  }
  if (-not $done) { $lines = @($lines) + "$Key=$Value" }
  Write-EnvFile $lines
}

function Remove-EnvValue([string]$Key) {
  Write-EnvFile @([IO.File]::ReadAllLines($EnvFile) | Where-Object { -not $_.StartsWith("$Key=") })
}

function Test-Machine {
  Step 'Checking this machine'
  $arch = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
  if ($arch -notin 'AMD64', 'ARM64') { Fail "$arch is not supported: the images are built for 64-bit x86 and ARM" }
  $build = [Environment]::OSVersion.Version.Build
  if ($build -lt 19041) { Fail "Windows build $build is too old for WSL 2; update to Windows 10 version 2004 or later" }

  # Firmware and the kernel keep a few hundred MB of a 4 GB machine.
  $memGB = [math]::Round((Get-CimInstance Win32_ComputerSystem).TotalPhysicalMemory / 1GB, 1)
  if ($memGB -lt $MinMemGB - 0.5) { Fail "Docker Desktop needs at least 4 GB of memory, this machine has $memGB GB" }

  $probe = $Dir
  while (-not (Test-Path $probe)) { $probe = Split-Path $probe -Parent }
  $diskMB = [math]::Floor((New-Object IO.DriveInfo ([IO.Path]::GetPathRoot($probe))).AvailableFreeSpace / 1MB)
  if ($diskMB -lt $MinDiskMB) { Fail "Charter needs 2 GB of free disk at $probe, there is $diskMB MB" }

  $old = 0
  $script:Upgrade = Test-Path $EnvFile
  if ($Upgrade) {
    if (-not (Get-EnvValue 'CHARTER_API_TOKENS')) { Fail "$Dir has an .env of another program; pick another folder with -Dir" }
    $old = [int](Get-EnvValue 'CHARTER_PORT')
    if (-not $Port) { $script:Port = $old }
  }
  if (-not $Port) { $script:Port = 8080 }
  if ($Port -ne $old -and (Get-NetTCPConnection -State Listen -LocalPort $Port -ErrorAction SilentlyContinue)) {
    Fail "port $Port is taken by another program; pick another one with -Port"
  }
  Say "OK: Windows build $build $arch, $memGB GB memory, $diskMB MB free disk, port $Port"
}

function Test-Virtualization {
  # With Hyper-V already running, the processor reports virtualization as off to the guest OS.
  if ((Get-CimInstance Win32_ComputerSystem).HypervisorPresent) { return }
  $cpu = Get-CimInstance Win32_Processor | Select-Object -First 1
  if (-not $cpu.VirtualizationFirmwareEnabled) {
    Fail 'virtualization is off in the firmware: turn on Intel VT-x or AMD-V in the BIOS or UEFI settings, then run the installer again'
  }
}

function Install-Wsl {
  if (-not (Read-Consent 'WSL 2 is not installed, and Docker Desktop needs it. Install it now (Windows asks for administrator rights)?')) {
    Fail "Charter runs in Docker Desktop, which needs WSL 2; install it with 'wsl --install' and run the installer again"
  }
  $process = Start-Process wsl.exe -ArgumentList '--install', '--no-distribution' -Verb RunAs -Wait -PassThru
  if ($process.ExitCode -ne 0) {
    Fail "wsl --install failed with code $($process.ExitCode); see https://learn.microsoft.com/windows/wsl/troubleshooting"
  }
  $script:NeedsRestart = $true
}

# On a new user profile winget is on the machine, but App Installer is not registered for that user yet.
function Register-Winget {
  if (Test-Command winget) { return }
  try { Add-AppxPackage -RegisterByFamilyName -MainPackage Microsoft.DesktopAppInstaller_8wekyb3d8bbwe -ErrorAction Stop }
  catch { Say "Could not register winget for this user: $($_.Exception.Message)" }
}

function Install-DockerDesktop {
  Register-Winget
  if (-not (Test-Command winget)) {
    Say "Docker Desktop is not installed and winget is missing. Install Docker Desktop from $DockerDocs"
    Fail 'Docker Desktop is required; run the installer again once it is installed'
  }
  Say 'Large companies need a Docker license for Docker Desktop; for others it is free.'
  if (-not (Read-Consent 'Docker Desktop is not installed. Install it with winget (Windows asks for administrator rights)?')) {
    Fail "Charter runs in Docker; install Docker Desktop and run the installer again: $DockerDocs"
  }
  Say 'Downloading and installing Docker Desktop (about 600 MB, usually 3 to 10 minutes)...'
  $ErrorActionPreference = 'Continue'
  # winget draws its progress bar in characters the console garbles; its log matters only on failure.
  $log = & winget install -e --id Docker.DockerDesktop --source winget --accept-package-agreements --accept-source-agreements `
    --disable-interactivity --override 'install --quiet --accept-license --backend=wsl-2' 2>&1
  $code = $LASTEXITCODE
  if ((Test-Path $DockerBin) -and -not (Test-Command docker)) { $env:Path = "$env:Path;$DockerBin" }
  if (-not (Test-Command docker)) {
    $log | Where-Object { "$_" -match '[A-Za-z]{3}' } | Select-Object -Last 15 | ForEach-Object { Say "  $_" }
    Fail "winget could not install Docker Desktop (code $code); install it by hand: $DockerDocs"
  }
  Say 'OK: Docker Desktop is installed'
  $script:FreshDocker = $true
}

function Wait-Docker {
  if (Test-Path $DockerDesktop) { Start-Process $DockerDesktop }
  if ($FreshDocker) {
    Say ''
    Say 'Docker Desktop starts for the first time and opens a few windows:'
    Say '  - "Welcome to Docker" asks you to sign in: press Skip, Charter needs no Docker account;'
    Say '  - "Welcome to Windows Subsystem for Linux": close it.'
    Say 'The installer goes on by itself once Docker is ready.'
    Say ''
  }
  Say 'Waiting for Docker Desktop to start (up to 3 minutes)...'
  for ($i = 0; $i -lt 90; $i++) {
    if (Test-Native docker info) { return }
    Start-Sleep -Seconds 2
  }
}

function Confirm-Docker {
  Step 'Checking Docker'
  # A Docker Desktop installed in this session is not on the PATH yet.
  if ((Test-Path $DockerBin) -and -not (Test-Command docker)) { $env:Path = "$env:Path;$DockerBin" }
  if (-not (Test-Command docker)) {
    Test-Virtualization
    if (-not (Test-Native wsl.exe '--status')) {
      Install-Wsl
      return
    }
    Install-DockerDesktop
  }
  if (-not (Test-Native docker info)) { Wait-Docker }
  if (-not (Test-Native docker info)) {
    Fail 'Docker Desktop does not answer; open it from the Start menu, wait for "Engine running" and run the installer again'
  }
  if (-not (Test-Native docker compose version)) { Fail "Docker Compose v2 is missing; update Docker Desktop: $DockerDocs" }
  # configs with their content in the compose file came with 2.23.1
  $compose = "$(& docker compose version --short)".Trim() -replace '^v', '' -replace '[^0-9.].*$', ''
  if ([version]$compose -lt [version]'2.23.1') { Fail "Docker Compose $compose is too old, 2.23.1 or newer is needed; update Docker Desktop: $DockerDocs" }
  Say "OK: $(& docker --version), Compose $compose"
}

# A stack of the same project started from another folder would be replaced, and its data with it.
function Assert-OneStack {
  $ErrorActionPreference = 'Continue'
  # {{.Labels}} has no quotes inside: PowerShell 5.1 drops inner quotes from native arguments.
  $all = & docker ps -a --filter 'label=com.docker.compose.project=charter' --format '{{.Labels}}' 2> $null
  foreach ($pair in ($all -split ',')) {
    if ($pair -like 'com.docker.compose.project.working_dir=*') {
      $other = $pair.Substring($pair.IndexOf('=') + 1).TrimEnd('\')
      if ($other -and $other -ne $Dir) { Fail "Charter already runs from $other; upgrade it there with -Dir $other" }
    }
  }
  if (-not $Upgrade -and (Test-Native docker volume inspect charter_postgres)) {
    Fail ("there is a database of an earlier Charter (Docker volume charter_postgres), and its passwords were in the .env that is gone.`n" +
      "Put that .env back into $Dir, or delete the data for good: docker volume rm charter_postgres")
  }
}

function Initialize-Folder {
  Assert-OneStack
  Step "Preparing $Dir"
  New-Item -ItemType Directory -Force -Path $Dir | Out-Null
  $target = Join-Path $Dir 'compose.yaml'
  if ($env:CHARTER_COMPOSE_FILE) {
    Copy-Item -Force $env:CHARTER_COMPOSE_FILE "$target.new"
  } else {
    $url = if ($Version -eq 'latest') { "https://github.com/$Repo/releases/latest/download/compose.release.yml" }
    else { "https://github.com/$Repo/releases/download/v$Version/compose.release.yml" }
    try { Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile "$target.new" } catch {
      Fail ("could not download ${url}: $($_.Exception.Message)`n" +
        'A release that came out minutes ago may still be on its way: try again a little later, or pick an earlier one with -Version')
    }
  }
  if (-not $Upgrade) {
    $owner = New-Secret
    $app = New-Secret
    Write-EnvFile @(
      '# Written by the Charter installer; it holds secrets. After a change: docker compose up -d',
      "CHARTER_PORT=$Port",
      "CHARTER_PUBLIC_URL=http://127.0.0.1:$Port/",
      '# the token to sign in with is the part after "admin:"',
      "CHARTER_API_TOKENS=admin:$(New-Secret)",
      'CHARTER_PLATFORM=admin',
      "CHARTER_DATABASE_URL=postgres://charter_app:$app@postgres:5432/charter?sslmode=disable",
      "CHARTER_MIGRATE_DATABASE_URL=postgres://charter:$owner@postgres:5432/charter?sslmode=disable",
      "POSTGRES_PASSWORD=$owner",
      "CHARTER_APP_PASSWORD=$app",
      'CHARTER_JOURNAL_RETENTION_DAYS=90',
      '# The model provider: an address with an OpenAI-compatible API, its key and the name of the model',
      'CHARTER_MODEL_URL=',
      'CHARTER_MODEL_KEY=',
      'CHARTER_MODEL='
    )
    Say 'Created .env with generated passwords and a sign-in token'
  } elseif ((Get-EnvValue 'CHARTER_PORT') -ne "$Port") {
    if ((Get-EnvValue 'CHARTER_PUBLIC_URL') -eq "http://127.0.0.1:$(Get-EnvValue 'CHARTER_PORT')/") {
      Set-EnvValue 'CHARTER_PUBLIC_URL' "http://127.0.0.1:$Port/"
    }
    Set-EnvValue 'CHARTER_PORT' "$Port"
  }
  # Where Charter is on this machine: it names the folder in the command that upgrades it.
  if ($Dir.Contains("'")) { Remove-EnvValue 'CHARTER_FOLDER' } else { Set-EnvValue 'CHARTER_FOLDER' "'$Dir'" }
  Move-Item -Force "$target.new" $target
}

# The key that encrypts the secrets kept in the database; without it nobody can save a key of a system in the UI.
# An installation that has one keeps it: with another key the saved secrets could not be read. Compose is asked and
# not .env alone, since the key may come from an override file.
function Add-SecretsKey {
  $ErrorActionPreference = 'Continue'
  Push-Location $Dir
  try {
    $settings = & docker compose config
    if ($LASTEXITCODE -ne 0) { Fail "Compose cannot read the settings in $Dir" }
  } finally { Pop-Location }
  if ($settings | Where-Object { $_ -match '^ *CHARTER_SECRETS_KEY(_FILE)?: *[^ ]' -and $_ -notmatch ': *""$' }) { return }
  $bytes = New-Object byte[] 32
  [Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($bytes)
  Set-EnvValue 'CHARTER_SECRETS_KEY' ([Convert]::ToBase64String($bytes))
  Say 'Added CHARTER_SECRETS_KEY to .env. Keep a copy of it: without it the secrets saved in Charter cannot be read.'
}

# In single quotes Compose takes a value as it is; without them it would replace a dollar sign.
function Set-ModelValue([string]$Key, [string]$Value) {
  if ($Value.Contains("'")) { Fail "$Key cannot hold a single quote" }
  Set-EnvValue $Key "'$Value'"
}

function Read-Hidden([string]$Question) {
  $secure = Read-Host $Question -AsSecureString
  $pointer = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($secure)
  try { [Runtime.InteropServices.Marshal]::PtrToStringBSTR($pointer) }
  finally { [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($pointer) }
}

function Select-Model {
  $url, $key, $model = "$env:CHARTER_MODEL_URL", "$env:CHARTER_MODEL_KEY", "$env:CHARTER_MODEL"
  if (-not "$url$key$model") {
    if ((Get-EnvValue 'CHARTER_MODEL_URL') -and (Get-EnvValue 'CHARTER_MODEL')) { return }
    if ($Yes) { return }
    Step 'Your model provider'
    Say 'Agents need a model with an OpenAI-compatible API. Press Enter at the address to do it later.'
    $url = (Read-Host 'Address, for example https://api.example.com/v1').Trim()
    if (-not $url) { return }
    $key = (Read-Hidden 'Key (not shown; Enter if the provider needs none)').Trim()
    $model = (Read-Host 'Model').Trim()
  }
  # inside the container this machine has another name
  $url = $url -replace '^(https?://)(localhost|127\.0\.0\.1)(?=[:/]|$)', '${1}host.docker.internal'
  if ($url) { Set-ModelValue 'CHARTER_MODEL_URL' $url }
  if ($model) { Set-ModelValue 'CHARTER_MODEL' $model }
  if ($key) { Set-ModelValue 'CHARTER_MODEL_KEY' $key }
  elseif (-not (Get-EnvValue 'CHARTER_MODEL_KEY')) { Set-ModelValue 'CHARTER_MODEL_KEY' 'none' }
}

function Start-Charter {
  Step 'Starting Charter'
  $ErrorActionPreference = 'Continue'
  Push-Location $Dir
  try {
    & docker compose up -d --remove-orphans --quiet-pull
    if ($LASTEXITCODE -ne 0) { Fail "Charter did not start; see the logs: cd $Dir; docker compose logs" }
  } finally { Pop-Location }
  Say "Waiting for Charter to answer on port $Port..."
  for ($i = 0; $i -lt 90; $i++) {
    try {
      Invoke-WebRequest -UseBasicParsing -TimeoutSec 5 -Uri "http://127.0.0.1:$Port/readyz" | Out-Null
      return
    } catch { Start-Sleep -Seconds 2 }
  }
  Fail "Charter did not start; see the logs: cd $Dir; docker compose logs"
}

function Show-Result {
  $match = Select-String -Path (Join-Path $Dir 'compose.yaml') -Pattern 'charterhq/charter:([^}]+)\}' | Select-Object -First 1
  $tag = if ($match) { $match.Matches[0].Groups[1].Value } else { '' }
  $address = "http://127.0.0.1:$Port/ui/"
  Step "Charter $tag is running"
  Write-Host ''
  Write-Host "  Open:   $address" -ForegroundColor Green
  if ($Upgrade) {
    Write-Host '  Sign in as before: agents, talks and settings are kept.' -ForegroundColor Green
  } elseif ($ShowToken) {
    Write-Host "  Token:  $((Get-EnvValue 'CHARTER_API_TOKENS') -replace '^admin:', '')" -ForegroundColor Green
  } else {
    Say "  Token:  in $EnvFile, the part of CHARTER_API_TOKENS after `"admin:`""
  }
  Write-Host ''
  if (-not (Get-EnvValue 'CHARTER_MODEL_URL') -or -not (Get-EnvValue 'CHARTER_MODEL')) {
    Say "No model yet: fill in CHARTER_MODEL_URL, CHARTER_MODEL_KEY and CHARTER_MODEL in $EnvFile,"
    Say "then: cd $Dir; docker compose up -d"
  } else {
    Say 'Press "Create an agent" and describe a job.'
  }
  Say ''
  Say "Folder:   $Dir (settings and the token are in .env)"
  Say "Logs:     cd $Dir; docker compose logs -f"
  Say 'Upgrade:  run this installer again'
  Say 'Guide:    https://docs.charterhq.io/'
  if (-not $Yes) { Start-Process $address }
}

function Install-Charter {
  Say 'Charter installer: checks this machine, installs WSL 2 and Docker Desktop if needed (after asking) and starts Charter.'
  Test-Machine
  Confirm-Docker
  if ($NeedsRestart) {
    Step 'Restart Windows'
    Say 'WSL 2 is installed, but Windows turns on its virtual machine platform only while it starts,'
    Say 'so Docker Desktop cannot run until you restart. After the restart, run the same line again'
    Say 'to install Docker Desktop and start Charter:'
    Say "  $InstallLine"
    if (-not $Yes -and (Read-Consent 'Restart now? Save your work in other programs first.')) { Restart-Computer }
    return
  }
  Initialize-Folder
  Add-SecretsKey
  Select-Model
  Start-Charter
  Show-Result
}

# Called on the last lines, so a download cut in the middle runs nothing.
try {
  Install-Charter
} catch {
  Write-Host ''
  Write-Host "Error: $($_.Exception.Message)" -ForegroundColor Red
}
