package main

// AI 伴奏提取：把「伴奏流式提取-轻量版」工具包的 UVR MDX-Net 和声模型
// （mdx_kara2，只去主唱、保留背景和声）接入 KTV 的实时播放链路。
//
// 链路：
//   <audio src=/api/ai-accompaniment?name=X>
//     ← HTTP 流式 MP3
//     ← ffmpeg(libmp3lame, 码率按源文件决定)
//     ← Go 按帧拆出伴奏轨（工具包 stdout 是「多轨交错 int16 PCM」）
//     ← runtime/python/python.exe streaming_demucs.py --model mdx_kara2
//
// 工具包本身不做任何修改，路径/模型/预缓冲均可在 ktv_config.json 配置。

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	// 各项均有默认值；ktv_config.json 里的 aiAcc* 可覆盖
	aiAccEnabled      = true
	aiAccToolDir      = ""
	aiAccModel        = "mdx_kara2" // 保留和声（KTV 用）；另一可选值 mdx_inst_hq3（干净伴奏）
	aiAccPrebufferSec = 2           // 先攒几秒再开播；MDX 首段约 4.4s，设 2s 不额外增加首声延迟
	aiAccMaxBitrateK  = 320         // 源码率高于此值 → 降到 aiAccCapBitrateK
	aiAccCapBitrateK  = 256
	aiAccKeepWav      = false // 工具包会往 outputs 写整曲 WAV；默认任务结束后清掉本次新增的

	// CPU 推理吃满全部核心，全局只允许一个分离任务
	aiAccSem = make(chan struct{}, 1)

	aiAccBusy   bool
	aiAccBusyMu sync.Mutex
)

const (
	aiAccChunkFrames  = 8192 // 每次从 python stdout 读取的帧数（须为 frame_bytes 的整数倍粒度）
	aiAccPCMBufBlocks = 128  // 缓冲块数上限，形成背压，避免内存无限增长
	aiAccStartTimeout = 90 * time.Second
)

// aiPCMLayout 描述工具包 stdout 的多轨交错布局：
// 每一音频帧依次排列 S 条轨道，每条轨道 channels 个 int16 样本。
type aiPCMLayout struct {
	FrameBytes int   // 每帧总字节数 = channels*2*stems
	Rate       int   // 采样率
	Channels   int   // 声道数
	Stems      int   // 轨道数
	SelIdx     []int // 需要保留（求和）的轨道下标：所有非 vocals 轨
}

var aiAccDefaultLayout = aiPCMLayout{
	FrameBytes: 8, Rate: 44100, Channels: 2, Stems: 2, SelIdx: []int{0},
}

// ---------- 纯函数（便于单测） ----------

var aiAccLameBitrates = []int{32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320}

// nearestLameBitrate 取「不低于目标值」的最近合法 MP3 码率档。
func nearestLameBitrate(kbps int) int {
	for _, b := range aiAccLameBitrates {
		if b >= kbps {
			return b
		}
	}
	return 320
}

// decideAccBitrate 按用户规则决定输出码率：
//   - 源码率未知 / 无损 / 高于 320kbps → 256kbps
//   - 其余按源原码率（向上对齐到 libmp3lame 合法档位）
//
// 注意：分离后的音频已经是模型重算出的 PCM，必然要重新编码，无法流拷贝。
func decideAccBitrate(srcBps int64) int {
	if srcBps <= 0 {
		return aiAccCapBitrateK
	}
	kbps := int((srcBps + 999) / 1000)
	if kbps > aiAccMaxBitrateK {
		return aiAccCapBitrateK
	}
	if kbps < 32 {
		kbps = 32
	}
	return nearestLameBitrate(kbps)
}

