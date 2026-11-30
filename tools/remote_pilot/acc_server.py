# -*- coding: utf-8 -*-
"""KTV remote AI accompaniment PILOT server (Windows / Python 3.9).

Keeps one KARA_2 ONNX model resident and exposes a tiny streaming API:

  GET  /health                        -> JSON status
  POST /upload?kbps=192&name=<song>   -> raw audio bytes (chunked or Content-Length)
                                          -> {"ok":true,"id":"...","bytes":N}
  GET  /acc?id=<id>                   -> streaming MP3 (no Content-Length, close-delimited)
  POST /cancel?id=<id>                -> ask the running job to stop

The local KTV box only decodes/extracts the audio stream; separation + MP3
encoding happen here. Front-end needs zero changes.
"""
import json
import os
import queue
import shutil
import subprocess
import sys
import threading
import time
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

import numpy as np

ROOT = Path(__file__).resolve().parent
TMP = ROOT / "tmp"
OUT_WAV = ROOT / "outputs"
TMP.mkdir(exist_ok=True)
OUT_WAV.mkdir(exist_ok=True)
# toolkit uses ("torch_cache" exists -> portable) to decide where outputs/temp go;
# force everything to stay inside the pilot directory instead of D:\outputs
(ROOT / "torch_cache").mkdir(exist_ok=True)
# the toolkit's find_ffmpeg() looks at PATH
os.environ["PATH"] = str(ROOT) + os.pathsep + os.environ.get("PATH", "")
sys.path.insert(0, str(ROOT))

TOKEN = os.environ.get("KTV_PILOT_TOKEN", "ktv-pilot-2026")
PORT = int(os.environ.get("KTV_PILOT_PORT", "8766"))
MODEL_NAME = "mdx_kara2"
FFMPEG = str(ROOT / "ffmpeg.exe")
if not Path(FFMPEG).exists():
    FFMPEG = shutil.which("ffmpeg") or "ffmpeg"

ENGINE = None
MODEL = None
PROVIDERS = []
INFER_LOCK = threading.Lock()
JOBS = {}
ACTIVE = {"id": None, "stop": None}


def log(msg):
    line = "[%s] %s" % (time.strftime("%H:%M:%S"), msg)
    try:
        sys.stderr.write(line + "\n")
        sys.stderr.flush()
        with open(str(ROOT / "server.log"), "a", encoding="utf-8") as f:
            f.write(line + "\n")
    except Exception:
        pass


def load_engine():
    global ENGINE, MODEL, PROVIDERS
    t0 = time.time()
    import remote_streaming_demucs as sd
    ENGINE = sd
    MODEL = sd.load_model(MODEL_NAME, "cpu")
    PROVIDERS = getattr(MODEL, "providers", ["CPUExecutionProvider"])
    log("model loaded in %.1fs providers=%s" % (time.time() - t0, PROVIDERS))


class PCMSink(object):
    """Replaces sys.stdout while stream_job() is emitting interleaved PCM."""

    class _Buf(object):
        def __init__(self, q):
            self.q = q

        def write(self, b):
            self.q.put(bytes(b))
            return len(b)

        def flush(self):
            pass

    def __init__(self, q):
        self.buffer = PCMSink._Buf(q)

    def write(self, s):
        return len(s) if s else 0

    def flush(self):
        pass


def infer_worker(path, stop_event, out_q):
    old = sys.stdout
    sys.stdout = PCMSink(out_q)
    try:
        ENGINE.stream_job(MODEL, "cpu", MODEL_NAME, Path(path), "accompaniment",
                          0, 0, t_start=time.time(), stop_check=stop_event.is_set)
    except Exception as e:
        log("infer error: %s" % e)
    finally:
        sys.stdout = old
        out_q.put(None)


def pick_accompaniment(data, remainder):
    """frame_bytes=8 = [inst L, inst R, vocals L, vocals R]; keep stem 0."""
    buf = remainder + data
    n = len(buf) - len(buf) % 8
    if n == 0:
        return b"", buf
    a = np.frombuffer(buf[:n], dtype="<i2").reshape(-1, 4)
    return a[:, :2].astype("<i2").tobytes(), buf[n:]


def cleanup_job_files(job_id, wav_before):
    for f in TMP.glob(job_id + "*"):
        try:
            f.unlink()
        except OSError:
            pass
    for f in OUT_WAV.glob("*.wav"):
        if f.name not in wav_before:
            try:
                f.unlink()
            except OSError:
                pass


