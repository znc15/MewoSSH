param(
    [ValidateSet("arm64", "arm", "amd64", "all")]
    [string]$Arch = "arm64",
    [string]$Out = "bin\android-dist",
    [switch]$DebugBuild,
    [switch]$RebuildWeb
)

$ErrorActionPreference = "Stop"
$repoRoot = Split-Path -Parent $PSScriptRoot
Set-Location $repoRoot

if ($RebuildWeb) {
    Push-Location "internal\ui\mobileapp\termweb"
    try {
        npm run build
        if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
    } finally {
        Pop-Location
    }
}

$mygoExe = (Get-Command mygo -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Source)
if (-not $mygoExe) {
    $gopath = (go env GOPATH).Trim()
    $candidate = Join-Path $gopath "bin\mygo.exe"
    if (Test-Path $candidate) { $mygoExe = $candidate }
}
if (-not $mygoExe) {
    throw "mygo CLI not found. Install it with: go install github.com/egoist/mygo/cmd/mygo@v0.11.1"
}

# Isolate a project-local GRADLE_USER_HOME that junctions existing user Gradle
# caches/wrapper and fixes upstream mygo@v0.11.1 Windows CMake backslash paths
# for native-sqlitecore without touching global user files or the Go module cache.
$gHome = Join-Path $repoRoot ".mygo\gradle-home"
$userGradle = Join-Path $env:USERPROFILE ".gradle"
New-Item -ItemType Directory -Force -Path (Join-Path $gHome "init.d") | Out-Null
foreach ($sub in @("caches", "wrapper", "jdks", "native")) {
    $src = Join-Path $userGradle $sub
    $dst = Join-Path $gHome $sub
    if ((Test-Path $src) -and -not (Test-Path $dst)) {
        cmd /c mklink /J "$dst" "$src" | Out-Null
    }
}

$initScript = @'
allprojects {
    afterEvaluate { proj ->
        if (proj.name == "native-sqlitecore" && proj.plugins.hasPlugin("com.android.library")) {
            def args = proj.android.defaultConfig.externalNativeBuild.cmake.arguments
            for (int i = 0; i < args.size(); i++) {
                if (args[i].startsWith("-DSQLITE_DOWNLOADS=")) {
                    args[i] = args[i].replace("\\", "/")
                }
            }
        }
        if (proj.name == "app" && proj.plugins.hasPlugin("com.android.application")) {
            def mf = proj.android.sourceSets.main.manifest.srcFile
            if (mf != null && mf.exists()) {
                def txt = mf.getText("UTF-8")
                if (!txt.contains("android:allowBackup")) {
                    txt = txt.replace("<application", "<application\n        android:allowBackup=\"false\"")
                    mf.setText(txt, "UTF-8")
                }
            }
        }
    }
}
'@
[System.IO.File]::WriteAllText(
    (Join-Path $gHome "init.d\fix-sqlite-cmake-windows.gradle"),
    $initScript,
    [System.Text.UTF8Encoding]::new($false)
)
$env:GRADLE_USER_HOME = $gHome

# Forward HTTP_PROXY / HTTPS_PROXY into GRADLE_OPTS for Gradle Wrapper & Daemon.
$proxyArgs = @()
foreach ($pair in @(
    @{ Env = $env:HTTP_PROXY;  Scheme = "http" },
    @{ Env = $env:HTTPS_PROXY; Scheme = "https" }
)) {
    if ($pair.Env) {
        try {
            $u = [System.Uri]$pair.Env
            if ($u.Host -and $u.Port -gt 0) {
                $proxyArgs += "-D$($pair.Scheme).proxyHost=$($u.Host)"
                $proxyArgs += "-D$($pair.Scheme).proxyPort=$($u.Port)"
            }
        } catch {}
    }
}
if ($proxyArgs.Count -gt 0) {
    $existing = $env:GRADLE_OPTS
    $env:GRADLE_OPTS = (($existing, ($proxyArgs -join " ")) | Where-Object { $_ }) -join " "
}

