# -*- coding: utf-8 -*-
"""Restart the pilot server as a fully detached Windows process."""
import os
import subprocess
import sys
import time

ROOT = r"D:\ktv_remote_pilot"
PY = os.path.join(ROOT, "runtime", "python.exe")
SCRIPT = os.path.join(ROOT, "acc_server.py")
LOG = os.path.join(ROOT, "service.log")

# 1. kill whoever is listening on 8766
try:
    out = subprocess.check_output(["netstat", "-ano", "-p", "TCP"],
                                  text=True, timeout=20, errors="replace")
    pids = set()
    for line in out.splitlines():
        if ":8766" in line and "LISTENING" in line.upper():
            parts = line.split()
            if parts and parts[-1].isdigit():
                pids.add(parts[-1])
    for pid in pids:
        subprocess.run(["taskkill", "/F", "/PID", pid],
                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        print("killed old pid", pid)
except Exception as e:
    print("kill step:", e)

time.sleep(1)

# 2. detached launch (no inherited handles -> agent returns immediately)
DETACHED_PROCESS = 0x00000008
CREATE_NEW_PROCESS_GROUP = 0x00000200
logf = open(LOG, "ab", buffering=0)
p = subprocess.Popen(
    [PY, SCRIPT], cwd=ROOT,
    stdin=subprocess.DEVNULL, stdout=logf, stderr=logf,
    creationflags=DETACHED_PROCESS | CREATE_NEW_PROCESS_GROUP,
    close_fds=True)
print("started pid", p.pid)
