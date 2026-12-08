#Requires -Version 5.1
param([ValidateRange(1, 65535)][int]$Port = 8898)

$root = Split-Path -Parent $MyInvocation.MyCommand.Path
& (Join-Path $root 'Start-decklab-LAN.ps1') -Port $Port
