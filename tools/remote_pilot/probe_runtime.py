# -*- coding: utf-8 -*-
"""在远端只读检查几个 Python 运行时能否承担 KARA_2 推理。"""
import os
import subprocess

CANDS = [
    r"D:\BaiduNetdiskDownload\KTV伴奏提取制作人声分离\UVR-MDX-NET-Inst_HQ_3\runtime\python.exe",
    r"D:\Program Files\WorkBuddy\resources\vendor\python\python.exe",
    r"D:\ollama_tmp\cuda_venv\Scripts\python.exe",
    r"C:\Users\Administrator\.workbuddy\binaries\python\envs\default\Scripts\python.exe",
]

CODE = r"""
import sys
print('py', sys.version.split()[0], sys.executable)
for m in ['numpy','scipy','torch','onnxruntime','librosa','soundfile','imageio_ffmpeg']:
    try:
        mod = __import__(m)
        print(' ', m, getattr(mod, '__version__', '?'))
    except Exception as e:
        print(' ', m, 'MISSING', str(e)[:70])
try:
    import onnxruntime as o
    print(' providers', o.get_available_providers())
except Exception as e:
    print(' providers ERR', str(e)[:100])
"""

for p in CANDS:
    print("== %s exists=%s" % (p, os.path.exists(p)))
    if not os.path.exists(p):
        continue
    try:
        r = subprocess.run([p, "-c", CODE], capture_output=True, text=True,
                           timeout=90, encoding="utf-8", errors="replace")
        print(r.stdout.strip())
        if r.stderr.strip():
            print("  ERR:", r.stderr.strip()[:300])
    except Exception as e:
        print("  FAIL", e)
