# -*- coding: utf-8 -*-
"""Swap the staged CPU onnxruntime for the DirectML build (reversible)."""
import os
import shutil
import zipfile

ROOT = r"D:\ktv_remote_pilot"
SP = os.path.join(ROOT, "runtime", "Lib", "site-packages")
WHEEL = os.path.join(ROOT, "wheels", "dml-1.19.2.whl")
TARGET = os.path.join(SP, "onnxruntime")
BAK = os.path.join(SP, "onnxruntime_cpu_backup")

if not os.path.exists(WHEEL):
    raise SystemExit("wheel missing")

if os.path.isdir(TARGET):
    if os.path.isdir(BAK):
        shutil.rmtree(BAK)
    os.rename(TARGET, BAK)
    print("CPU build backed up ->", BAK)

with zipfile.ZipFile(WHEEL) as z:
    members = [n for n in z.namelist() if n.startswith("onnxruntime/")]
    z.extractall(SP, members=members)
    print("extracted %d files" % len(members))

print("done")
