$ErrorActionPreference = 'Continue'
Write-Output '=== nvidia-smi ==='
& nvidia-smi
Write-Output '=== python / onnxruntime ==='
$py = (Get-Command python -ErrorAction SilentlyContinue).Source
Write-Output ("python=" + $py)
& python -c "import sys;print(sys.version);import onnxruntime as o;print('ort='+o.__version__);print('providers='+str(o.get_available_providers()))"
Write-Output '=== CUDA toolkit dirs ==='
Get-ChildItem 'C:\Program Files\NVIDIA GPU Computing Toolkit\CUDA' -ErrorAction SilentlyContinue | ForEach-Object { $_.FullName }
Write-Output '=== CUDA env vars ==='
Get-ChildItem Env: | Where-Object { $_.Name -match 'CUDA' } | ForEach-Object { $_.Name + '=' + $_.Value }
Write-Output '=== cudnn dlls ==='
Get-ChildItem 'C:\Program Files\NVIDIA GPU Computing Toolkit' -Recurse -Filter 'cudnn64*.dll' -ErrorAction SilentlyContinue | Select-Object -First 5 | ForEach-Object { $_.FullName }
Write-Output '=== listening ports ==='
Get-NetTCPConnection -State Listen | Where-Object { $_.LocalPort -in @(80,8765,8900,8766,8767,8351) } | Select-Object LocalAddress,LocalPort,OwningProcess | Format-Table -AutoSize | Out-String
Write-Output '=== disks ==='
Get-PSDrive -PSProvider FileSystem | Where-Object { $_.Name -in @('C','D') } | Select-Object Name,Used,Free | Format-Table -AutoSize | Out-String
Write-Output '=== pip index / net ==='
& python -m pip --version
