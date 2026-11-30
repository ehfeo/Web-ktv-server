package main

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 渐进式「手动选歌词」候选列表。
//
// 旧逻辑：QQ 候选串行 → 网易云候选串行 → 其余 6 源并发但 wg.Wait() 全等，
// 任何一个慢源（实测 QQ 13s+）都会让用户对着"正在搜索…"干等。
// 现在所有源并发发起并把每条候选即时推送：
//   - 第一条有效候选到达就立刻响应（附带极短合批窗口，避免列表闪动）；
//   - 后台继续收集，按跨源匹配度排序，最匹配的永远排第一并标记 best；
//   - 前端通过 /api/lyrics/candidates/refresh 轮询 revision 增量刷新列表。
//
// 兼容：/api/lyrics/candidates 响应体仍是原来的候选数组，进度信息放在响应头里，
// 未改造的调用方行为不变。

const (
	lyricCandFirstWait = 2500 * time.Millisecond // 首条候选最长等待，超时先返回当前快照（可能为空）
	lyricCandBatchWait = 220 * time.Millisecond  // 首条到达后的极短合批窗口
	lyricCandWindow    = 20 * time.Second        // 后台继续收集窗口，与自动搜索一致
	lyricCandKeepAlive = 90 * time.Second        // 完成后保留最终快照，便于重开弹窗秒出
	lyricCandMaxPerSrc = 4                       // QQ/网易云每个源最多推送的候选数
)

// ---- 打分：跨源可比的匹配度 ----

// lyricScorePickerCandidate 给候选打分。verified=true 表示 Title/Artist 是服务端返回的真实歌曲元信息
// （QQ/网易云候选）；false 表示元信息由查询词回填，此时改用 LRC 内的 [ti:]/[ar:] 标签校验。
// 与自动搜索 lyricScoreHit 同一套权重，保证两个逻辑对"更匹配"的判断一致。
func lyricScorePickerCandidate(c lyricCandidate, title, artist string, duration float64, verified bool) float64 {
	normTitle := lyricCleanName(title)
	normArtist := lyricCleanName(artist)

	// 服务端直接匹配、且歌词无元标签时，无法证伪，给中性基准分而非满分，
	// 避免这类来源永远压过 QQ/网易云返回的真实歌曲候选。
	titleSim, artistSim := 0.82, 0.82

	if verified {
		titleSim = lyricSimilarity(normTitle, lyricCleanName(c.Title))
		artistSim = 0.82
		if normArtist != "" {
			artistSim = 0.0
			for _, part := range strings.FieldsFunc(c.Artist, func(r rune) bool {
				return r == '/' || r == '、' || r == ',' || r == '&' || r == ' '
			}) {
				if s := lyricSimilarity(normArtist, lyricCleanName(part)); s > artistSim {
					artistSim = s
				}
			}
		}
	} else {
		if tag := lyricLRCTag(c.Lyrics, "ti"); tag != "" {
			titleSim = lyricSimilarity(normTitle, lyricCleanName(tag))
		}
		if tag := lyricLRCTag(c.Lyrics, "ar"); tag != "" && normArtist != "" {
			best := 0.0
			for _, part := range strings.FieldsFunc(tag, func(r rune) bool {
				return r == '/' || r == '、' || r == ',' || r == '&' || r == ' '
			}) {
				if s := lyricSimilarity(normArtist, lyricCleanName(part)); s > best {
					best = s
				}
			}
			artistSim = best
		}
	}

	lines, lastSec := lyricLRCStats(c.Lyrics)
	// QQ/网易云候选带有服务端真实时长，优先用它；否则用歌词末句时间 + 尾奏近似。
	probeDur := c.Duration
	if probeDur <= 0 && lastSec > 0 {
		probeDur = lastSec + 15
	}
	durSim := 1.0
	if duration > 0 && probeDur > 0 {
		if diff := math.Abs(duration - probeDur); diff > 45 {
			durSim = 0.0
		} else {
			durSim = 1.0 - diff/180.0
		}
	}

	quality := math.Min(float64(lines)*0.2, 25)
	score := titleSim*10000 + artistSim*800 + durSim*300 + quality
	if verified {
		score += 120 // 有真实歌曲元信息，可信度更高
	}
	return score
}

