$ErrorActionPreference = 'Continue'
New-Item -ItemType Directory -Force -Path 'D:\ktv_remote_pilot\wheels' | Out-Null
$url = 'https://files.pythonhosted.org/packages/a8/14/d2f7233017e6b21dd5e3cd9becad13d22439c4fbda594fb222d69808c0e2/onnxruntime_directml-1.19.2-cp39-cp39-win_amd64.whl'
$dst = 'D:\ktv_remote_pilot\wheels\dml-1.19.2.whl'
Invoke-WebRequest -Uri $url -OutFile $dst -UseBasicParsing -TimeoutSec 180
Get-Item $dst | Select-Object FullName,Length | Format-List | Out-String
