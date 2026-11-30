//go:build !windows

package main

// 非 Windows 平台没有卷设备号，退化为按卷名分组。
func physicalVolumeKey(path string) string {
	return volumeKey(path)
}