// ---- 每个歌曲一次聚合任务 ----

type lyricScoredCandidate struct {
	lyricCandidate
	score float64
}

type lyricCandidatesJob struct {
	key   string
	first chan struct{}
	once  sync.Once

	mu       sync.RWMutex
	items    []lyricScoredCandidate
	seen     map[string]bool
	revision int
	settled  bool
	expires  time.Time
}

var lyricCandidateJobs struct {
	sync.Mutex
	m map[string]*lyricCandidatesJob
}

func lyricCandidateKey(fileName, title, artist string) string {
	sum := sha1.Sum([]byte(fileName + "\x00" + title + "\x00" + artist))
	return hex.EncodeToString(sum[:10])
}

func lyricCandidateJobFor(key string, start func(*lyricCandidatesJob)) *lyricCandidatesJob {
	lyricCandidateJobs.Lock()
	defer lyricCandidateJobs.Unlock()
	if lyricCandidateJobs.m == nil {
		lyricCandidateJobs.m = make(map[string]*lyricCandidatesJob)
	}
	// 惰性清理过期任务（正常路径由 finish 的定时器清理，这里兜底）
	now := time.Now()
	for k, j := range lyricCandidateJobs.m {
		j.mu.RLock()
		st, exp := j.settled, j.expires
		j.mu.RUnlock()
		if st && now.After(exp) {
			delete(lyricCandidateJobs.m, k)
		}
	}
	if j, ok := lyricCandidateJobs.m[key]; ok {
		return j // 运行中复用；已完成且在保留期内直接返回最终快照
	}
	j := &lyricCandidatesJob{
		key: key, first: make(chan struct{}),
		seen: make(map[string]bool),
	}
	lyricCandidateJobs.m[key] = j
	go func() { start(j) }()
	return j
}

func (j *lyricCandidatesJob) add(c lyricCandidate, score float64) {
	h := sha1.Sum([]byte(c.Lyrics))
	dedup := c.Source + "|" + lyricCleanName(c.Title) + "|" + lyricCleanName(c.Artist) + "|" + hex.EncodeToString(h[:8])

	j.mu.Lock()
	if j.seen[dedup] {
		j.mu.Unlock()
		return
	}
	j.seen[dedup] = true
	j.items = append(j.items, lyricScoredCandidate{lyricCandidate: c, score: score})
	// 匹配度降序；分数接近时保持稳定，避免列表来回跳动
	sort.SliceStable(j.items, func(a, b int) bool {
		if math.Abs(j.items[a].score-j.items[b].score) > 0.5 {
			return j.items[a].score > j.items[b].score
		}
		return false
	})
	j.revision++
	j.mu.Unlock()
	j.once.Do(func() { close(j.first) })
}

func (j *lyricCandidatesJob) snapshot() ([]lyricCandidate, int, bool) {
	j.mu.RLock()
	defer j.mu.RUnlock()
	out := make([]lyricCandidate, 0, len(j.items))
	for i, it := range j.items {
		c := it.lyricCandidate
		c.Best = i == 0
		out = append(out, c)
	}
	return out, j.revision, j.settled
}

func (j *lyricCandidatesJob) finish() {
	j.mu.Lock()
	j.settled = true
	j.revision++
	j.expires = time.Now().Add(lyricCandKeepAlive)
	j.mu.Unlock()
	j.once.Do(func() { close(j.first) })
	time.AfterFunc(lyricCandKeepAlive, func() {
		lyricCandidateJobs.Lock()
		if lyricCandidateJobs.m[j.key] == j {
			delete(lyricCandidateJobs.m, j.key)
		}
		lyricCandidateJobs.Unlock()
	})
}

// ---- 各歌词源：每条候选即时 emit，不等本源其它候选 ----

type lyricCandidateResult struct {
	c        lyricCandidate
	verified bool
}

type lyricCandidateProvider struct {
	source string
	run    func(title, artist string, duration float64, emit func(lyricCandidate, bool))
}

