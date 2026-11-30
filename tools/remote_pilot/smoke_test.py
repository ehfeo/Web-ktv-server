# -*- coding: utf-8 -*-
"""Remote smoke test: load KARA_2 (no torch) and separate an 8s test tone."""
import os
import subprocess
import sys
import time
from pathlib import Path

ROOT = r"D:\ktv_remote_pilot"
os.environ["PATH"] = ROOT + os.pathsep + os.environ.get("PATH", "")
sys.path.insert(0, ROOT)

import remote_streaming_demucs as sd

print("torch present:", sd.torch is not None)
t0 = time.time()
model = sd.load_model("mdx_kara2", "cpu")
print("model_load_sec=%.2f providers=%s" % (time.time() - t0, model.providers))

wav = Path(ROOT) / "tmp" / "smoke.wav"
wav.parent.mkdir(exist_ok=True)
subprocess.run([os.path.join(ROOT, "ffmpeg.exe"), "-y", "-v", "error",
                "-f", "lavfi", "-i", "sine=frequency=440:duration=8",
                "-ac", "2", "-ar", "44100", "-c:a", "pcm_s16le", str(wav)],
               check=True)

_orig_send = sd.send


def quiet_send(obj):
    if obj.get("type") in ("done", "error", "model_loaded", "playing"):
        sys.__stderr__.write("STATUS %s\n" % obj)
        sys.__stderr__.flush()


sd.send = quiet_send


class Buf(object):
    def __init__(self, st):
        self.st = st

    def write(self, b):
        if self.st["first"] is None:
            self.st["first"] = time.time() - self.st["t0"]
        self.st["bytes"] += len(b)
        return len(b)

    def flush(self):
        pass


class Stdout(object):
    def __init__(self, b):
        self.buffer = b

    def flush(self):
        pass


st = {"bytes": 0, "first": None, "t0": time.time()}
old = sys.stdout
sys.stdout = Stdout(Buf(st))
try:
    sd.stream_job(model, "cpu", "mdx_kara2", wav, "accompaniment",
                  0, 0, t_start=time.time())
finally:
    sys.stdout = old
    sd.send = _orig_send

print("pcm_bytes=%d first_pcm_sec=%.2f total_sec=%.2f" %
      (st["bytes"], st["first"] or -1, time.time() - st["t0"]))
