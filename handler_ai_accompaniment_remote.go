package main

// AI 伴奏「远端算力」试点：本机抽音频流，KARA_2 分离与 MP3 编码都在
// 局域网高配机的常驻服务上完成。远端不保留任何伴奏文件；返回的 MP3 在
// 本机边推流边写到源文件同目录的 "<原名> - 伴奏.mp3"，下次点同一首直接
// 读本地文件，不再连接远端、不再 ffprobe、不再占算力机磁盘。
//
//   未命中: GET /acc?id=...(流式 MP3) --io.Copy(浏览器 + 本地 .part)--> 重命名落盘
//   命中  : http.ServeContent(本地伴奏文件，支持拖动进度条)
//
// 失败时把配置 aiAccMode 改回 local 即可回到原来的本地推理链路。

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	aiAccMode        = "local" // local | remote
	aiAccRemoteURL   = ""      // 例: http://172.19.1.85:8766
	aiAccRemoteToken = "ktv-pilot-2026"

	// 流式请求没有总超时，完全由浏览器连接的 ctx 控制
	aiAccRemoteClient = &http.Client{
		Transport: &http.Transport{MaxIdleConns: 8, IdleConnTimeout: 30 * time.Second},
	}

	aiAccHealthMu      sync.Mutex
	aiAccHealthChecked time.Time
	aiAccHealthOK      bool
	aiAccHealthMsg     string
)

func aiAccRemoteBase() string {
	return strings.TrimRight(aiAccRemoteURL, "/")
}

// 伴奏直接放在源文件同目录，命名 "<原名> - 伴奏.mp3"，方便按文件夹整理。
const aiAccLocalSuffix = " - 伴奏.mp3"

func aiAccLocalCachePath(absPath string) string {
	return strings.TrimSuffix(absPath, filepath.Ext(absPath)) + aiAccLocalSuffix
}

// aiAccLocalCacheValid 用 mtime 判定伴奏是否仍然对应当前源文件：
// 源文件被替换/改写后 mtime 会更新，旧伴奏自动失效并重新生成。
func aiAccLocalCacheValid(absPath, cachePath string) bool {
	src, err := os.Stat(absPath)
	if err != nil {
		return false
	}
	dst, err := os.Stat(cachePath)
	if err != nil || !dst.Mode().IsRegular() || dst.Size() <= 0 {
		return false
	}
	return !dst.ModTime().Before(src.ModTime())
}

// aiAccServeLocalCache 直接把本地伴奏交给 net/http，支持 Range/断点续播。
func aiAccServeLocalCache(w http.ResponseWriter, r *http.Request, cachePath string) {
	f, err := os.Open(cachePath)
	if err != nil {
		aiAccJSONError(w, 500, "读取本地伴奏失败："+err.Error())
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-AIAcc-Mode", "local-cache")
	w.Header().Set("X-AIAcc-Cache", "hit")
	modTime := time.Time{}
	if st, e := f.Stat(); e == nil {
		modTime = st.ModTime()
	}
	http.ServeContent(w, r, filepath.Base(cachePath), modTime, f)
}

// aiAccRemoteHealth 给 /status 用，10 秒内复用结果，避免每次点按钮都等网络。
func aiAccRemoteHealth() (bool, string) {
	aiAccHealthMu.Lock()
	defer aiAccHealthMu.Unlock()
	if time.Since(aiAccHealthChecked) < 10*time.Second {
		return aiAccHealthOK, aiAccHealthMsg
	}
	aiAccHealthChecked = time.Now()
	aiAccHealthOK, aiAccHealthMsg = false, "未配置 aiAccRemoteURL"
	if aiAccRemoteURL == "" {
		return false, aiAccHealthMsg
	}
	cli := &http.Client{Timeout: 4 * time.Second}
	resp, err := cli.Get(aiAccRemoteBase() + "/health")
	if err != nil {
		aiAccHealthMsg = "远端伴奏服务不可达：" + err.Error()
		return false, aiAccHealthMsg
	}
	defer resp.Body.Close()
	var s struct {
		OK        bool     `json:"ok"`
		Model     string   `json:"model"`
		Providers []string `json:"providers"`
		GPU       bool     `json:"gpu"`
	}
	if json.NewDecoder(resp.Body).Decode(&s) != nil || !s.OK {
		aiAccHealthMsg = "远端伴奏服务返回异常"
		return false, aiAccHealthMsg
	}
	aiAccHealthOK = true
	aiAccHealthMsg = fmt.Sprintf("远端 %s providers=%v gpu=%v", s.Model, s.Providers, s.GPU)
	return true, aiAccHealthMsg
}

// probeAudioInfo 一次 ffprobe 同时拿编码格式与码率（复用全局互斥，别和曲库探测抢机械盘）。
func probeAudioInfo(path string) (string, int64) {
	ffprobeMutex.Lock()
	defer ffprobeMutex.Unlock()

	codec := ""
	var bps int64
	cmd := exec.Command(getFFprobePath(), "-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=codec_name,bit_rate", "-of", "default=nw=1:nk=1", path)
	if out, err := cmd.Output(); err == nil {
		for _, line := range strings.Split(string(out), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || line == "N/A" {
				continue
			}
			if v, e := strconv.ParseInt(line, 10, 64); e == nil {
				if v > 0 {
					bps = v
				}
			} else if codec == "" {
				codec = line
			}
		}
	}
	if bps <= 0 {
		cmd2 := exec.Command(getFFprobePath(), "-v", "error",
			"-show_entries", "format=bit_rate", "-of", "default=nw=1:nk=1", path)
		if out, err := cmd2.Output(); err == nil {
			if v, e := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64); e == nil {
				bps = v
			}
		}
	}
	return strings.ToLower(codec), bps
}