func lyricQQCandidates(title, artist string, duration float64, emit func(lyricCandidate, bool)) {
	songs := lyricGatherCandidates(title, artist)
	if len(songs) == 0 {
		return
	}
	type scored struct {
		s     LyricQQSong
		title float64
		dur   float64
	}
	norm := lyricCleanName(title)
	var list []scored
	for _, s := range songs {
		ts := lyricSimilarity(norm, lyricCleanName(s.Name))
		if s.Title != "" {
			if v := lyricSimilarity(norm, lyricCleanName(s.Title)); v > ts {
				ts = v
			}
		}
		ds := 1.0
		if duration > 0 {
			if qd := lyricQQDuration(s); qd > 0 {
				if diff := math.Abs(duration - qd); diff > 30 {
					ds = 0
				} else {
					ds = 1 - diff/120.0
				}
			}
		}
		list = append(list, scored{s, ts, ds})
	}
	sort.Slice(list, func(i, k int) bool {
		return list[i].dur*10000+list[i].title > list[k].dur*10000+list[k].title
	})
	n := 0
	for _, c := range list {
		lrc, err := lyricFetchQQ(c.s.Mid)
		if err != nil || !lyricHasTimestamps(lrc) {
			continue
		}
		var names []string
		for _, sg := range c.s.Singer {
			names = append(names, strings.TrimSpace(sg.Name))
		}
		emit(lyricCandidate{
			Title: c.s.Name, Artist: strings.Join(names, "/"),
			Duration: lyricQQDuration(c.s), Lyrics: strings.TrimSpace(lrc),
		}, true)
		n++
		if n >= lyricCandMaxPerSrc {
			break
		}
	}
}

func lyricNeteaseCandidates(title, artist string, duration float64, emit func(lyricCandidate, bool)) {
	songs := lyricGatherNeteaseCandidates(title, artist)
	if len(songs) == 0 {
		return
	}
	type scored struct {
		s     LyricNeteaseSong
		title float64
		dur   float64
	}
	norm := lyricCleanName(title)
	var list []scored
	for _, s := range songs {
		ts := lyricSimilarity(norm, lyricCleanName(s.Name))
		ds := 1.0
		if duration > 0 && s.Duration > 0 {
			if diff := math.Abs(duration - float64(s.Duration)/1000.0); diff > 30 {
				ds = 0
			} else {
				ds = 1 - diff/120.0
			}
		}
		list = append(list, scored{s, ts, ds})
	}
	sort.Slice(list, func(i, k int) bool {
		return list[i].dur*10000+list[i].title > list[k].dur*10000+list[k].title
	})
	n := 0
	for _, c := range list {
		lrc, err := lyricFetchNetease(c.s.Id)
		if err != nil || !lyricHasTimestamps(lrc) {
			continue
		}
		var names []string
		for _, ar := range c.s.Artists {
			names = append(names, strings.TrimSpace(ar.Name))
		}
		emit(lyricCandidate{
			Title: c.s.Name, Artist: strings.Join(names, "/"),
			Duration: float64(c.s.Duration) / 1000.0, Lyrics: strings.TrimSpace(lrc),
		}, true)
		n++
		if n >= lyricCandMaxPerSrc {
			break
		}
	}
}

func lyricCandidateProviders() []lyricCandidateProvider {
	// 单结果源：歌词由服务端直接匹配，元信息从 LRC 标签补全（补全不了就用查询词）
	single := func(name string, fetch func(string, string, float64) string) lyricCandidateProvider {
		return lyricCandidateProvider{name, func(title, artist string, duration float64, emit func(lyricCandidate, bool)) {
			lrc := strings.TrimSpace(fetch(title, artist, duration))
			if lrc == "" || !lyricHasTimestamps(lrc) {
				return
			}
			c := lyricCandidate{Title: title, Artist: artist, Duration: duration, Lyrics: lrc}
			if tag := lyricLRCTag(lrc, "ti"); tag != "" {
				c.Title = tag
			}
			if tag := lyricLRCTag(lrc, "ar"); tag != "" {
				c.Artist = tag
			}
			emit(c, false)
		}}
	}
	return []lyricCandidateProvider{
		{"QQ音乐", lyricQQCandidates},
		{"网易云", lyricNeteaseCandidates},
		single("千千静听", lyricSearchTTPlayer),
		single("LRCLIB", lyricSearchLrclib),
		single("酷狗", lyricSearchKugou),
		single("酷我", lyricSearchKuwo),
		single("咪咕", lyricSearchMigu),
		single("lrc.cx", func(t, a string, d float64) string {
			lrc, err := lyricSearchLrcCx(t, a)
			if err != nil {
				return ""
			}
			return lrc
		}),
	}
}

