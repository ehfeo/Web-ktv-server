# -*- coding: utf-8 -*-
"""Remote-side preparation: stage everything under an ASCII-only path.

Copies (local disk copy, no network):
  portable Python 3.9 runtime  -> D:\\ktv_remote_pilot\\runtime
  UVR_MDXNET_KARA_2.onnx       -> D:\\ktv_remote_pilot\\models\\
  ffmpeg.exe with libmp3lame   -> D:\\ktv_remote_pilot\\ffmpeg.exe

Source file paths are DISCOVERED (never hardcoded), so this file stays pure
ASCII and survives codepage conversions on the agent.
"""
import os
import shutil
import subprocess
import sys
import time

ROOT = r"D:\ktv_remote_pilot"
SKIP_TOP = ("$recycle.bin", "system volume information", "program files",
            "program files (x86)", "windows", "ollama_tmp", "llamacpp",
            "virtual machines", "trae cn")


def find_all(max_dirs=25000):
    runtime_dirs, models, ffmpegs = [], [], []
    visited = 0
    for top in os.listdir("D:\\"):
        base = os.path.join("D:\\", top)
        if not os.path.isdir(base) or top.lower() in SKIP_TOP:
            continue
        for root, dirs, files in os.walk(base):
            visited += 1
            if visited > max_dirs:
                return runtime_dirs, models, ffmpegs
            depth = root.count(os.sep) - base.count(os.sep)
            if depth >= 4:
                dirs[:] = []
                continue
            low = [f.lower() for f in files]
            if "python.exe" in low and os.path.basename(root).lower() == "runtime":
                runtime_dirs.append(root)
            if "uvr_mdxnet_kara_2.onnx" in low:
                models.append(os.path.join(root, "UVR_MDXNET_KARA_2.onnx"))
            if "ffmpeg.exe" in low:
                ffmpegs.append(os.path.join(root, "ffmpeg.exe"))
    return runtime_dirs, models, ffmpegs


def ffmpeg_has_lame(path):
    try:
        r = subprocess.run([path, "-hide_banner", "-encoders"],
                           capture_output=True, timeout=25)
        out = (r.stdout or b"") + (r.stderr or b"")
        return b"libmp3lame" in out
    except Exception:
        return False


def main():
    t0 = time.time()
    print("scanning D: ...")
    runtimes, models, ffmpegs = find_all()
    print("runtimes=%d models=%d ffmpegs=%d" % (len(runtimes), len(models), len(ffmpegs)))

    # 1. runtime (pick the one that already has onnxruntime)
    chosen = None
    for d in runtimes:
        py = os.path.join(d, "python.exe")
        if os.path.exists(os.path.join(d, "Lib", "site-packages", "onnxruntime")):
            chosen = d
            break
    if not chosen and runtimes:
        chosen = runtimes[0]
    if chosen:
        dst = os.path.join(ROOT, "runtime")
        if os.path.exists(os.path.join(dst, "python.exe")):
            print("runtime already staged")
        else:
            print("copying runtime ... %s" % chosen.encode("unicode_escape").decode())
            shutil.copytree(chosen, dst)
            print("runtime bytes=%d" % sum(
                os.path.getsize(os.path.join(r, f))
                for r, _, fs in os.walk(dst) for f in fs))
    else:
        print("NO RUNTIME FOUND")

    # 2. model
    md = os.path.join(ROOT, "models")
    os.makedirs(md, exist_ok=True)
    mdst = os.path.join(md, "UVR_MDXNET_KARA_2.onnx")
    if not os.path.exists(mdst) and models:
        shutil.copy2(models[0], mdst)
        print("model copied bytes=%d" % os.path.getsize(mdst))
    else:
        print("model present=%s" % os.path.exists(mdst))

    # 3. ffmpeg with libmp3lame (prefer an existing small one)
    fdst = os.path.join(ROOT, "ffmpeg.exe")
    cands = [r"C:\ffmpeg.exe"] + ffmpegs
    cands = [p for p in cands if os.path.exists(p)]
    cands.sort(key=lambda p: os.path.getsize(p))
    if not os.path.exists(fdst):
        picked = None
        for p in cands[:8]:
            if ffmpeg_has_lame(p):
                picked = p
                break
        if picked:
            shutil.copy2(picked, fdst)
            print("ffmpeg copied bytes=%d lame=yes" % os.path.getsize(fdst))
        elif cands:
            shutil.copy2(cands[0], fdst)
            print("ffmpeg copied bytes=%d lame=UNKNOWN" % os.path.getsize(fdst))
    else:
        print("ffmpeg present bytes=%d" % os.path.getsize(fdst))

    # 4. verify staged python
    py = os.path.join(ROOT, "runtime", "python.exe")
    if os.path.exists(py):
        r = subprocess.run([py, "-c",
                            "import sys,numpy,onnxruntime as o;"
                            "print(sys.version.split()[0],numpy.__version__,"
                            "o.__version__,o.get_available_providers())"],
                           capture_output=True, text=True, timeout=90,
                           encoding="utf-8", errors="replace")
        print("staged python:", (r.stdout or "").strip(), (r.stderr or "").strip()[:200])
    print("done in %.1fs" % (time.time() - t0))


if __name__ == "__main__":
    main()
