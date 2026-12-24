# seno 构建脚本（Windows / PowerShell）
#
# TUN 的 gvisor 协议栈只在带 -tags with_gvisor 时编进去，忘了加就等于发布一个
# "TUN 永远起不来"的版本，所以参数固定在这里，命令行只说编哪个平台。
#
#   .\scripts\build.ps1              # 全部目标
#   .\scripts\build.ps1 win          # 只编 windows/amd64
#   .\scripts\build.ps1 armv7        # 只编 linux/arm/v7
#   .\scripts\build.ps1 arm64        # 只编 linux/arm64
#   .\scripts\build.ps1 amd64        # 只编 linux/amd64
#   .\scripts\build.ps1 all -Version v0.3.1
#
# 产物落在仓库根目录的 dist/（已在 .gitignore 里）。

param(
  [ValidateSet('all', 'win', 'armv7', 'arm64', 'amd64')]
  [string]$Target = 'all',
  [string]$Version = 'v0.3.1',
  [string]$OutDir = ''
)

$ErrorActionPreference = 'Stop'
$Root = Split-Path $PSScriptRoot -Parent
Set-Location $Root

$env:GOTOOLCHAIN = 'local'
$ldflags = "-s -w -X github.com/FanchangWang/seno/internal/version.Version=$Version"
if (-not $OutDir) { $OutDir = Join-Path $Root 'dist' }
if (-not (Test-Path $OutDir)) { New-Item -ItemType Directory -Path $OutDir | Out-Null }

function Invoke-Build([string]$goos, [string]$goarch, [string]$goarm, [string]$name) {
  Write-Host "构建 $goos/$goarch$goarm -> $OutDir/$name"
  $env:GOOS = $goos
  $env:GOARCH = $goarch
  $env:GOARM = $goarm
  $env:CGO_ENABLED = '0'
  & go build -tags with_gvisor -trimpath -ldflags $ldflags -o (Join-Path $OutDir $name) ./cmd/seno
  if ($LASTEXITCODE -ne 0) { throw "$name 构建失败" }
  Get-Item (Join-Path $OutDir $name) | Select-Object Name, Length, LastWriteTime
}

switch ($Target) {
  'win'   { Invoke-Build 'windows' 'amd64' '' 'seno-windows-amd64.exe' }
  'armv7' { Invoke-Build 'linux' 'arm' '7' 'seno-linux-armv7' }
  'arm64' { Invoke-Build 'linux' 'arm64' '' 'seno-linux-arm64' }
  'amd64' { Invoke-Build 'linux' 'amd64' '' 'seno-linux-amd64' }
  default {
    Invoke-Build 'windows' 'amd64' '' 'seno-windows-amd64.exe'
    Invoke-Build 'linux' 'arm' '7' 'seno-linux-armv7'
    Invoke-Build 'linux' 'arm64' '' 'seno-linux-arm64'
    Invoke-Build 'linux' 'amd64' '' 'seno-linux-amd64'
  }
}