func (j *lyricCandidatesJob) run(title, artist string, duration float64) {
	providers := lyricCandidateProviders()
	results := make(chan lyricCandidateResult, 64)
	done := make(chan struct{})
	defer close(done) // 窗口超时后让仍在跑的源尽快放弃推送，避免 goroutine 卡住

	var wg sync.WaitGroup
	for _, p := range providers {
		wg.Add(1)
		go func(p lyricCandidateProvider) {
			defer wg.Done()
			defer func() { _ = recover() }() // 单个源异常不影响其它候选
			p.run(title, artist, duration, func(c lyricCandidate, verified bool) {
				c.Source = p.source
				select {
				case results <- lyricCandidateResult{c: c, verified: verified}:
				case <-done:
				}
			})
		}(p)
	}
	go func() {
		wg.Wait()
		close(results)
	}()

	deadline := time.NewTimer(lyricCandWindow)
	defer deadline.Stop()
	for {
		select {
		case res, ok := <-results:
			if !ok {
				j.finish()
				return
			}
			if res.c.Lyrics == "" || !lyricHasTimestamps(res.c.Lyrics) {
				continue
			}
			j.add(res.c, lyricScorePickerCandidate(res.c, title, artist, duration, res.verified))
		case <-deadline.C:
			j.finish()
			return
		}
	}
}

// ---- HTTP ----

func lyricWriteCandidates(w http.ResponseWriter, job *lyricCandidatesJob, clientRev int, forceBody bool) {
	items, rev, settled := job.snapshot()
	w.Header().Set("X-Lyric-Candidates-Key", job.key)
	w.Header().Set("X-Lyric-Candidates-Revision", strconv.Itoa(rev))
	if settled {
		w.Header().Set("X-Lyric-Candidates-Pending", "0")
	} else {
		w.Header().Set("X-Lyric-Candidates-Pending", "1")
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if !forceBody && rev <= clientRev {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	_ = json.NewEncoder(w).Encode(items)
}

// LyricCandidatesHandler 首条候选到达即返回，后台继续收集更匹配的候选。
func LyricCandidatesHandler(w http.ResponseWriter, r *http.Request) {
	fileName := r.URL.Query().Get("fileName")
	if fileName == "" {
		http.Error(w, "缺少fileName参数", 400)
		return
	}
	foundPath := findMediaFile(fileName)
	if foundPath == "" {
		http.Error(w, "文件未找到", 404)
		return
	}
	title, artist := lyricParseTrackName(foundPath)
	if t := strings.TrimSpace(r.URL.Query().Get("title")); t != "" {
		title = t
	}
	if a := strings.TrimSpace(r.URL.Query().Get("artist")); a != "" {
		artist = a
	}
	duration := getDuration(foundPath)

	key := lyricCandidateKey(fileName, title, artist)
	job := lyricCandidateJobFor(key, func(j *lyricCandidatesJob) {
		j.run(title, artist, duration)
	})

	// 只等第一条有效候选；若所有源都慢，先返回当前快照让前端进入轮询，绝不干等全部接口
	select {
	case <-job.first:
		// 复用已完成的任务时直接返回最终快照，不再空等合批
		if _, _, settled := job.snapshot(); !settled {
			time.Sleep(lyricCandBatchWait) // 把同期到达的候选一起带上
		}
	case <-time.After(lyricCandFirstWait):
	}
	lyricWriteCandidates(w, job, 0, true)
}

// LyricCandidatesRefreshHandler 供前端轮询后续候选，无新内容返回 204。
func LyricCandidatesRefreshHandler(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if key == "" {
		w.Header().Set("X-Lyric-Candidates-Pending", "0")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	rev, _ := strconv.Atoi(r.URL.Query().Get("rev"))
	lyricCandidateJobs.Lock()
	job := lyricCandidateJobs.m[key]
	lyricCandidateJobs.Unlock()
	if job == nil {
		w.Header().Set("X-Lyric-Candidates-Pending", "0")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	lyricWriteCandidates(w, job, rev, false)
}