// pickAccompanimentPCM 从多轨交错 PCM 中抽出伴奏（非 vocals 轨求和，int32 累加防削顶）。
func pickAccompanimentPCM(in []byte, l aiPCMLayout) []byte {
	if l.FrameBytes <= 0 || l.Channels <= 0 || len(l.SelIdx) == 0 {
		return nil
	}
	frames := len(in) / l.FrameBytes
	out := make([]byte, frames*l.Channels*2)
	stemStride := l.Channels * 2
	for f := 0; f < frames; f++ {
		base := f * l.FrameBytes
		for c := 0; c < l.Channels; c++ {
			var sum int32
			for _, s := range l.SelIdx {
				off := base + s*stemStride + c*2
				if off+2 > len(in) {
					continue
				}
				sum += int32(int16(binary.LittleEndian.Uint16(in[off:])))
			}
			if sum > 32767 {
				sum = 32767
			} else if sum < -32768 {
				sum = -32768
			}
			binary.LittleEndian.PutUint16(out[(f*l.Channels+c)*2:], uint16(int16(sum)))
		}
	}
	return out
}

// ---------- 工具包与文件解析 ----------

func aiAccToolkitPaths() (python, script, outDir string, err error) {
	if aiAccToolDir == "" {
		return "", "", "", fmt.Errorf("未配置 aiAccToolDir（伴奏工具包根目录）")
	}
	py := filepath.Join(aiAccToolDir, "runtime", "python", "python.exe")
	if _, e := os.Stat(py); e != nil {
		py = filepath.Join(aiAccToolDir, "runtime", "python.exe")
		if _, e2 := os.Stat(py); e2 != nil {
			return "", "", "", fmt.Errorf("未找到内置 Python 运行时: %s", py)
		}
	}
	sc := filepath.Join(aiAccToolDir, "streaming_demucs.py")
	if _, e := os.Stat(sc); e != nil {
		return "", "", "", fmt.Errorf("未找到 streaming_demucs.py: %s", sc)
	}
	// ONNX 模型校验（torch 系模型走 torch_cache，不在此检查）
	onnx := map[string]string{
		"mdx_kara2":    "UVR_MDXNET_KARA_2.onnx",
		"mdx_inst_hq3": "UVR-MDX-NET-Inst_HQ_3.onnx",
	}
	if f, ok := onnx[aiAccModel]; ok {
		mp := filepath.Join(aiAccToolDir, "models", f)
		if _, e := os.Stat(mp); e != nil {
			return "", "", "", fmt.Errorf("缺少模型文件: %s", mp)
		}
	}
	return py, sc, filepath.Join(aiAccToolDir, "outputs"), nil
}

// aiAccResolvePath 优先按曲库名查找，找不到时回退 Everything 绝对路径。
// 与 StreamHandler / DownloadHandler 的约定保持一致。
func aiAccResolvePath(name, p string) string {
	if i := strings.Index(name, "?"); i != -1 {
		name = name[:i]
	}
	if name != "" {
		if fp := findMediaFile(name); fp != "" && reviewFileAllowed(fp) {
			return fp
		}
	}
	if i := strings.Index(p, "?"); i != -1 {
		p = p[:i]
	}
	if everythingEnabled && p != "" {
		if fi, e := os.Stat(p); e == nil && !fi.IsDir() && mediaExtSupported(p) {
			return p
		}
	}
	return ""
}

// probeAudioBitrate 读原音频流码率；复用 ffprobeMutex 避免与曲库探测争抢机械盘磁头。
func probeAudioBitrate(path string) int64 {
	ffprobeMutex.Lock()
	defer ffprobeMutex.Unlock()

	cmd := exec.Command(getFFprobePath(), "-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=bit_rate", "-of", "default=nw=1:nk=1", path)
	if out, err := cmd.Output(); err == nil {
		s := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
		if v, e := strconv.ParseInt(s, 10, 64); e == nil && v > 0 {
			return v
		}
	}
	// 无损/无 stream bit_rate 时退回整体码率（通常远高于 320k，按上限档处理）
	cmd2 := exec.Command(getFFprobePath(), "-v", "error",
		"-show_entries", "format=bit_rate", "-of", "default=nw=1:nk=1", path)
	if out, err := cmd2.Output(); err == nil {
		s := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
		if v, e := strconv.ParseInt(s, 10, 64); e == nil && v > 0 {
			return v
		}
	}
	return 0
}