$platform = "android"
if ($Arch -ne "all") {
    $platform = "android/$Arch"
}
$cliArgs = @("build", "-platform", $platform, "-o", $Out)
if ($DebugBuild) {
    $cliArgs += "-debug"
}
$cliArgs += "."

& $mygoExe @cliArgs
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }

# Sign Android update manifest(s) when updater private key is available.
$mygoCfg = Get-Content -Raw -Encoding UTF8 (Join-Path $repoRoot "mygo.json") | ConvertFrom-Json
$appVersion = [string]$mygoCfg.version
$feedBaseURL = ""
$updatePubKey = ""
if ($mygoCfg.updates) {
    if ($mygoCfg.updates.url) { $feedBaseURL = [string]$mygoCfg.updates.url }
    if ($mygoCfg.updates.publicKey) { $updatePubKey = [string]$mygoCfg.updates.publicKey }
}
if (-not $feedBaseURL) {
    $feedBaseURL = "https://ssh.mewoo.us/downloads"
}

$androidOutDir = Join-Path $Out "android"
if (Test-Path $androidOutDir) {
    $apkPath = Join-Path $androidOutDir "mewossh-$appVersion.apk"
    if (-not (Test-Path $apkPath)) {
        $firstApk = Get-ChildItem -File -Path $androidOutDir -Filter "*.apk" | Select-Object -First 1
        if ($firstApk) { $apkPath = $firstApk.FullName }
    }
    if ($apkPath -and (Test-Path $apkPath) -and ($Arch -eq "arm" -or $Arch -eq "amd64")) {
        $archApkPath = Join-Path $androidOutDir "mewossh-$appVersion-android-$Arch.apk"
        if ($apkPath -ne $archApkPath) {
            Copy-Item -Path $apkPath -Destination $archApkPath -Force
            $apkPath = $archApkPath
        }
    }

    $keyFile = ""
    if ($env:APPDATA) {
        $keyFile = Join-Path $env:APPDATA "mygo\update-keys\mygo-update.key"
    }
    $hadEnvKey = -not [string]::IsNullOrWhiteSpace($env:MYGO_UPDATER_PRIVATE_KEY)
    $loadedTempKey = $false
    try {
        if (-not $hadEnvKey -and $keyFile -and (Test-Path $keyFile)) {
            $keyRaw = (Get-Content -Raw -Encoding UTF8 $keyFile).Trim()
            if ($keyRaw) {
                $env:MYGO_UPDATER_PRIVATE_KEY = $keyRaw
                $loadedTempKey = $true
            }
        }
        if (-not [string]::IsNullOrWhiteSpace($env:MYGO_UPDATER_PRIVATE_KEY) -and $apkPath -and (Test-Path $apkPath)) {
            $manifestArches = @($Arch)
            if ($Arch -eq "all") {
                $manifestArches = @("arm64", "arm", "amd64")
            }
            $prevCGO = $env:CGO_ENABLED
            $env:CGO_ENABLED = "0"
            try {
                foreach ($mArch in $manifestArches) {
                    $manifestOut = Join-Path $androidOutDir "update-android-$mArch.json"
                    $genArgs = @(
                        "run", "scripts/gen_android_manifest.go",
                        "-apk", $apkPath,
                        "-version", $appVersion,
                        "-arch", $mArch,
                        "-base-url", $feedBaseURL,
                        "-out", $manifestOut
                    )
                    if ($updatePubKey) {
                        $genArgs += @("-public-key", $updatePubKey)
                    }
                    & go @genArgs
                    if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
                }
            } finally {
                if ($null -eq $prevCGO) {
                    Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue
                } else {
                    $env:CGO_ENABLED = $prevCGO
                }
            }
        }
    } finally {
        if ($loadedTempKey) {
            Remove-Item Env:MYGO_UPDATER_PRIVATE_KEY -ErrorAction SilentlyContinue
        }
    }
}

Get-ChildItem -Recurse -File $Out | Select-Object FullName, Length
