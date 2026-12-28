@echo off
cd /d "%~dp0"
chcp 65001 >nul
color 07
powershell.exe -NoProfile -Command "if (-not $env:DEEPSEEK_API_KEY) { $secret = Read-Host 'DeepSeek API key (Enter to skip)' -AsSecureString; if ($secret.Length -gt 0) { $env:DEEPSEEK_API_KEY = [System.Net.NetworkCredential]::new('', $secret).Password } }; & '.\ilink-demo.exe'"
pause
