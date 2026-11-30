# -*- coding: utf-8 -*-
"""ASCII-only probe: find portable Python runtimes / KARA_2 model under D:.

All path strings are discovered from the filesystem (never hardcoded), so the
source stays pure ASCII and is immune to agent-side codepage conversion.
"""
import ctypes
import os
import subprocess

CODE = """
import sys, importlib
print('py', sys.version.split()[0])
for n in ['numpy','scipy','torch','onnxruntime','librosa','soundfile','imageio_ffmpeg']:
    try:
        m = importlib.import_module(n)
        print(n, 'OK', getattr(m, '__version__', '?'))
    except Exception as e:
        print(n, 'MISSING', str(e)[:60])
try:
    import onnxruntime as o
    print('providers', o.get_available_providers())
except Exception as e:
    print('providers ERR', str(e)[:80])
"""


def short_path(p):
    buf = ctypes.create_unicode_buffer(2048)
    n = ctypes.windll.kernel32.GetShortPathNameW(p, buf, 2048)
    return buf.value if n and "~" in buf.value else p


def dir_size(p, cap=2 * 1024**3):
    total = 0
    try:
        for root, dirs, files in os.walk(p):
            for f in files:
                try:
                    total += os.path.getsize(os.path.join(root, f))
                except OSError:
                    pass
            if total > cap:
                break
    except OSError:
        pass
    return total


found_py = []
found_model = []
for base in ("D:\\BaiduNetdiskDownload", "D:\\"):
    if found_py and found_model:
        break
    for root, dirs, files in os.walk(base):
        depth = root.count(os.sep) - base.count(os.sep)
        if depth >= 4:
            dirs[:] = []
            continue
        if os.path.basename(root).lower() == "runtime" and "python.exe" in files:
            found_py.append(os.path.join(root, "python.exe"))
        if "UVR_MDXNET_KARA_2.onnx" in files:
            found_model.append(os.path.join(root, "UVR_MDXNET_KARA_2.onnx"))
        if len(found_py) >= 12:
            break
    if len(found_py) >= 12:
        break

print("MODEL HITS:", len(found_model))
for m in found_model[:5]:
    try:
        print("  MODEL", short_path(m), os.path.getsize(m))
    except OSError as e:
        print("  MODEL ERR", e)

print("PYTHON HITS:", len(found_py))
for p in found_py[:8]:
    sp = short_path(p)
    print("  PY", sp)
    try:
        print("   runtime_dir_bytes", dir_size(os.path.dirname(p)))
        r = subprocess.run([p, "-c", CODE], capture_output=True, text=True,
                           timeout=90, encoding="utf-8", errors="replace")
        print("   " + (r.stdout or "").strip().replace("\n", "\n   "))
        if r.stderr.strip():
            print("   ERR", r.stderr.strip()[:200])
    except Exception as e:
        print("   FAIL", type(e).__name__, str(e)[:200])
