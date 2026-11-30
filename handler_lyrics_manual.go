package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// lyricCandidate 一条可手动选择的歌词候选，直接携带完整歌词文本（LRC 或裸文本）。
// Best 由渐进式聚合层按跨源匹配度标记，供前端高亮"最匹配"项。
type lyricCandidate struct {
	Source   string  `json:"source"`
	Title    string  `json:"title"`
	Artist   string  `json:"artist"`
	Duration float64 `json:"duration"`
	Lyrics   string  `json:"lyrics"`
	Best     bool    `json:"best,omitempty"`
}

// LyricMetaHandler 返回文件名解析出的歌名与歌手，供前端手动选择歌词时预填搜索框。
func LyricMetaHandler(w http.ResponseWriter, r *http.Request) {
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
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(map[string]string{"title": title, "artist": artist})
}

// LyricCandidatesHandler 的渐进式实现见 handler_lyrics_candidates_progressive.go：
// 首条候选到达即响应，后台继续收集并按匹配度刷新，不再等待所有接口返回。

// LyricSaveHandler 把手动选中的歌词保存为歌曲同目录同名 .lrc，供下次自动命中。
// 手动选择以用户所选为准，因此即使已存在同名 .lrc 也会强制覆盖。
func LyricSaveHandler(w http.ResponseWriter, r *http.Request) {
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
	body, err := io.ReadAll(r.Body)
	if err != nil || len(body) == 0 {
		http.Error(w, "缺少歌词内容", 400)
		return
	}
	lrcPath := foundPath[:len(foundPath)-len(filepath.Ext(foundPath))] + ".lrc"
	if err := os.WriteFile(lrcPath, body, 0644); err != nil {
		http.Error(w, "保存歌词失败: "+err.Error(), 500)
		return
	}
	w.Write([]byte("ok"))
}
