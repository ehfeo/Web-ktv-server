# AI 伴奏试听器 / Karaoke A/B Tester

一个独立的小窗口工具（不接入 KTV 主程序），用来在同一片段上对比不同人声分离模型对**背景和声**的保留效果。

A standalone Tkinter A/B tester (not part of the main KTV server) for comparing how well different vocal-removal models preserve backing vocals on the same audio clip.

## 用法 / Usage

双击 `启动.bat`（若系统 Python 路径不同，手动执行 `python karaoke_gui.pyw`）。选择歌曲、起始秒数、片段长度和引擎，点「开始分离」；结果列表可双击播放，也可「A/B 试听」对比原曲。

## 引擎 / Engines

| 参数 | 模型 | 说明 |
|---|---|---|
| `kara2` | UVR MDX-Net KARA_2 | KTV 当前使用；保留和声，高频略糊，CPU 可实时 |
| `kara1` | UVR MDX-Net KARA | 一代 karaoke 模型，对照用 |
| `hp5` / `hp6` | 5_HP / 6_HP-Karaoke-UVR | VR 架构，和声保留程度不同 |
| `bve` | UVR-BVE-4B_SN | 背景和声专用模型（单步） |
| `bve2` | Kim_Vocal_2 + BVE | 两步法：先分人声，再从人声剥和声并混回伴奏 |
| `roformer` | Mel-Band RoFormer Karaoke | 质量高但 CPU 约 4~8 倍实时，适合离线试听 |

## 说明 / Notes

- `separate_worker.py` 里的 Python / ffmpeg / 模型路径是**作者本机的实测配置**，换机器需按实际安装位置修改。
- `ensure_models()` 会用 NTFS 硬链接把散落在各软件目录的权重映射到 `F:\VocalRemove\uvr5_models`；权重文件和 `outputs/` 试听产物均不在仓库中。
- 推理由独立子进程执行，GUI 不会卡死；输出统一为 PCM s16le / 44.1 kHz / 立体声。
