# Installs or updates ff4d for the current Windows user, and installs ffmpeg if it's missing.
# This is the template. packaging/build.sh fills in the blanks and saves the result to dist/install.ps1.

# "& { }" keeps these variables and settings out of the terminal that runs this
& {
    $ErrorActionPreference = "Stop"
    $ProgressPreference = "SilentlyContinue" # the progress bar makes downloads slow in Windows PowerShell

    # For Get-FileHash and Expand-Archive. Windows PowerShell can't always find them if PowerShell 7 is installed too.
    Import-Module "$PSHOME\Modules\Microsoft.PowerShell.Utility", "$PSHOME\Modules\Microsoft.PowerShell.Archive"

    $name = "ff4d-windows-amd64.zip"
    $checksum = "{{sha256 ff4d-windows-amd64.zip}}"
    if ($env:PROCESSOR_ARCHITECTURE -eq "ARM64") {
        $name = "ff4d-windows-arm64.zip"
        $checksum = "{{sha256 ff4d-windows-arm64.zip}}"
    }
    $folder = "$env:LOCALAPPDATA\Programs\ff4d"
    $zip = "$env:TEMP\$name"

    Write-Host "Downloading ff4d v{{version}}"
    try {
        $url = "https://github.com/zfleeman/ffmpeg4discord/releases/download/v{{version}}/$name"
        Invoke-WebRequest $url -OutFile $zip -UseBasicParsing
        if ((Get-FileHash $zip -Algorithm SHA256).Hash -ne $checksum) {
            throw "The download doesn't match its checksum, so nothing was installed. Try again."
        }
        try {
            Expand-Archive $zip $folder -Force -ErrorAction Stop
        } catch {
            throw "Couldn't write to $folder. If ff4d is running, close it and try again. $_"
        }
    } finally {
        Remove-Item $zip -ErrorAction SilentlyContinue
    }
    Write-Host "Installed it in $folder"

    # Go through the registry, because SetEnvironmentVariable would replace entries like %USERPROFILE%\bin with
    # fixed paths. ff4d goes first so it runs instead of an older copy from pip or uv.
    $path = (Get-Item HKCU:\Environment).GetValue("Path", "", "DoNotExpandEnvironmentNames")
    if (($path -split ";") -notcontains $folder) {
        Set-ItemProperty HKCU:\Environment Path "$folder;$path" -Type ExpandString
        # Removing a variable that doesn't exist changes nothing, but it tells Windows to reload the PATH
        [Environment]::SetEnvironmentVariable("FF4D_INSTALL", $null, "User")
    }

    # Pick up PATH changes made since this terminal opened, so an ffmpeg that's already installed is found
    $env:Path += ";" + [Environment]::GetEnvironmentVariable("Path", "Machine")
    $env:Path += ";" + [Environment]::GetEnvironmentVariable("Path", "User")
    $hasFFmpeg = @(Get-Command ffmpeg, ffprobe -CommandType Application -ErrorAction SilentlyContinue).Count -ge 2
    if (-not $hasFFmpeg) {
        Write-Host "Installing ffmpeg, which ff4d needs"
        if (Get-Command winget -ErrorAction SilentlyContinue) {
            winget install --id Gyan.FFmpeg --exact --source winget `
                --accept-source-agreements --accept-package-agreements
            $hasFFmpeg = $LASTEXITCODE -eq 0
        }
        if (-not $hasFFmpeg) {
            Write-Warning "ffmpeg wasn't installed. Get it from https://ffmpeg.org/download.html"
        }
    }

    Write-Host "`nOpen a new terminal, then try: ff4d --version"
}
