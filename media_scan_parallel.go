package main

// 曲库扫描按物理磁盘分组并发：
//   不同物理盘 -> 并行扫描，各自占一条 IO 通道，冷扫描时间近似取最慢的那块盘
//   同一物理盘（如 D: 与 E: 是同盘两个分区）-> 串行扫描，避免磁头来回跳
// 上传目录在程序所在盘，单独串行扫描，不与曲库盘抢 IO。
// 卷设备号查询失败时回退到按盘符分组（见 media_physical_win.go）。

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// buildMediaExts 构建支持的媒体扩展名集合。
func buildMediaExts() map[string]bool {
	exts := make(map[string]bool, len(mediaScanAudioExts)+len(mediaScanVideoExts))
	for _, e := range mediaScanAudioExts {
		exts[e] = true
	}
	for _, e := range mediaScanVideoExts {
		exts[e] = true
	}
	return exts
}

// volumeKey 返回路径所属卷。Windows 下是盘符（如 D:），UNC 为 \\server\share；
// 无卷名的相对路径用清理后的自身作为独立组。盘符统一大写，避免 d:/D: 拆成两组。
func volumeKey(path string) string {
	v := filepath.VolumeName(path)
	if v == "" {
		v = filepath.Clean(path)
	}
	return strings.ToUpper(v)
}

// groupDirsByVolume 按物理磁盘分组，组内保留原始目录顺序，组间保持首次出现顺序。
func groupDirsByVolume(dirs []string) [][]int {
	byVol := make(map[string][]int)
	order := make([]string, 0, len(dirs))
	for i, dir := range dirs {
		k := physicalVolumeKey(dir)
		if _, ok := byVol[k]; !ok {
			order = append(order, k)
		}
		byVol[k] = append(byVol[k], i)
	}
	groups := make([][]int, 0, len(order))
	for _, k := range order {
		groups = append(groups, byVol[k])
	}
	return groups
}

// walkMediaFiles 遍历目录中所有受支持的媒体文件，统一错误处理和扩展名判定。
// 单个不可读项直接跳过，不让整盘扫描中断。
func walkMediaFiles(dir string, exts map[string]bool, onFile func(path string, info os.FileInfo, ext string)) {
	filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(info.Name()))
		if len(ext) > 1 {
			ext = ext[1:]
		}
		if !exts[ext] {
			return nil
		}
		onFile(path, info, ext)
		return nil
	})
}

// scanDirsParallel 并发扫描多个目录，返回顺序与 dirs 严格一致。
func scanDirsParallel(dirs []string) [][]MediaFile {
	results := make([][]MediaFile, len(dirs))
	var wg sync.WaitGroup
	for _, group := range groupDirsByVolume(dirs) {
		wg.Add(1)
		go func(group []int) {
			defer wg.Done()
			// 同卷串行：机械盘不做并发寻道
			for _, i := range group {
				results[i] = scanDir(dirs[i])
			}
		}(group)
	}
	wg.Wait()
	return results
}

// countMediaFilesParallel 并发统计各目录媒体文件数，返回顺序与 dirs 一致。
func countMediaFilesParallel(dirs []string) []int {
	counts := make([]int, len(dirs))
	exts := buildMediaExts()
	var wg sync.WaitGroup
	for _, group := range groupDirsByVolume(dirs) {
		wg.Add(1)
		go func(group []int) {
			defer wg.Done()
			for _, i := range group {
				n := 0
				walkMediaFiles(dirs[i], exts, func(string, os.FileInfo, string) { n++ })
				counts[i] = n
			}
		}(group)
	}
	wg.Wait()
	return counts
}
