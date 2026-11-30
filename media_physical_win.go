//go:build windows

package main

// 用卷设备号判定「是否同一块物理硬盘」，比盘符分组更准确：
// D: / E: 可能是同一块盘的两个分区，并发扫只会让磁头来回跳，不会变快。

import (
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

// IOCTL_STORAGE_GET_DEVICE_NUMBER = CTL_CODE(IOCTL_STORAGE_BASE, 0x0420,
// METHOD_BUFFERED, FILE_ANY_ACCESS) = 0x002D1080
const ioctlStorageGetDeviceNumber uint32 = 0x002D1080

type storageDeviceNumber struct {
	DeviceType      uint32
	DeviceNumber    uint32
	PartitionNumber uint32
}

// physicalVolumeKey 返回路径所属物理磁盘的稳定标识。
// 查询失败（动态卷/网络盘/无权限）时回退到卷名分组，至少不会把同一盘符拆开。
func physicalVolumeKey(path string) string {
	vol := filepath.VolumeName(path)
	if vol == "" {
		return volumeKey(path)
	}
	vol = strings.ToUpper(vol)
	// 只处理 X: 形式的本地卷；UNC / 其它卷名按原卷分组
	if len(vol) != 2 || vol[1] != ':' {
		return volumeKey(path)
	}
	name, err := syscall.UTF16PtrFromString(`\\.\` + vol)
	if err != nil {
		return volumeKey(path)
	}
	// 0 访问权限即可查询设备号，不需要管理员
	h, err := syscall.CreateFile(name, 0,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE,
		nil, syscall.OPEN_EXISTING, 0, 0)
	if err != nil {
		return volumeKey(path)
	}
	defer syscall.CloseHandle(h)

	var out storageDeviceNumber
	var got uint32
	err = syscall.DeviceIoControl(h, ioctlStorageGetDeviceNumber,
		nil, 0, (*byte)(unsafe.Pointer(&out)), uint32(unsafe.Sizeof(out)), &got, nil)
	if err != nil || got < uint32(unsafe.Sizeof(out)) {
		return volumeKey(path)
	}
	// 故意不包含 PartitionNumber：同盘不同分区要合并到一组
	return fmt.Sprintf("disk%d-%d", out.DeviceType, out.DeviceNumber)
}
