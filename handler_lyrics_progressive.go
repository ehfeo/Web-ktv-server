package main

import (
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 渐进式在线歌词搜索。
//
// 旧逻辑是串行逐个接口尝试，一个接口不稳定（8s 超时、部分源内部还有 2~3 次串行请求）
// 就会把整条链拖到几十秒，且要等所有源都返回后才比较匹配度。
// 现在所有源并发发起：
//   - 第一个有效结果立刻返回给前端并写入缓存/.lrc；
//   - 后台继续收集陆续返回的结果，跨源比较匹配度，明显更优才刷新；
//   - 前端通过 /api/lyrics/refresh 轮询 revision，感知后续刷新。
//
// 现有各歌词源函数签名 (title, artist, duration) -> lrc 保持不变，
// 跨源匹配度由 LRC 自身的 [ti:]/[ar:] 标签、时间轴覆盖度和歌词行数推导，
// 因此不需要改动任何一个已有 provider。

const (
	lyricFirstResultWait   = 7 * time.Second  // 首个结果最长等待，超时先返回空，后台继续跑
	lyricProgressiveWindow = 20 * time.Second // 后台继续收集更优结果的窗口
	lyricRefreshMinGain    = 5.0              // 至少提升这么多分才刷新，避免来回抖动
	lyricMinTitleSim       = 0.35             // 歌名相似度低于此值视为错配，直接丢弃
)

type lyricHit struct {
	source string
	lyrics string
	score  float64
}

type lyricProviderJob struct {
	source string
	fetch  func(title, artist string, duration float64) string
}

// lyricProviderJobs 并发发起的全部歌词源。顺序只影响同分时的稳定性（先到先采用）。
func lyricProviderJobs() []lyricProviderJob {
	return []lyricProviderJob{
		{"qq", lyricFetchQQHit},
		{"netease", lyricFetchNeteaseHit},
		{"ttplayer", lyricSearchTTPlayer}, // 千千静听协议（QianQian Plus）
		{"lrclib", lyricSearchLrclib},
		{"kugou", lyricSearchKugou},
		{"kuwo", lyricSearchKuwo},
		{"migu", lyricSearchMigu},
		{"lrccx", lyricFetchLrcCxHit},
	}
}

// ---- 把原来的多步串行调用包装成单一 fetch，供并发调度 ----

func lyricFetchQQHit(title, artist string, duration float64) string {
	cands := lyricGatherCandidates(title, artist)
	if len(cands) == 0 {
		return ""
	}
	best := lyricPickBest(cands, title, artist, duration)
	if best == nil {
		return ""
	}
	lrc, err := lyricFetchQQ(best.Mid)
	if err != nil || !lyricHasTimestamps(lrc) {
		return ""
	}
	return strings.TrimSpace(lrc)
}

func lyricFetchNeteaseHit(title, artist string, duration float64) string {
	cands := lyricGatherNeteaseCandidates(title, artist)
	if len(cands) == 0 {
		return ""
	}
	best := lyricPickBestNetease(cands, title, artist, duration)
	if best == nil {
		return ""
	}
	lrc, err := lyricFetchNetease(best.Id)
	if err != nil || !lyricHasTimestamps(lrc) {
		return ""
	}
	return strings.TrimSpace(lrc)
}

func lyricFetchLrcCxHit(title, artist string, duration float64) string {
	if artist != "" {
		if lrc, err := lyricSearchLrcCx(title, artist); err == nil && lrc != "" {
			return strings.TrimSpace(lrc)
		}
	}
	lrc, err := lyricSearchLrcCx(title, "")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(lrc)
}

// ---- 跨源匹配度 ----

func lyricLRCTag(lrc, key string) string {
	for _, m := range lyricLrcTagRe.FindAllStringSubmatch(lrc, -1) {
		if strings.EqualFold(m[1], key) {
			return strings.TrimSpace(m[2])
		}
	}
	return ""
}

// lyricLRCStats 统计带时间轴的行数与最后一句时间，用于质量分和时长近似。
func lyricLRCStats(lrc string) (lines int, lastSec float64) {
	for _, m := range lyricTimeRe.FindAllStringSubmatch(lrc, -1) {
		lines++
		min, _ := strconv.Atoi(m[1])
		sec, _ := strconv.Atoi(m[2])
		t := float64(min*60 + sec)
		if m[3] != "" {
			frac, _ := strconv.Atoi(m[3])
			div := math.Pow(10, float64(len(m[3])))
			t += float64(frac) / div
		}
		if t > lastSec {
			lastSec = t
		}
	}
	return lines, lastSec
}

// lyricScoreHit 用歌词自身信息给跨源结果打分：
// 歌名相似度为绝对主导，其次歌手、时长合理性、歌词行数；有 [ti:] 标签的来源更可信。
// 返回 (分数, 是否有效)。
func lyricScoreHit(h lyricHit, title, artist string, duration float64) (float64, bool) {
	tagTitle := lyricLRCTag(h.lyrics, "ti")
	tagArtist := lyricLRCTag(h.lyrics, "ar")
	candTitle, candArtist := tagTitle, tagArtist
	if candTitle == "" {
		candTitle = title // 服务端直接匹配、无元标签时视为同名
	}
	if candArtist == "" {
		candArtist = artist
	}

	titleSim := lyricSimilarity(lyricCleanName(title), lyricCleanName(candTitle))
	if titleSim < lyricMinTitleSim {
		return 0, false
	}

	artistSim := 1.0
	if artist != "" {
		artistSim = 0.0
		normArtist := lyricCleanName(artist)
		for _, part := range strings.FieldsFunc(candArtist, func(r rune) bool {
			return r == '/' || r == '、' || r == ',' || r == '&' || r == ' '
		}) {
			if s := lyricSimilarity(normArtist, lyricCleanName(part)); s > artistSim {
				artistSim = s
			}
		}
	}

	lines, lastSec := lyricLRCStats(h.lyrics)
	durSim := 1.0
	if duration > 0 && lastSec > 0 {
		// 最后一句歌词时间 + 尾奏约 15s 近似歌曲时长
		diff := math.Abs(duration - (lastSec + 15))
		if diff > 45 {
			durSim = 0.0
		} else {
			durSim = 1.0 - diff/180.0
		}
	}

	quality := math.Min(float64(lines)*0.2, 25)
	score := titleSim*10000 + artistSim*800 + durSim*300 + quality
	if tagTitle != "" {
		score += 150
	}
	return score, true
}

// ---- 每首歌一次渐进聚合的状态 ----

type lyricProgressiveJob struct {
	songName  string
	mediaPath string
	first     chan struct{}
	firstOnce sync.Once

	mu        sync.Mutex
	bestScore float64
	autoLRC   string // 本轮自动写入 .lrc 的内容，用于判断能否安全覆盖
}

var lyricActiveJobs struct {
	sync.Mutex
	jobs map[string]*lyricProgressiveJob
}

func (j *lyricProgressiveJob) signalFirst() {
	j.firstOnce.Do(func() { close(j.first) })
}

// lyricPublishHit 发布当前最佳：更新缓存（revision 递增）并写入 .lrc。
func (j *lyricProgressiveJob) publishHit(h lyricHit) {
	lyricOnlineCache.Lock()
	if lyricOnlineCache.cache == nil {
		lyricOnlineCache.cache = make(map[string]lyricCacheEntry)
	}
	prev := lyricOnlineCache.cache[j.songName]
	lyricOnlineCache.cache[j.songName] = lyricCacheEntry{
		lyrics:   h.lyrics,
		source:   h.source,
		revision: prev.revision + 1,
		settled:  false,
	}
	lyricOnlineCache.Unlock()

	j.writeAutoLRC(h.lyrics)
	j.signalFirst()
}

// writeAutoLRC 只写本轮自动生成的 .lrc；若文件被用户手动改过则不再覆盖。
func (j *lyricProgressiveJob) writeAutoLRC(lyrics string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	ext := filepath.Ext(j.mediaPath)
	if ext == "" {
		return
	}
	path := j.mediaPath[:len(j.mediaPath)-len(ext)] + ".lrc"
	if j.autoLRC == "" {
		// 首次写入：已存在的本地歌词（用户手动保存/历史文件）保持不动
		if _, err := os.Stat(path); err == nil {
			return
		}
	} else {
		data, err := os.ReadFile(path)
		if err != nil || string(data) != j.autoLRC {
			return // 用户手动改过，放弃覆盖
		}
	}
	if err := os.WriteFile(path, []byte(lyrics), 0644); err != nil {
		return
	}
	j.autoLRC = lyrics
}

func (j *lyricProgressiveJob) consider(h lyricHit, title, artist string, duration float64) {
	if h.lyrics == "" || !lyricHasTimestamps(h.lyrics) {
		return
	}
	score, ok := lyricScoreHit(h, title, artist, duration)
	if !ok {
		return
	}
	j.mu.Lock()
	improved := score > j.bestScore+lyricRefreshMinGain
	if improved {
		j.bestScore = score
	}
	j.mu.Unlock()
	if improved {
		h.score = score
		j.publishHit(h)
	}
}

func (j *lyricProgressiveJob) finish() {
	lyricOnlineCache.Lock()
	if lyricOnlineCache.cache == nil {
		lyricOnlineCache.cache = make(map[string]lyricCacheEntry)
	}
	e := lyricOnlineCache.cache[j.songName]
	if e.lyrics == "" {
		// 所有源均未命中：缓存空结果，避免重复搜索，并让刷新轮询知道已结束
		e.revision++
	}
	e.settled = true
	lyricOnlineCache.cache[j.songName] = e
	lyricOnlineCache.Unlock()
	j.signalFirst()
}

func (j *lyricProgressiveJob) run(title, artist string, duration float64) {
	providers := lyricProviderJobs()
	results := make(chan lyricHit, len(providers))
	for _, p := range providers {
		go func(p lyricProviderJob) {
			defer func() { _ = recover() }() // 单个源异常不影响其它源
			lrc := p.fetch(title, artist, duration)
			results <- lyricHit{source: p.source, lyrics: lrc}
		}(p)
	}

	deadline := time.NewTimer(lyricProgressiveWindow)
	defer deadline.Stop()
	for received := 0; received < len(providers); {
		select {
		case h := <-results:
			received++
			j.consider(h, title, artist, duration)
		case <-deadline.C:
			received = len(providers) // 超时放弃剩余慢源，但不影响已发布的结果
		}
	}
	j.finish()
}

// lyricSearchOnline 返回当前已拿到的最佳歌词与来源；后台继续收集更优结果并自行刷新缓存。
// 返回在线命中的歌词及其来源接口代码（ASCII，如 "qq"、"netease"、"ttplayer"），
// 未命中返回 ("","")。
func lyricSearchOnline(mediaPath, songName string) (string, string) {
	if cached, ok := lyricGetCached(songName); ok {
		return cached.lyrics, cached.source
	}

	lyricActiveJobs.Lock()
	if lyricActiveJobs.jobs == nil {
		lyricActiveJobs.jobs = make(map[string]*lyricProgressiveJob)
	}
	job, exists := lyricActiveJobs.jobs[songName]
	if !exists {
		job = &lyricProgressiveJob{
			songName: songName, mediaPath: mediaPath,
			first: make(chan struct{}), bestScore: -1,
		}
		lyricActiveJobs.jobs[songName] = job
		title, artist := lyricParseTrackName(mediaPath)
		duration := getDuration(mediaPath) // 0 表示未知
		go func() {
			job.run(title, artist, duration)
			lyricActiveJobs.Lock()
			delete(lyricActiveJobs.jobs, songName)
			lyricActiveJobs.Unlock()
		}()
	}
	lyricActiveJobs.Unlock()

	// 只等第一个有效结果，不等待全部接口
	select {
	case <-job.first:
	case <-time.After(lyricFirstResultWait):
	}

	if cached, ok := lyricGetCached(songName); ok && cached.lyrics != "" {
		return cached.lyrics, cached.source
	}
	return "", ""
}

// LyricRefreshHandler 供前端轮询渐进式搜索的后续更优结果。
// rev 为前端已持有的版本号；无更新返回 204，有更新返回新歌词正文。
func LyricRefreshHandler(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	fileName := r.URL.Query().Get("fileName")
	if fileName == "" {
		http.Error(w, "缺少fileName参数", 400)
		return
	}
	rev, _ := strconv.Atoi(r.URL.Query().Get("rev"))
	entry, ok := lyricGetCached(fileName)

	pending := "1"
	if ok && entry.settled {
		pending = "0"
	}
	w.Header().Set("X-Lyrics-Revision", strconv.Itoa(entry.revision))
	w.Header().Set("X-Lyrics-Pending", pending)
	w.Header().Set("X-Lyrics-Source", entry.source)

	if !ok || entry.lyrics == "" || entry.revision <= rev {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	_, _ = w.Write([]byte(entry.lyrics))
}
