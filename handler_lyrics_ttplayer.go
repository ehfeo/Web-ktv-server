package main

import (
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// 千千静听（TTPlayer）旧歌词协议源。
// 依据 TTPlayerRebuild/TTPlayerLrcsh 的 src/protocol.cpp 与 src/strings.rc：
//   - 服务地址替换了原版已失效的电信/网通默认地址；
//   - 搜索 {base}?sh?Artist=<UTF-16LE 大写 hex>&Title=<hex>&Flags=0&
//     返回 <result><lrc id=".." artist=".." title=".."/></result> XML；
//   - 下载 {base}?dl?Id=<id>&Code=<int32>& 返回 UTF-8 LRC 纯文本；
//   - 搜索与下载必须共用同一 Cookie 会话。
// 与项目其它歌词源保持一致的签名：入参 歌名/歌手/时长，返回 LRC 文本（未命中返回 ""）。

const ttpLyricServer = "https://lyrics.qianqian.plus/api/search/"

// 备用地址：仅在主服务网络请求失败时尝试（主服务明确返回"无结果"不再重试）。
var ttpLyricFallbackServers = []string{
	"http://yun.rangotec.com:86/qianqian",
}

var (
	// 用正则而非 encoding/xml：历史服务会返回未转义的裸 &（如 R&B），严格 XML 解析会失败。
	ttpLrcNodeRe = regexp.MustCompile(`(?is)<lrc\b([^>]*?)/?>`)
	ttpAttrRe    = regexp.MustCompile(`(?is)([a-zA-Z_][a-zA-Z0-9_]*)\s*=\s*"([^"]*)"`)
)

type ttpCandidate struct {
	id     int32
	artist string
	title  string
}

// ttpHex 把字符串按原插件方式编码为 UTF-16LE 字节的大写十六进制。
// 使用 unicode/utf16 以正确处理代理对（生僻字/emoji）。
func ttpHex(s string) string {
	var sb strings.Builder
	for _, u := range utf16.Encode([]rune(s)) {
		sb.WriteByte(ttpHexDigits[byte(u)>>4])
		sb.WriteByte(ttpHexDigits[byte(u)&0x0f])
		sb.WriteByte(ttpHexDigits[byte(u>>8)>>4])
		sb.WriteByte(ttpHexDigits[byte(u>>8)&0x0f])
	}
	return sb.String()
}

const ttpHexDigits = "0123456789ABCDEF"

// ttpBaseURL 裸主机地址补 "/"，使后续拼接 ?sh?/?dl? 合法。
func ttpBaseURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Path == "" {
		return raw + "/"
	}
	return raw
}

// ttpDownloadCode 复刻原插件 DownloadCode：UTF-8(artist+title) 带符号字节、32 位环绕。
// 部分服务据此定位临时缓存记录；QianQian Plus 实测不校验，但保留算法以兼容其它千千协议服务。
func ttpDownloadCode(id int32, artist, title string) int32 {
	u := uint32(id)
	b := []byte(artist + title)
	high := (u >> 24) & 0xff
	middle := (u >> 16) & 0xff
	if middle == 0 {
		middle = (^(u >> 8)) & 0xff
	}
	if high == 0 {
		high = (^u) & 0xff
	}
	mixed := ((u & 0xff) << 24) | (middle << 16) | (((u >> 8) & 0xff) << 8) | high

	var reverse, forward uint32
	for i := len(b) - 1; i >= 0; i-- {
		reverse = uint32(int32(int8(b[i]))) + reverse + (reverse << (uint(i%2) + 4))
	}
	for i := 0; i < len(b); i++ {
		forward = uint32(int32(int8(b[i]))) + forward + (forward << (uint(i%2) + 3))
	}
	return int32(((reverse ^ mixed) + (forward | u)) * (forward | mixed) * (reverse ^ u))
}

// ttpNewClient 每次搜索独立 Cookie 容器，避免并发搜索之间串会话。
func ttpNewClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar, Timeout: 8 * time.Second}
}

func ttpGet(client *http.Client, rawURL string) (string, error) {
	req, err := http.NewRequest("GET", rawURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "KTV-Server/1.0 (lyrics downloader)")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 2*1024*1024))
	if err != nil {
		return "", err
	}
	return strings.TrimPrefix(string(body), "\ufeff"), nil
}

func ttpParseCandidates(body string) []ttpCandidate {
	var out []ttpCandidate
	for _, m := range ttpLrcNodeRe.FindAllStringSubmatch(body, 200) {
		attrs := map[string]string{}
		for _, a := range ttpAttrRe.FindAllStringSubmatch(m[1], -1) {
			key := strings.ToLower(a[1])
			if _, exists := attrs[key]; !exists { // 重复属性取首次值，与原插件一致
				attrs[key] = html.UnescapeString(a[2])
			}
		}
		id := int32(0)
		if v, err := strconv.ParseInt(strings.TrimSpace(attrs["id"]), 10, 32); err == nil {
			id = int32(v)
		} else if v, err := strconv.ParseInt(strings.TrimSpace(attrs["id"]), 10, 64); err == nil {
			id = int32(uint32(v)) // 原 CRT atoi 的 32 位环绕
		}
		out = append(out, ttpCandidate{id: id, artist: attrs["artist"], title: attrs["title"]})
	}
	return out
}

// ttpTryServer 返回 (歌词, 是否网络/解析失败)。失败=true 时调用方可尝试备用服务器。
func ttpTryServer(client *http.Client, base, title, artist string, duration float64) (string, bool) {
	base = ttpBaseURL(base)
	searchURL := base + "?sh?Artist=" + ttpHex(artist) + "&Title=" + ttpHex(title) + "&Flags=0&"
	respText, err := ttpGet(client, searchURL)
	if err != nil {
		return "", true
	}
	cands := ttpParseCandidates(respText)
	if len(cands) == 0 {
		return "", false // 服务明确返回空结果
	}

	best := cands[0]
	bestScore := -1.0
	for _, c := range cands {
		sc := lyricScoreCandidate(c.title, c.artist, 0, title, artist, duration)
		if sc > bestScore {
			bestScore, best = sc, c
		}
	}
	if lyricSimilarity(lyricCleanName(title), lyricCleanName(best.title)) < 0.35 {
		return "", false
	}

	dlURL := base + "?dl?Id=" + strconv.FormatInt(int64(best.id), 10) +
		"&Code=" + strconv.FormatInt(int64(ttpDownloadCode(best.id, best.artist, best.title)), 10) + "&"
	lrc, err := ttpGet(client, dlURL)
	if err != nil {
		return "", true
	}
	trimmed := strings.TrimSpace(lrc)
	if trimmed == "" || strings.HasPrefix(trimmed, "<result") { // <result ...> 是服务端错误响应
		return "", false
	}
	if !lyricHasTimestamps(trimmed) {
		return "", false
	}
	return trimmed, false
}

// lyricSearchTTPlayer 千千协议歌词源。返回带时间轴的 LRC，未命中返回 ""。
func lyricSearchTTPlayer(title, artist string, duration float64) string {
	title, artist = strings.TrimSpace(title), strings.TrimSpace(artist)
	if title == "" {
		return ""
	}
	client := ttpNewClient()
	lrc, failed := ttpTryServer(client, ttpLyricServer, title, artist, duration)
	if !failed {
		return lrc
	}
	for _, base := range ttpLyricFallbackServers {
		if lrc, failed = ttpTryServer(client, base, title, artist, duration); !failed {
			return lrc
		}
	}
	return ""
}
