# -*- coding: utf-8 -*-
"""Generate the remote-side engine from the local lightweight toolkit.

Patches (kept deliberately minimal, all in a SEPARATE copy):
  1. torch becomes optional -> MDX/KARA_2 path is pure numpy (remote has no torch).
  2. ONNX Runtime picks CUDA / DirectML provider automatically when available.
  3. numpy replacements for torch.cat/arange/F.pad on the MDX path.
  4. stream_job main loop feeds numpy straight into MdxModel.

Run locally: python make_remote_engine.py [path/to/streaming_demucs.py]
             (or set KTV_TOOLKIT_STREAMING_SCRIPT)
Output: remote_streaming_demucs.py (upload to the remote pilot dir; not committed)
"""
import os
import pathlib
import sys

# Source of the third-party lightweight toolkit. Provide it as the first CLI
# argument or KTV_TOOLKIT_STREAMING_SCRIPT; the fallback is the original author's
# local path (kept only for reproducibility of the pilot setup).
DEFAULT_SRC = r"F:\Users\Administrator\Desktop\杂\工具包-伴奏流式提取-轻量版\streaming_demucs.py"
SRC = pathlib.Path(sys.argv[1] if len(sys.argv) > 1
                   else os.environ.get("KTV_TOOLKIT_STREAMING_SCRIPT", DEFAULT_SRC))
OUT = pathlib.Path(__file__).with_name("remote_streaming_demucs.py")

PATCHES = [
    (
        "import torch\nimport torch.nn.functional as F\nimport numpy as np\n",
        "try:\n"
        "    import torch\n"
        "    import torch.nn.functional as F\n"
        "except ImportError:\n"
        "    # remote pilot: MDX/KARA_2 is pure numpy, torch is not installed there\n"
        "    torch = None\n"
        "    F = None\n"
        "import numpy as np\n",
    ),
    (
        '        self.session = ort.InferenceSession(str(path), sess_options=so,\n'
        '                                            providers=["CPUExecutionProvider"])\n',
        '        avail = ort.get_available_providers()\n'
        '        providers = [p for p in ("CUDAExecutionProvider", "DmlExecutionProvider",\n'
        '                                 "CPUExecutionProvider") if p in avail]\n'
        '        self.providers = providers\n'
        '        self.session = ort.InferenceSession(str(path), sess_options=so,\n'
        '                                            providers=providers)\n',
    ),
    (
        "    return F.pad(wav[:, cs:ce], (cs - start, end - ce))\n",
        "    if F is not None:\n"
        "        return F.pad(wav[:, cs:ce], (cs - start, end - ce))\n"
        "    return np.pad(wav[:, cs:ce], ((0, 0), (cs - start, end - ce)))\n",
    ),
    (
        '        return "cuda" if torch.cuda.is_available() else "cpu"\n',
        '        return "cuda" if (torch is not None and torch.cuda.is_available()) else "cpu"\n',
    ),
    (
        '    if choice == "cuda" and not torch.cuda.is_available():\n',
        '    if choice == "cuda" and (torch is None or not torch.cuda.is_available()):\n',
    ),
    (
        "    w = torch.cat([torch.arange(1, seg_len // 2 + 1, dtype=torch.float32),\n"
        "                   torch.arange(seg_len - seg_len // 2, 0, -1, dtype=torch.float32)])\n"
        "    w = (w / w.max())\n"
        "    w_np = w.numpy()\n",
        "    if torch is not None:\n"
        "        w = torch.cat([torch.arange(1, seg_len // 2 + 1, dtype=torch.float32),\n"
        "                       torch.arange(seg_len - seg_len // 2, 0, -1, dtype=torch.float32)])\n"
        "        w = (w / w.max())\n"
        "        w_np = w.numpy()\n"
        "    else:\n"
        "        w = np.concatenate([np.arange(1, seg_len // 2 + 1, dtype=np.float32),\n"
        "                            np.arange(seg_len - seg_len // 2, 0, -1, dtype=np.float32)])\n"
        "        w_np = (w / w.max()).astype(np.float32)\n",
    ),
    (
        "            chunk = torch.from_numpy(take_chunk(off, seg_len)).to(device)\n"
        "            with torch.no_grad():\n"
        "                out = infer_chunk(model, chunk)                       # demucs:[S,C,T] / mdx: numpy\n",
        "            arr = take_chunk(off, seg_len)\n"
        "            if is_mdx:\n"
        "                out = infer_chunk(model, arr)       # MDX: numpy straight in, no torch\n"
        "            else:\n"
        "                chunk = torch.from_numpy(arr).to(device)\n"
        "                with torch.no_grad():\n"
        "                    out = infer_chunk(model, chunk)\n",
    ),
]


def main():
    text = SRC.read_text(encoding="utf-8")
    for old, new in PATCHES:
        n = text.count(old)
        if n != 1:
            print("PATCH FAILED (count=%d): %r" % (n, old.splitlines()[0]))
            return 1
        text = text.replace(old, new, 1)
    OUT.write_text(text, encoding="utf-8")
    print("OK -> %s (%d bytes, %d patches)" % (OUT, OUT.stat().st_size, len(PATCHES)))
    return 0


if __name__ == "__main__":
    sys.exit(main())
