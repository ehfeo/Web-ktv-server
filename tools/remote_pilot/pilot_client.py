# -*- coding: utf-8 -*-
"""Local-side pilot client: upload audio -> pull streaming MP3.

Usage: python pilot_client.py [audio_file] [kbps]
If no file is given, an 8s sine WAV is generated with the local ffmpeg.exe.
"""
import json
import os
import subprocess
import sys
import time
import urllib.request

BASE = os.environ.get("PILOT_BASE", "http://172.19.1.85:8766")
TOKEN = os.environ.get("KTV_PILOT_TOKEN", "ktv-pilot-2026")
HERE = os.path.dirname(os.path.abspath(__file__))
FFMPEG = os.path.join(os.path.dirname(os.path.dirname(HERE)), "ffmpeg.exe")


def make_test_wav():
    p = os.path.join(HERE, "_test.wav")
    subprocess.run([FFMPEG, "-y", "-v", "error", "-f", "lavfi",
                    "-i", "sine=frequency=440:duration=8", "-ac", "2",
                    "-ar", "44100", "-c:a", "pcm_s16le", p], check=True)
    return p


def upload(path, kbps):
    data = open(path, "rb").read()
    url = BASE + "/upload?kbps=%d&name=%s" % (
        kbps, os.path.basename(path).encode("utf-8").hex())
    req = urllib.request.Request(
        url, data=data, method="POST",
        headers={"X-KTV-Token": TOKEN, "Content-Type": "application/octet-stream"})
    t = time.time()
    with urllib.request.urlopen(req, timeout=120) as r:
        obj = json.loads(r.read().decode("utf-8"))
    print("upload: bytes=%d %.2fs -> %s" % (len(data), time.time() - t, obj))
    return obj["id"]


def pull(job_id, out_path):
    req = urllib.request.Request(BASE + "/acc?id=" + job_id,
                                 headers={"X-KTV-Token": TOKEN})
    t0 = time.time()
    first = None
    total = 0
    with urllib.request.urlopen(req, timeout=300) as r, open(out_path, "wb") as f:
        print("headers:", dict(r.headers))
        while True:
            b = r.read(16384)
            if not b:
                break
            if first is None:
                first = time.time() - t0
            f.write(b)
            total += len(b)
    print("mp3: bytes=%d first_byte=%.2fs total=%.2fs -> %s" %
          (total, first or -1, time.time() - t0, out_path))


if __name__ == "__main__":
    src = sys.argv[1] if len(sys.argv) > 1 else make_test_wav()
    kbps = int(sys.argv[2]) if len(sys.argv) > 2 else 192
    jid = upload(src, kbps)
    pull(jid, os.path.join(HERE, "_result.mp3"))
