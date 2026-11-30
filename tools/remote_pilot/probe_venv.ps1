$ErrorActionPreference = 'Continue'
$py = 'D:\ollama_tmp\cuda_venv\Scripts\python.exe'
Write-Output '=== cuda_venv python ==='
& $py -c "import sys;print(sys.version);print(sys.executable)"
Write-Output '=== relevant packages ==='
& $py -m pip list --disable-pip-version-check 2>$null | Select-String -Pattern 'onnx|torch|numpy|scipy|nvidia|soundfile|librosa|flask|requests|fastapi'
Write-Output '=== nvidia subdirs ==='
Get-ChildItem 'D:\ollama_tmp\cuda_venv\Lib\site-packages\nvidia' -Directory -ErrorAction SilentlyContinue | ForEach-Object { $_.Name }
Write-Output '=== cudnn dlls in venv ==='
Get-ChildItem 'D:\ollama_tmp\cuda_venv' -Recurse -Filter 'cudnn*.dll' -ErrorAction SilentlyContinue | Select-Object -First 8 | ForEach-Object { $_.FullName }
Write-Output '=== pip config ==='
& $py -m pip config list
Write-Output '=== pypi reachable (10s test) ==='
try { (Invoke-WebRequest -Uri 'https://pypi.org/simple/onnxruntime-gpu/' -UseBasicParsing -TimeoutSec 12).StatusCode } catch { 'ERR: ' + $_.Exception.Message }
Write-Output '=== existing pilot dir ==='
Test-Path 'D:\ktv_remote_pilot'