// ---------- 辅助 ----------

func aiAccJSONError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]interface{}{"success": false, "message": msg})
}

type aiAccFlushWriter struct{ w http.ResponseWriter }

func (f aiAccFlushWriter) Write(p []byte) (int, error) {
	n, err := f.w.Write(p)
	if fl, ok := f.w.(http.Flusher); ok {
		fl.Flush()
	}
	return n, err
}

// aiAccKillTree 客户端断开时连坐杀掉 python 拉起的 ffmpeg 解码子进程。
func aiAccKillTree(pid int) {
	c := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pid))
	c.Stdout = io.Discard
	c.Stderr = io.Discard
	_ = c.Run()
}

func aiAccWavSnapshot(dir string) map[string]struct{} {
	m := make(map[string]struct{})
	ents, err := os.ReadDir(dir)
	if err != nil {
		return m
	}
	for _, e := range ents {
		if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".wav") {
			m[e.Name()] = struct{}{}
		}
	}
	return m
}

func aiAccCleanNewWavs(dir string, before map[string]struct{}) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range ents {
		if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".wav") {
			continue
		}
		if _, ok := before[e.Name()]; ok {
			continue
		}
		if e2 := os.Remove(filepath.Join(dir, e.Name())); e2 == nil {
			log.Printf("[AI伴奏] 清理本次产物: %s", e.Name())
		}
	}
}

func aiAccSetBusy(v bool) {
	aiAccBusyMu.Lock()
	aiAccBusy = v
	aiAccBusyMu.Unlock()
}

// AIAccompanimentStatusHandler GET /api/ai-accompaniment/status
// 前端用 enabled/available/busy 决定按钮是否可点；remote 模式下 available
// 取决于远端常驻服务，而不是本机工具包目录。
func AIAccompanimentStatusHandler(w http.ResponseWriter, r *http.Request) {
	_, _, _, err := aiAccToolkitPaths()
	aiAccBusyMu.Lock()
	busy := aiAccBusy
	aiAccBusyMu.Unlock()
	available := err == nil
	reason := ""
	if err != nil {
		reason = err.Error()
	}
	if aiAccMode == "remote" {
		available, reason = aiAccRemoteHealth()
		if available {
			reason = ""
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"enabled":   aiAccEnabled,
		"available": available,
		"reason":    reason,
		"model":     aiAccModel,
		"busy":      busy,
		"mode":      aiAccMode,
		"remote":    aiAccRemoteURL,
		"toolDir":   aiAccToolDir,
		"prebuffer": aiAccPrebufferSec,
	})
}

