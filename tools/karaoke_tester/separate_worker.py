# -*- coding: utf-8 -*-
"""
AI 伴奏试听器 · 推理后端（由 GUI 用对应解释器启动，不要直接双击）

  roformer  -> E:\\Program Files\\Pymss Studio\\python-runtime\\python.exe
  其余引擎   -> F:\\VocalRemove\\python\\python.exe

只用 stdout 输出协议行给 GUI：
  STAGE:xxx / ORIGINAL:<path> / STEM:<name> / RESULT:<path> / DONE / ERROR:
库的日志与 tqdm 进度重定向到 <tag>_stderr.log，避免刷屏。

本机模型通过 Everything 全盘扫描定位；散落在别处的权重用 NTFS 硬链接
映射到 audio-separator 的模型目录（不额外占磁盘），ensure_models() 会自动重建。
"""
import argparse
import glob
import os
import shutil
import subprocess
import sys
import time
import traceback

FFMPEG = r"F:\VocalRemove\ffmpeg.exe"
PYMSS_SRC = r"E:\Program Files\Pymss Studio\pymss"
PYMSS_MODEL = r"E:\Program Files\Pymss Studio\models\karaoke\model_mel_band_roformer_karaoke_aufr33_viperx_sdr_10.1956.ckpt"
PYMSS_CFG = r"E:\Program Files\Pymss Studio\models\karaoke\model_mel_band_roformer_karaoke_aufr33_viperx_sdr_10.1956.yaml"
AS_MODELS = r"F:\VocalRemove\uvr5_models"

# audio-separator 的模型名 -> 权重文件名
AS_MODEL = {
    "kara2": "UVR_MDXNET_KARA_2.onnx",       # KTV 现用，MDX，保留和声但高频糊
    "kara1": "UVR_MDXNET_KARA.onnx",         # 一代 karaoke 模型（对照）
    "hp6": "6_HP-Karaoke-UVR.pth",           # VR，温和保留和声
    "hp5": "5_HP-Karaoke-UVR.pth",           # VR，激进保留和声
    "bve": "UVR-BVE-4B_SN-44100-1.pth",     # 背景和声专用（单步）
}
# 两步法：普通主唱模型 + BVE 剥和声
BVE2_VOCALS = "Kim_Vocal_2.onnx"
BVE2_BV = "UVR-BVE-4B_SN-44100-1.pth"

# 散落在本机其它软件目录的权重（Everything 搜索定位），NTFS 硬链接到 AS_MODELS
MODEL_SOURCES = {
    "UVR_MDXNET_KARA.onnx": [
        r"F:\Users\Administrator\AppData\Local\Programs\Ultimate Vocal Remover\models\MDX_Net_Models\UVR_MDXNET_KARA.onnx",
    ],
    "5_HP-Karaoke-UVR.pth": [
        r"F:\Users\Administrator\AppData\Local\Programs\Ultimate Vocal Remover\models\VR_Models\5_HP-Karaoke-UVR.pth",
        r"F:\下载\xuni\MSST-WebUI\All Models\VR_Models\5_HP-Karaoke-UVR.pth",
    ],
    "UVR-BVE-4B_SN-44100-1.pth": [
        r"F:\下载\xuni\MSST-WebUI\All Models\VR_Models\UVR-BVE-4B_SN-44100-1.pth",
    ],
}


def say(msg):
    print(msg, flush=True)


def ensure_models():
    """把分散在本机各处的权重以硬链接方式映射到 audio-separator 模型目录。"""
    for name, sources in MODEL_SOURCES.items():
        dst = os.path.join(AS_MODELS, name)
        if os.path.isfile(dst):
            continue
        src = next((p for p in sources if os.path.isfile(p)), None)
        if not src:
            raise RuntimeError("找不到模型权重 %s，已尝试：%s" % (name, "; ".join(sources)))
        try:
            os.link(src, dst)          # 同盘 NTFS 硬链接，不额外占空间
            say("STAGE:已链接模型 " + name)
        except OSError:
            shutil.copy2(src, dst)     # 跨盘/非 NTFS 时退化为复制
            say("STAGE:已复制模型 " + name)


