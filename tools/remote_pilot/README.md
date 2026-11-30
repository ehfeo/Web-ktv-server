# 远端 AI 伴奏提取试点 / Remote AI Accompaniment Pilot

本目录是**可选的远端算力方案**：KTV 主机只抽音频流并上传，局域网内另一台带独显的电脑用 ONNX Runtime 跑 UVR MDX-Net `KARA_2` 分离人声，把伴奏以流式 MP3 回传。播放器端零改动，生成的伴奏保存在**源文件同目录**（`<原名> - 伴奏.mp3`），下次点歌直接读本地文件，不再占用算力机。

This folder is an **optional remote-compute pilot**: the KTV PC only extracts the audio stream; a second LAN machine with a GPU runs UVR MDX-Net `KARA_2` through ONNX Runtime and streams back an instrumental MP3. No front-end changes are needed. The result is cached **next to the source file** (`<name> - 伴奏.mp3`), so repeat plays never touch the remote machine.

## 链路 / Data flow

```
浏览器 <audio>  ←  流式 MP3  ←  Go /api/ai-accompaniment  ←  HTTP (LAN)
                                        │  ffmpeg -c:a copy（本机抽流）
                                        ↓
                          远端 acc_server.py:8766（常驻，模型只加载一次）
                                        ↓
                    remote_streaming_demucs.py（KARA_2，DirectML/CUDA/CPU）
```

## 文件 / Files

| 文件 | 用途 |
|---|---|
| `acc_server.py` | 远端常驻服务：`/health`、`/upload`、`/acc`、`/cancel`，纯流式，不落盘 |
| `make_remote_engine.py` | 从用户自备的第三方 `streaming_demucs.py` 生成远端补丁副本（torch 可选 + provider 自适应） |
| `prepare.py` | 远端本机一次性准备：拷贝便携 Python、KARA_2 权重、带 libmp3lame 的 ffmpeg 到纯 ASCII 目录 |
| `restart_server.py` / `start_service.bat` | 以脱离进程方式重启常驻服务（开机不会自动启动） |
| `switch_dml.py` / `get_dml.ps1` | 安装/切换到 `onnxruntime-directml`（无 CUDA toolkit 时用 GPU） |
| `agent_api.py` | 可选：通过远端 RemoteOps Agent 8765 做只读探测/上传/重启 |
| `ev_query.py`、`probe_*.py/ps1`、`inspect_env.py` | 环境探测脚本（一次性排查用） |
| `pilot_client.py`、`bench_backpressure.py`、`smoke_test.py` | 端到端/背压基准/冒烟测试 |

**不入库 / Not committed**：`remote_streaming_demucs.py`（第三方代码副本，本地生成）、`server.log`、模型权重、Python runtime、测试音频。

## 部署 / Deployment

1. 远端建纯 ASCII 目录 `D:\ktv_remote_pilot`，把 `acc_server.py`、`prepare.py`、`restart_server.py` 及生成的 `remote_streaming_demucs.py` 放进去。
2. 远端执行 `python prepare.py`：从本机已有软件复制 Python 3.9 runtime、`UVR_MDXNET_KARA_2.onnx`、带 `libmp3lame` 的 ffmpeg。权重不随仓库分发。
3. 如需 GPU 且没装 CUDA toolkit：执行 `switch_dml.py`（或按 `get_dml.ps1` 下载 cp39 wheel）；`python -c "import onnxruntime; print(onnxruntime.get_available_providers())"` 应含 `DmlExecutionProvider`。
4. 远端双击 `start_service.bat`，浏览器打开 `http://127.0.0.1:8766/health`，应返回 `gpu:true`。
5. 本机 `ktv_config.json` 设置：`aiAccMode: "remote"`、`aiAccRemoteURL: "http://<远端IP>:8766"`、`aiAccRemoteToken` 与远端一致；其余 `aiAcc*` 字段沿用本地模式。改回 `"local"` 即一键回退。
6. 生成引擎的命令：`python make_remote_engine.py "D:\path\to\streaming_demucs.py"`（也可用环境变量 `KTV_TOOLKIT_STREAMING_SCRIPT`）。

## 安全 / Security

- `KTV_PILOT_TOKEN` 默认是演示值 `ktv-pilot-2026`：**仅在可信局域网使用**；正式部署请在远端服务和本机客户端两侧同时设置环境变量为随机口令。
- `agent_api.py` 的密码只从 `AGENT_PWD` 读取，不写文件；RemoteOps Agent 有 fail2ban，连续输错会锁来源 IP。
- 不要把 8765/8766 暴露到公网；远端 Everything HTTP（若有）同样只应绑回环或加认证。

## 缓存与失效 / Cache

伴奏写入源文件目录，文件名 `<原名去扩展名> - 伴奏.mp3`；只有整首推流成功才原子落盘，中途切歌会删除 `.part`。源文件的大小/修改时间变化后伴奏自动失效并重新生成。若希望这些文件不出现在点歌列表，可在曲库扫描处按该后缀过滤。
