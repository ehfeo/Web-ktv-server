# -*- coding: utf-8 -*-
"""Diagnose why some remote jobs take 50-130s while others take ~19s.

Runs the SAME upload/extract path as the Go bridge, then consumes the MP3
stream either at full speed or paced to realtime playback. If full-speed
consumption is fast but paced consumption is slow, the bottleneck is
back-pressure from the player, not inference.

Usage:
  python bench_backpressure.py <audio_file> <kbps> <seconds> <fast|realtime>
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


def extract(src, secs):
    """Identical to aiAccRemoteUpload(): copy the audio stream into matroska."""
    args = [FFMPEG, "-v", "error", "-nostdin", "-i", src,
            "-t", str(secs), "-map", "0:a:0", "-vn",
            "-c:a", "copy", "-f", "matroska", "pipe:1"]
    t = time.time()
    p = subprocess.run(args, stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if p.returncode != 0:
        raise RuntimeError("extract failed: %s" % p.stderr.decode("utf-8", "replace")[:300])
    return p.stdout, time.time() - t


def upload(data, kbps, name):
    url = BASE + "/upload?kbps=%d&name=%s" % (kbps, name.encode("utf-8").hex())
    req = urllib.request.Request(
        url, data=data, method="POST",
        headers={"X-KTV-Token": TOKEN, "Content-Type": "application/octet-stream"})
    t = time.time()
    with urllib.request.urlopen(req, timeout=120) as r:
        obj = json.loads(r.read().decode("utf-8"))
    return obj["id"], time.time() - t


def pull(job_id, kbps, mode):
    req = urllib.request.Request(BASE + "/acc?id=" + job_id,
                                 headers={"X-KTV-Token": TOKEN})
    t0 = time.time()
    first = None
    total = 0
    bytes_per_sec = kbps * 1000.0 / 8.0
    with urllib.request.urlopen(req, timeout=300) as r:
        provider = r.headers.get("X-AIAcc-Provider", "?")
        while True:
            b = r.read(16384)
            if not b:
                break
            if first is None:
                first = time.time() - t0
            total += len(b)
            if mode == "realtime":
                # pace the reader exactly like an <audio> player would
                expected = total / bytes_per_sec
                left = expected - (time.time() - t0)
                if left > 0:
                    time.sleep(left)
    elapsed = time.time() - t0
    return dict(provider=provider, first=first or -1, bytes=total,
                elapsed=elapsed, kbps_actual=total * 8 / 1000.0 / elapsed if elapsed else 0)


def main():
    src = sys.argv[1]
    kbps = int(sys.argv[2])
    secs = float(sys.argv[3])
    mode = sys.argv[4]
    data, ex_t = extract(src, secs)
    jid, up_t = upload(data, kbps, os.path.basename(src))
    res = pull(jid, kbps, mode)
    print(json.dumps({
        "file": os.path.basename(src), "src_kbps": kbps, "audio_sec": secs,
        "mode": mode, "extract_s": round(ex_t, 2), "upload_s": round(up_t, 2),
        "upload_bytes": len(data), "provider": res["provider"],
        "first_byte_s": round(res["first"], 2), "mp3_bytes": res["bytes"],
        "stream_s": round(res["elapsed"], 2),
        "rtf": round(res["elapsed"] / secs, 3),
        "effective_kbps": round(res["kbps_actual"]),
    }, ensure_ascii=False))


if __name__ == "__main__":
    main()