def ffmpeg(args):
    p = subprocess.run([FFMPEG, "-v", "error", "-y"] + args,
                       stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    if p.returncode != 0:
        raise RuntimeError("ffmpeg 失败: " + p.stdout.decode("utf-8", "replace")[-1200:])


def make_original(src, dst, seconds, start=0):
    args = []
    if start > 0:
        args += ["-ss", str(start)]
    args += ["-i", src]
    if seconds > 0:
        args += ["-t", str(seconds)]
    args += ["-vn", "-ac", "2", "-ar", "44100", "-c:a", "pcm_s16le", dst]
    ffmpeg(args)


def to_pcm(src, dst):
    ffmpeg(["-i", src, "-vn", "-ac", "2", "-ar", "44100", "-c:a", "pcm_s16le", dst])


def mix_pcm(inst, backing, dst):
    """伴奏 + 剥出来的和声等增益混合；normalize=0 避免整体音量减半，limiter 防削顶。"""
    ffmpeg(["-i", inst, "-i", backing,
            "-filter_complex",
            "[0:a][1:a]amix=inputs=2:duration=first:normalize=0,"
            "alimiter=limit=0.95:level=false[a]",
            "-map", "[a]", "-ac", "2", "-ar", "44100", "-c:a", "pcm_s16le", dst])


def pick(cands, prefer):
    for kw in prefer:
        for p in cands:
            if kw.lower() in os.path.basename(p).lower():
                return p
    return cands[0] if cands else None


def find_stems(files, outdir):
    paths = []
    for f in files or []:
        p = f if os.path.isabs(f) else os.path.join(outdir, f)
        if os.path.isfile(p):
            paths.append(p)
    if not paths:
        paths = glob.glob(os.path.join(outdir, "*.wav"))
    return paths


def separate_roformer(clip, outdir, tag):
    sys.path.insert(0, PYMSS_SRC)
    from pymss import MSSeparator

    raw = os.path.join(outdir, tag + "_roformer_raw")
    os.makedirs(raw, exist_ok=True)
    t = time.time()
    sep = MSSeparator(
        model_type="mel_band_roformer",
        model_path=PYMSS_MODEL,
        config_path=PYMSS_CFG,
        device="cpu",
        output_format="wav",
        store_dirs=raw,
        inference_params={"batch_size": 1},
    )
    say("STAGE:模型已加载（%.1fs）" % (time.time() - t))
    t = time.time()
    say("STAGE:正在分离（CPU 实测约 5~8 倍实时，短片段固定开销较大）…")
    sep.process_folder(clip)
    say("STAGE:分离完成（%.1fs）" % (time.time() - t))
    try:
        sep.del_cache()
    except Exception:
        pass
    cands = glob.glob(os.path.join(raw, "*.wav"))
    out = pick(cands, ["karaoke"])
    if not out:
        raise RuntimeError("未生成分离结果 WAV：" + raw)
    say("STEM:" + os.path.basename(out))
    return out


def as_separate(model_name, audio, outdir):
    """加载一个 audio-separator 模型并分离，返回输出文件路径列表。"""
    from audio_separator.separator import Separator

    os.makedirs(outdir, exist_ok=True)
    t = time.time()
    sep = Separator(model_file_dir=AS_MODELS, output_dir=outdir,
                    output_format="WAV", log_level=30, use_autocast=False)
    sep.load_model(model_filename=model_name)
    say("STAGE:模型 %s 已加载（%.1fs）" % (model_name, time.time() - t))
    t = time.time()
    say("STAGE:正在分离…")
    files = sep.separate(audio)
    say("STAGE:分离完成（%.1fs）" % (time.time() - t))
    out = find_stems(files, outdir)
    if not out:
        raise RuntimeError("未生成分离结果 WAV：" + outdir)
    return out


def separate_as(clip, outdir, tag, engine):
    raw = os.path.join(outdir, tag + "_" + engine + "_raw")
    cands = as_separate(AS_MODEL[engine], clip, raw)
    out = pick(cands, ["instrumental", "karaoke", "no_vocals"])
    if not out:
        raise RuntimeError("未找到伴奏轨：" + raw)
    say("STEM:" + os.path.basename(out))
    return out


def separate_bve2(clip, outdir, tag):
    """官方两步法：普通主唱模型分出「伴奏 + 含和声人声」，
    再用 BVE 从人声里剥出主唱，剩下的和声混回伴奏 —— 和声保留最完整。"""
    d1 = os.path.join(outdir, tag + "_bve2_step1_raw")
    say("STAGE:第一步 1/2 · 分离人声与伴奏…")
    s1 = as_separate(BVE2_VOCALS, clip, d1)
    vocals = pick(s1, ["(vocals)"])
    inst = pick(s1, ["(instrumental)"])
    if not vocals or not inst:
        raise RuntimeError("第一步未得到 Vocals/Instrumental：" + str(s1))

    d2 = os.path.join(outdir, tag + "_bve2_step2_raw")
    say("STAGE:第二步 2/2 · BVE 从人声里剥出背景和声…")
    s2 = as_separate(BVE2_BV, vocals, d2)
    backing = pick(s2, ["(instrumental)", "other"])
    if not backing:
        raise RuntimeError("第二步未得到和声轨：" + str(s2))

    say("STAGE:把和声混回伴奏…")
    mixed = os.path.join(outdir, tag + "_bve2_mixed.wav")
    mix_pcm(inst, backing, mixed)
    say("STEM:%s + %s" % (os.path.basename(inst), os.path.basename(backing)))
    return mixed


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--engine", required=True,
                    choices=["roformer", "kara2", "kara1", "hp6", "hp5", "bve", "bve2"])
    ap.add_argument("--input", required=True)
    ap.add_argument("--seconds", type=float, default=15)
    ap.add_argument("--start", type=float, default=0)
    ap.add_argument("--outdir", required=True)
    ap.add_argument("--tag", required=True)
    args = ap.parse_args()

    os.makedirs(args.outdir, exist_ok=True)
    # audio-separator 构造时会执行 `ffmpeg -version` 检查 PATH，GUI 启动时 PATH 里没有它
    os.environ["PATH"] = os.path.dirname(FFMPEG) + os.pathsep + os.environ.get("PATH", "")
    sys.stderr = open(os.path.join(args.outdir, args.tag + "_stderr.log"),
                      "w", encoding="utf-8", errors="replace")
    t0 = time.time()
    try:
        if args.engine != "roformer":
            ensure_models()
        original = os.path.join(args.outdir, args.tag + "_original.wav")
        say("STAGE:准备试听片段…")
        make_original(args.input, original, args.seconds, args.start)
        say("ORIGINAL:" + original)
        say("STAGE:加载模型…")
        if args.engine == "roformer":
            stem = separate_roformer(original, args.outdir, args.tag)
        elif args.engine == "bve2":
            stem = separate_bve2(original, args.outdir, args.tag)
        else:
            stem = separate_as(original, args.outdir, args.tag, args.engine)
        result = os.path.join(args.outdir, args.tag + "_" + args.engine + "_accompaniment.wav")
        say("STAGE:整理输出…")
        to_pcm(stem, result)
        say("RESULT:" + result)
        say("STAGE:完成，总耗时 %.1fs" % (time.time() - t0))
        say("DONE")
    except Exception:
        say("ERROR:")
        say(traceback.format_exc())
        sys.exit(1)


if __name__ == "__main__":
    main()