// aiAccCopyableCodec: 这些编码可以原样塞进 matroska（不重编码、不占本机 CPU）。
// 其余（wma/ape/dsd/pcm 冷门格式等）先在本机解码成 FLAC 再上传，保证远端 ffmpeg 一定读得了。
func aiAccCopyableCodec(c string) bool {
	switch c {
	case "aac", "mp3", "flac", "ac3", "eac3", "dts", "dca", "truehd",
		"mlp", "opus", "vorbis", "alac", "tta", "wavpack":
		return true
	}
	return false
}

func aiAccRemoteUpload(ctx context.Context, absPath, codec string, kbps int) (string, error) {
	args := []string{"-v", "error", "-nostdin", "-i", absPath,
		"-map", "0:a:0", "-vn"}
	how := "copy"
	if aiAccCopyableCodec(codec) {
		args = append(args, "-c:a", "copy", "-f", "matroska")
	} else {
		how = "flac"
		args = append(args, "-c:a", "flac", "-ar", "44100", "-ac", "2", "-f", "matroska")
	}
	args = append(args, "pipe:1")

	cmd := exec.CommandContext(ctx, getFFmpegPath(), args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return "", err
	}

	u := aiAccRemoteBase() + "/upload?kbps=" + strconv.Itoa(kbps) +
		"&name=" + url.QueryEscape(filepath.Base(absPath))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, stdout)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return "", err
	}
	req.Header.Set("X-KTV-Token", aiAccRemoteToken)
	req.Header.Set("Content-Type", "application/octet-stream")

	t0 := time.Now()
	resp, err := aiAccRemoteClient.Do(req)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return "", err
	}
	defer resp.Body.Close()
	if werr := cmd.Wait(); werr != nil {
		log.Printf("[AI伴奏/远端] 本机抽音频流退出: %v", werr)
	}

	var res struct {
		OK    bool   `json:"ok"`
		ID    string `json:"id"`
		Bytes int64  `json:"bytes"`
		Error string `json:"error"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return "", fmt.Errorf("解析上传响应失败: %v", err)
	}
	if resp.StatusCode != http.StatusOK || !res.OK || res.ID == "" || res.Bytes <= 0 {
		return "", fmt.Errorf("HTTP %d %s", resp.StatusCode, res.Error)
	}
	log.Printf("[AI伴奏/远端] 上传完成: codec=%s 方式=%s bytes=%d 耗时=%.2fs id=%s",
		codec, how, res.Bytes, time.Since(t0).Seconds(), res.ID)
	return res.ID, nil
}

func aiAccRemoteStream(ctx context.Context, w http.ResponseWriter,
	id string, kbps int, fileName, cachePath string) {
	u := aiAccRemoteBase() + "/acc?id=" + url.QueryEscape(id)
	t0 := time.Now()

	// 持久模式下切歌会立刻用新 URL 发起请求，此时远端上一首往往还在收尾。
	// 与本地模式一样短暂排队，而不是把 429 直接甩给 <audio>。
	var resp *http.Response
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			aiAccJSONError(w, 502, "构造远端请求失败："+err.Error())
			return
		}
		req.Header.Set("X-KTV-Token", aiAccRemoteToken)
		resp, err = aiAccRemoteClient.Do(req)
		if err != nil {
			if ctx.Err() == nil {
				aiAccJSONError(w, 502, "连接远端伴奏服务失败："+err.Error())
			}
			return
		}
		if resp.StatusCode == http.StatusTooManyRequests {
			resp.Body.Close()
			resp = nil
			if attempt >= 12 {
				aiAccJSONError(w, 429, "远端伴奏服务忙，请稍候再试")
				return
			}
			log.Printf("[AI伴奏/远端] 远端仍在收尾上一首，排队 %d/12", attempt+1)
			select {
			case <-time.After(time.Second):
				continue
			case <-ctx.Done():
				return
			}
		}
		break
	}
	defer resp.Body.Close()
	defer func() {
		// 浏览器断开时顺手让远端在段边界停掉推理，别白算整首
		if ctx.Err() != nil {
			creq, e := http.NewRequest(http.MethodPost,
				aiAccRemoteBase()+"/cancel?id="+url.QueryEscape(id), nil)
			if e == nil {
				creq.Header.Set("X-KTV-Token", aiAccRemoteToken)
				cli := &http.Client{Timeout: 2 * time.Second}
				if cr, e2 := cli.Do(creq); e2 == nil {
					cr.Body.Close()
				}
			}
		}
	}()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		aiAccJSONError(w, 502, fmt.Sprintf("远端推理失败 (HTTP %d): %s",
			resp.StatusCode, strings.TrimSpace(string(b))))
		return
	}

	w.Header().Set("Content-Type", "audio/mpeg")
	w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate")
	w.Header().Set("Pragma", "no-cache")
	w.Header().Set("Connection", "close")
	w.Header().Set("Accept-Ranges", "none")
	w.Header().Set("X-AIAcc-Model", aiAccModel)
	w.Header().Set("X-AIAcc-Bitrate", strconv.Itoa(kbps)+"k")
	w.Header().Set("X-AIAcc-Mode", "remote")
	if p := resp.Header.Get("X-AIAcc-Provider"); p != "" {
		w.Header().Set("X-AIAcc-Provider", p)
	}
	w.WriteHeader(http.StatusOK)

	// 边推给浏览器边写本地文件；只有整首完整推完才改名为正式伴奏，
	// 中途切歌/断连留下的 .part 会被删除，不会污染曲库目录。
	tmpPath := cachePath + ".part"
	_ = os.Remove(tmpPath)
	var cf *os.File
	if f, e := os.Create(tmpPath); e == nil {
		cf = f
	} else {
		log.Printf("[AI伴奏/远端] 本地伴奏文件创建失败，本次只推流不保存: %v", e)
	}
	dst := io.Writer(aiAccFlushWriter{w: w})
	if cf != nil {
		dst = io.MultiWriter(dst, cf)
	}
	n, copyErr := io.Copy(dst, resp.Body)
	if cf != nil {
		_ = cf.Close()
		if copyErr == nil && n > 0 {
			_ = os.Remove(cachePath) // 覆盖源文件更新后留下的旧伴奏
			if e := os.Rename(tmpPath, cachePath); e != nil {
				log.Printf("[AI伴奏/远端] 伴奏落盘失败: %v", e)
				_ = os.Remove(tmpPath)
			} else {
				log.Printf("[AI伴奏/远端] 伴奏已保存到源文件目录: %s", cachePath)
			}
		} else {
			_ = os.Remove(tmpPath)
		}
	}
	log.Printf("[AI伴奏/远端] 推流结束: file=%s bytes=%d 首字节到结束=%.2fs err=%v",
		fileName, n, time.Since(t0).Seconds(), copyErr)
}

// AIAccompanimentRemoteHandler remote 模式入口；与本地模式共用并发闸门/忙状态。
func AIAccompanimentRemoteHandler(w http.ResponseWriter, r *http.Request) {
	if aiAccRemoteURL == "" {
		aiAccJSONError(w, 503, "aiAccMode=remote 但未配置 aiAccRemoteURL")
		return
	}
	absPath := aiAccResolvePath(r.URL.Query().Get("name"), r.URL.Query().Get("p"))
	if absPath == "" {
		http.Error(w, "文件未找到", 404)
		return
	}

	// 本地伴奏优先：连 ffprobe 和远端都不碰，直接把文件交给 net/http（可 seek）
	cachePath := aiAccLocalCachePath(absPath)
	if aiAccLocalCacheValid(absPath, cachePath) {
		log.Printf("[AI伴奏/远端] 本地伴奏命中，跳过远端: %s", cachePath)
		aiAccServeLocalCache(w, r, cachePath)
		return
	}

	// 切歌时旧连接刚断、远端任务可能还在收尾，短暂排队而不是直接 429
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

	codec, srcBps := probeAudioInfo(absPath)
	kbps := decideAccBitrate(srcBps)
	log.Printf("[AI伴奏/远端] 开始: file=%s codec=%s 源码率=%dkbps 输出=%dkbps 远端=%s",
		filepath.Base(absPath), codec, srcBps/1000, kbps, aiAccRemoteURL)

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	id, err := aiAccRemoteUpload(ctx, absPath, codec, kbps)
	if err != nil {
		if ctx.Err() == nil {
			aiAccJSONError(w, 502, "上传音频到远端失败："+err.Error())
		}
		return
	}
	aiAccRemoteStream(ctx, w, id, kbps, filepath.Base(absPath), cachePath)
}
