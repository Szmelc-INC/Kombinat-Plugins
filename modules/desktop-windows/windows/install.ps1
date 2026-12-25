# Prepares Kombinat for Windows in this directory: a Python environment of its own, the icon, a Start Menu shortcut.
# `kombinat module run desktop-windows -- install` copies the files here and starts this script in its own window.
$ErrorActionPreference = 'Stop'
$here = Split-Path -Parent $MyInvocation.MyCommand.Path
$log = Join-Path $here 'install.log'
$pl = (Get-UICulture).TwoLetterISOLanguageName -eq 'pl'
function Write-Step($en, $polish) { $m = if ($pl) { $polish } else { $en }; Write-Host $m; Add-Content -Encoding utf8 $log $m }
function Invoke-Checked([string]$exe, [string[]]$arguments) {
    & $exe @arguments
    if ($LASTEXITCODE -ne 0) { throw "$exe exited with $LASTEXITCODE" }
}
Set-Content -Encoding utf8 $log (Get-Date -Format s)
try {
    $python = Join-Path $here '.venv\Scripts\python.exe'
    if (-not (Test-Path $python)) {
        Write-Step 'Preparing Python...' ('Przygotowuj' + [char]0x119 + ' Pythona...')
        $found = $null
        foreach ($c in @(@('py', '-3'), @('python'))) {
            if (-not (Get-Command $c[0] -ErrorAction SilentlyContinue)) { continue }
            $rest = @($c | Select-Object -Skip 1)
            & $c[0] @rest -c 'import sys; sys.exit(sys.version_info < (3, 10))'
            if ($LASTEXITCODE -eq 0) { $found = $c; break }
        }
        if (-not $found) { throw 'Python 3.10 or newer is needed: https://www.python.org/downloads/' }
        Invoke-Checked $found[0] (@($found | Select-Object -Skip 1) + @('-m', 'venv', (Join-Path $here '.venv')))
    }
    Write-Step 'Downloading the window libraries...' 'Pobieram biblioteki okna...'
    Invoke-Checked $python @('-m', 'pip', 'install', '--disable-pip-version-check', '--quiet', '-r', (Join-Path $here 'requirements.txt'))
    Push-Location $here
    try { Invoke-Checked $python @('-m', 'kombinat_desktop.icon', 'kombinat.ico') } finally { Pop-Location }

    $pythonw = Join-Path $here '.venv\Scripts\pythonw.exe'
    $link = (New-Object -ComObject WScript.Shell).CreateShortcut((Join-Path ([Environment]::GetFolderPath('Programs')) 'Kombinat.lnk'))
    $link.TargetPath = $pythonw
    $link.Arguments = '"' + (Join-Path $here 'Kombinat.pyw') + '"'
    $link.WorkingDirectory = $here
    $link.IconLocation = (Join-Path $here 'kombinat.ico')
    $link.Save()
    Add-Content -Encoding utf8 $log 'ready'
    Start-Process $pythonw -ArgumentList $link.Arguments -WorkingDirectory $here
} catch {
    Add-Content -Encoding utf8 $log ('failed: ' + $_)
    Write-Host $_ -ForegroundColor Red
    Read-Host 'Enter'
    exit 1
}