// AIAccompanimentHandler GET /api/ai-accompaniment?name=X[&p=<绝对路径>]
// 返回流式 MP3（无 Content-Length，浏览器按直播流播放，不可 seek）。
func AIAccompanimentHandler(w http.ResponseWriter, r *http.Request) {
	if !aiAccEnabled {
		aiAccJSONError(w, 503, "AI 伴奏提取未启用（ktv_config.json 的 aiAccEnabled=false）")
		return
	}
	// 远端算力试点：同一个 URL、同一套前端开关，只是把推理搬到局域网高配机
	if aiAccMode == "remote" {
		AIAccompanimentRemoteHandler(w, r)
		return
	}
	py, script, outDir, err := aiAccToolkitPaths()
	if err != nil {
		aiAccJSONError(w, 503, "AI 伴奏工具包不可用："+err.Error())
		return
	}

	absPath := aiAccResolvePath(r.URL.Query().Get("name"), r.URL.Query().Get("p"))
	if absPath == "" {
		http.Error(w, "文件未找到", 404)
		return
	}

	// 并发闸门：CPU 推理吃满全部核心，同时只允许一首。
	// 「模式保持」下切歌会立刻用新 URL 发起请求，此时上一首的连接刚断开、旧任务往往
	// 还没释放闸门，所以这里短暂排队等待旧任务退出，而不是直接返回 429。
	select {
	case aiAccSem <- struct{}{}:
	case <-time.After(8 * time.Second):
		aiAccJSONError(w, 429, "已有 AI 伴奏提取任务在运行，请稍候再试")
		return
	case <-r.Context().Done():
		return
	}
	defer func() { <-aiAccSem }()
	aiAccSetBusy(true)
	defer aiAccSetBusy(false)

	srcBps := probeAudioBitrate(absPath)
	kbps := decideAccBitrate(srcBps)
	log.Printf("[AI伴奏] 开始: file=%s 源码率=%dkbps 输出=%dkbps model=%s",
		filepath.Base(absPath), srcBps/1000, kbps, aiAccModel)

	before := aiAccWavSnapshot(outDir)
	defer func() {
		if !aiAccKeepWav {
			aiAccCleanNewWavs(outDir, before)
		}
	}()

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// ---- 1. 拉起 Python 流式推理进程（单次模式，一首歌一个进程，切歌即停） ----
	pyCmd := exec.CommandContext(ctx, py, "-u", script, absPath,
		"--model", aiAccModel, "--source", "accompaniment", "--device", "cpu")
	pyCmd.Dir = aiAccToolDir
	pyCmd.Env = append(os.Environ(),
		"PYTHONNOUSERSITE=1", "PYTHONIOENCODING=utf-8", "PYTHONUTF8=1")
	pyStdout, e1 := pyCmd.StdoutPipe()
	pyStderr, e2 := pyCmd.StderrPipe()
	if e1 != nil || e2 != nil {
		aiAccJSONError(w, 500, "创建推理进程管道失败")
		return
	}
	if err := pyCmd.Start(); err != nil {
		aiAccJSONError(w, 500, "启动 AI 推理进程失败: "+err.Error())
		return
	}
	defer func() { _ = pyCmd.Wait() }()
	go func() {
		<-ctx.Done()
		if pyCmd.Process != nil {
			aiAccKillTree(pyCmd.Process.Pid)
		}
	}()

	// ---- 2. 从 stderr 的 JSON 状态里取 PCM 布局（sources 消息） ----
	var layout aiPCMLayout
	var layoutOnce sync.Once
	layoutReady := make(chan struct{})
	setLayout := func(l aiPCMLayout) {
		layoutOnce.Do(func() {
			layout = l
			close(layoutReady)
		})
	}
	go func() {
		defer setLayout(aiAccDefaultLayout) // 引擎异常退出时也放行，避免死等
		sc := bufio.NewScanner(pyStderr)
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			var m struct {
				Type    string `json:"type"`
				Message string `json:"message"`
				PCM     struct {
					Stems      []string `json:"stems"`
					FrameBytes int      `json:"frame_bytes"`
					Rate       int      `json:"rate"`
					Channels   int      `json:"channels"`
				} `json:"pcm"`
			}
			if json.Unmarshal([]byte(line), &m) != nil {
				continue
			}
			switch m.Type {
			case "sources":
				l := aiAccDefaultLayout
				if m.PCM.FrameBytes > 0 {
					l.FrameBytes = m.PCM.FrameBytes
				}
				if m.PCM.Rate > 0 {
					l.Rate = m.PCM.Rate
				}
				if m.PCM.Channels > 0 {
					l.Channels = m.PCM.Channels
				}
				if len(m.PCM.Stems) > 0 {
					l.Stems = len(m.PCM.Stems)
					sel := make([]int, 0, l.Stems)
					for i, s := range m.PCM.Stems {
						if !strings.EqualFold(s, "vocals") {
							sel = append(sel, i)
						}
					}
					if len(sel) > 0 {
						l.SelIdx = sel
					}
				}
				setLayout(l)
				log.Printf("[AI伴奏] 引擎就绪: %d轨 %dHz %d声道 frame=%dB 伴奏轨=%v",
					l.Stems, l.Rate, l.Channels, l.FrameBytes, l.SelIdx)
			case "stage", "model_loaded", "playing", "done":
				log.Printf("[AI伴奏] %s", line)
			case "error":
				log.Printf("[AI伴奏] 引擎报错: %s", m.Message)
			}
			// progress 消息很密集，不逐条打日志
		}
	}()

	// ---- 3. stdout 拆轨 → 单路 PCM 块，带预缓冲与背压 ----
	pcmCh := make(chan []byte, aiAccPCMBufBlocks)
	ready := make(chan struct{})
	var readyOnce sync.Once
	markReady := func() { readyOnce.Do(func() { close(ready) }) }

	go func() {
		defer close(pcmCh)
		defer markReady()
		select {
		case <-layoutReady:
		case <-ctx.Done():
			return
		}
		buf := make([]byte, aiAccChunkFrames*layout.FrameBytes)
		preNeed := int(float64(aiAccPrebufferSec) * float64(layout.Rate) / float64(aiAccChunkFrames))
		if preNeed < 1 {
			preNeed = 1
		}
		if maxNeed := aiAccPCMBufBlocks - 8; preNeed > maxNeed {
			preNeed = maxNeed // 不能超过 channel 容量，否则永远攒不满
		}
		count := 0
		for {
			n, err := io.ReadFull(pyStdout, buf)
			if n > 0 {
				valid := n - n%layout.FrameBytes // 尾部不足一整帧的字节丢弃
				if valid > 0 {
					out := pickAccompanimentPCM(buf[:valid], layout)
					select {
					case pcmCh <- out:
						count++
						if count >= preNeed {
							markReady()
						}
					case <-ctx.Done():
						return
					}
				}
			}
			if err != nil {
				if err != io.EOF && err != io.ErrUnexpectedEOF {
					log.Printf("[AI伴奏] 读取推理输出异常: %v", err)
				}
				return
			}
		}
	}()

	// ---- 4. 等引擎就绪 + 预缓冲，再启动编码，避免前端一上来就断流 ----
	select {
	case <-layoutReady:
	case <-ctx.Done():
		return
	case <-time.After(aiAccStartTimeout):
		aiAccJSONError(w, 504, "AI 引擎启动超时（模型加载失败？）")
		return
	}
	select {
	case <-ready:
	case <-ctx.Done():
		return
	case <-time.After(aiAccStartTimeout):
		log.Printf("[AI伴奏] 预缓冲超时，直接开始推流")
	}

	// ---- 5. ffmpeg: s16le PCM → 流式 MP3 ----
	ffCmd := exec.CommandContext(ctx, getFFmpegPath(),
		"-v", "error",
		"-f", "s16le", "-ar", strconv.Itoa(layout.Rate),
		"-ac", strconv.Itoa(layout.Channels), "-i", "pipe:0",
		"-c:a", "libmp3lame", "-b:a", strconv.Itoa(kbps)+"k",
		"-write_xing", "0", "-id3v2_version", "0",
		"-f", "mp3", "pipe:1")
	ffCmd.Stderr = os.Stderr
	ffStdin, e3 := ffCmd.StdinPipe()
	ffStdout, e4 := ffCmd.StdoutPipe()
	if e3 != nil || e4 != nil {
		aiAccJSONError(w, 500, "创建编码进程管道失败")
		return
	}
	if err := ffCmd.Start(); err != nil {
		aiAccJSONError(w, 500, "启动音频编码失败: "+err.Error())
		return
	}
	defer func() { _ = ffCmd.Wait() }()

	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Connection", "close")
	w.Header().Set("Accept-Ranges", "none") // 实时生成，不支持 seek
	w.Header().Set("X-AIAcc-Model", aiAccModel)
	w.Header().Set("X-AIAcc-Bitrate", strconv.Itoa(kbps)+"k")
	w.WriteHeader(http.StatusOK)

	go func() {
		defer ffStdin.Close()
		for {
			select {
			case b, ok := <-pcmCh:
				if !ok {
					return
				}
				if _, err := ffStdin.Write(b); err != nil {
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()

	n, copyErr := io.Copy(aiAccFlushWriter{w: w}, ffStdout)
	log.Printf("[AI伴奏] 推流结束: file=%s bytes=%d err=%v", filepath.Base(absPath), n, copyErr)
}