def read_body(handler):
    """Return path of the temp file containing the uploaded audio."""
    job_id = uuid.uuid4().hex[:16]
    path = TMP / (job_id + ".audio")
    te = handler.headers.get("Transfer-Encoding", "").lower()
    total = 0
    with open(str(path), "wb") as f:
        if "chunked" in te:
            while True:
                line = handler.rfile.readline(128)
                if not line:
                    break
                try:
                    size = int(line.strip().split(b";")[0], 16)
                except ValueError:
                    break
                if size == 0:
                    while True:
                        tl = handler.rfile.readline(128)
                        if tl in (b"\r\n", b"\n", b""):
                            break
                    break
                left = size
                while left:
                    b = handler.rfile.read(min(left, 65536))
                    if not b:
                        break
                    f.write(b)
                    left -= len(b)
                    total += len(b)
                handler.rfile.read(2)
        else:
            left = int(handler.headers.get("Content-Length", "0"))
            while left:
                b = handler.rfile.read(min(left, 65536))
                if not b:
                    break
                f.write(b)
                left -= len(b)
                total += len(b)
    return job_id, path, total


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.0"

    def log_message(self, fmt, *args):
        log("http " + (fmt % args))

    def _json(self, code, obj):
        b = json.dumps(obj, ensure_ascii=False).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(b)))
        self.send_header("Connection", "close")
        self.end_headers()
        self.wfile.write(b)

    def _auth(self):
        return self.headers.get("X-KTV-Token", "") == TOKEN

    def do_GET(self):
        from urllib.parse import urlparse, parse_qs
        u = urlparse(self.path)
        if u.path == "/health":
            self._json(200, {"ok": True, "model": MODEL_NAME,
                             "providers": PROVIDERS, "gpu": any(
                                 p in ("CUDAExecutionProvider", "DmlExecutionProvider")
                                 for p in PROVIDERS),
                             "busy": INFER_LOCK.locked(),
                             "jobs": len(JOBS), "ffmpeg": FFMPEG})
            return
        if not self._auth():
            self._json(403, {"ok": False, "error": "forbidden"})
            return
        if u.path != "/acc":
            self._json(404, {"ok": False, "error": "not found"})
            return
        job_id = parse_qs(u.query).get("id", [""])[0]
        job = JOBS.get(job_id)
        if not job:
            self._json(404, {"ok": False, "error": "unknown job id"})
            return
        if not INFER_LOCK.acquire(blocking=False):
            self._json(429, {"ok": False, "error": "another separation is running"})
            return
        try:
            self._stream(job_id, job)
        finally:
            INFER_LOCK.release()
            JOBS.pop(job_id, None)
            cleanup_job_files(job_id, job.get("wav_before", set()))

    def _stream(self, job_id, job):
        kbps = job["kbps"]
        wav_before = set(f.name for f in OUT_WAV.glob("*.wav"))
        job["wav_before"] = wav_before
        out_q = queue.Queue(maxsize=96)
        stop_event = threading.Event()
        ACTIVE["id"], ACTIVE["stop"] = job_id, stop_event

        t0 = time.time()
        th = threading.Thread(target=infer_worker,
                              args=(str(job["path"]), stop_event, out_q), daemon=True)
        th.start()

        # Wait for the first PCM block before answering, so the browser never
        # receives an empty stream. 90s covers a cold CPU model load.
        try:
            first = out_q.get(timeout=90)
        except queue.Empty:
            self._json(504, {"ok": False, "error": "engine produced no audio in 90s"})
            return
        if first is None:
            self._json(500, {"ok": False, "error": "engine failed before first frame"})
            return

        cmd = [FFMPEG, "-v", "error", "-f", "s16le", "-ar", "44100", "-ac", "2",
               "-i", "pipe:0", "-c:a", "libmp3lame", "-b:a", "%dk" % kbps,
               "-write_xing", "0", "-id3v2_version", "0", "-f", "mp3", "pipe:1"]
        try:
            ff = subprocess.Popen(cmd, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                                  stderr=subprocess.DEVNULL)
        except Exception as e:
            self._json(500, {"ok": False, "error": "ffmpeg start failed: %s" % e})
            return

        self.send_response(200)
        self.send_header("Content-Type", "audio/mpeg")
        self.send_header("Cache-Control", "no-store, no-cache, must-revalidate")
        self.send_header("Pragma", "no-cache")
        self.send_header("Connection", "close")
        self.send_header("Accept-Ranges", "none")
        self.send_header("X-AIAcc-Model", MODEL_NAME)
        self.send_header("X-AIAcc-Bitrate", "%dk" % kbps)
        self.send_header("X-AIAcc-Provider", PROVIDERS[0] if PROVIDERS else "?")
        self.end_headers()
        self.close_connection = True

        client_gone = {"v": False}
        ACTIVE["gone"], ACTIVE["ff"] = client_gone, ff

        def pump_mp3():
            sent = 0
            try:
                while True:
                    b = ff.stdout.read(16384)
                    if not b:
                        break
                    self.wfile.write(b)
                    self.wfile.flush()
                    sent += len(b)
            except Exception as e:
                client_gone["v"] = True
                log("client disconnected: %s" % e)
            finally:
                if client_gone["v"]:
                    # Nobody drains ff.stdout anymore -> ffmpeg stops reading stdin ->
                    # the feeder thread would block forever on ff.stdin.write().
                    # Kill the encoder so the feeder gets a BrokenPipe immediately.
                    stop_event.set()
                    try:
                        ff.kill()
                    except Exception:
                        pass
                log("mp3 sent=%d bytes first_byte_delay=%.1fs" % (sent, time.time() - t0))

        reader = threading.Thread(target=pump_mp3, daemon=True)
        reader.start()

        remainder = b""
        blocks = 0
        data = first
        try:
            while data is not None and not client_gone["v"]:
                pcm, remainder = pick_accompaniment(data, remainder)
                if pcm:
                    ff.stdin.write(pcm)
                    blocks += 1
                # poll instead of blocking for 180s, so a disconnect/cancel is
                # noticed even when the inference thread has gone quiet
                try:
                    data = out_q.get(timeout=1)
                except queue.Empty:
                    if client_gone["v"] or stop_event.is_set():
                        break
                    continue
                if stop_event.is_set():
                    break
        except (OSError, ValueError) as e:
            log("pump stopped: %s" % e)
        except Exception as e:
            log("pump error: %s" % e)
        finally:
            stop_event.set()
            try:
                ff.stdin.close()
            except Exception:
                pass
            if ff.poll() is None:
                try:
                    ff.kill()
                except Exception:
                    pass
            try:
                ff.wait(timeout=5)
            except Exception:
                pass
            try:
                ff.stdout.close()
            except Exception:
                pass
            reader.join(timeout=5)
            if ACTIVE.get("id") == job_id:
                ACTIVE["gone"], ACTIVE["ff"] = None, None
            log("job done blocks=%d elapsed=%.1fs" % (blocks, time.time() - t0))

    def do_POST(self):
        from urllib.parse import urlparse, parse_qs
        u = urlparse(self.path)
        if not self._auth():
            self._json(403, {"ok": False, "error": "forbidden"})
            return
        if u.path == "/cancel":
            q = parse_qs(u.query)
            jid = q.get("id", [""])[0]
            st = ACTIVE.get("stop")
            if st and (not jid or ACTIVE.get("id") == jid):
                st.set()
                gone = ACTIVE.get("gone")
                if gone:
                    gone["v"] = True
                ff = ACTIVE.get("ff")
                if ff and ff.poll() is None:
                    try:
                        ff.kill()
                    except Exception:
                        pass
            # drop the uploaded temp file when the client gave up before /acc
            if jid:
                job = JOBS.pop(jid, None)
                if job and not INFER_LOCK.locked():
                    cleanup_job_files(jid, set())
            self._json(200, {"ok": True, "stopping": True})
            return
        if u.path != "/upload":
            self._json(404, {"ok": False, "error": "not found"})
            return
        q = parse_qs(u.query)
        try:
            kbps = int(q.get("kbps", ["192"])[0])
        except ValueError:
            kbps = 192
        kbps = max(32, min(320, kbps))
        try:
            jid, path, total = read_body(self)
        except Exception as e:
            self._json(400, {"ok": False, "error": "upload failed: %s" % e})
            return
        JOBS[jid] = {"path": path, "kbps": kbps, "ts": time.time()}
        log("upload id=%s bytes=%d kbps=%d" % (jid, total, kbps))
        self._json(200, {"ok": True, "id": jid, "bytes": total})


def main():
    load_engine()
    # drop leftovers from a previous crash
    for f in OUT_WAV.glob("*.wav"):
        try:
            f.unlink()
        except OSError:
            pass
    srv = ThreadingHTTPServer(("0.0.0.0", PORT), Handler)
    srv.daemon_threads = True
    log("listening on 0.0.0.0:%d ffmpeg=%s" % (PORT, FFMPEG))
    srv.serve_forever()


if __name__ == "__main__":
    main()
