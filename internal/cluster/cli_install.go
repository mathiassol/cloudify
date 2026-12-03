package cluster

import (
	"fmt"
	"net/http"
)

// handleCLIShell serves a one-line CLI installer for Linux and macOS:
//
//	curl -fsSL https://console.example.dev/cli.sh | sh
func (m *Module) handleCLIShell(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/x-shellscript; charset=utf-8")
	fmt.Fprintf(w, `#!/bin/sh
# Installs the Cloudify CLI for %[1]s
set -eu
BASE=%[1]s
os=$(uname -s | tr '[:upper:]' '[:lower:]')
case "$os" in linux|darwin) ;; *) echo "Unsupported OS: $os (on Windows use: irm $BASE/cli.ps1 | iex)"; exit 1 ;; esac
case "$(uname -m)" in x86_64|amd64) arch=amd64 ;; aarch64|arm64) arch=arm64 ;; *) echo "Unsupported CPU: $(uname -m)"; exit 1 ;; esac
dest=/usr/local/bin
if [ ! -w "$dest" ]; then dest="$HOME/.local/bin"; mkdir -p "$dest"; fi
curl -fsSL "$BASE/dl/cloudify-$os-$arch" -o "$dest/cloudify.new"
chmod 0755 "$dest/cloudify.new" && mv "$dest/cloudify.new" "$dest/cloudify"
echo "Installed $("$dest/cloudify" --version) to $dest"
case ":$PATH:" in *":$dest:"*) ;; *) echo "Add $dest to your PATH (e.g. export PATH=\"$dest:\$PATH\")" ;; esac
echo "Sign in with:  cloudify login $BASE"
`, shellQuote(m.baseURL(r)))
}

// handleCLIPowerShell serves the Windows installer:
//
//	irm https://console.example.dev/cli.ps1 | iex
func (m *Module) handleCLIPowerShell(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fmt.Fprintf(w, `$ErrorActionPreference = 'Stop'
$base = '%[1]s'
$arch = if ($env:PROCESSOR_ARCHITECTURE -eq 'ARM64') { 'arm64' } else { 'amd64' }
$dir = Join-Path $env:LOCALAPPDATA 'Programs\cloudify'
New-Item -ItemType Directory -Force -Path $dir | Out-Null
$exe = Join-Path $dir 'cloudify.exe'
Invoke-WebRequest -UseBasicParsing "$base/dl/cloudify-windows-$arch.exe" -OutFile "$exe.new"
Move-Item -Force "$exe.new" $exe
$path = [Environment]::GetEnvironmentVariable('Path', 'User')
if ($path -notlike "*$dir*") { [Environment]::SetEnvironmentVariable('Path', "$path;$dir", 'User'); $env:Path += ";$dir" }
Write-Host "Installed $(& $exe --version)"
Write-Host "Sign in with:  cloudify login $base"
`, m.baseURL(r))
}
