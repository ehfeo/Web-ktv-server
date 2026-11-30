//go:build windows
// +build windows

package main

import (
	"os"
	"syscall"
	"unsafe"
)

var (
	consoleKernel32       = syscall.NewLazyDLL("kernel32.dll")
	consoleGetStdHandle   = consoleKernel32.NewProc("GetStdHandle")
	consoleGetConsoleMode = consoleKernel32.NewProc("GetConsoleMode")
	consoleSetConsoleMode = consoleKernel32.NewProc("SetConsoleMode")
)

const (
	// STD_INPUT_HANDLE = (DWORD)-10
	stdInputHandle uintptr = 0xFFFFFFF6
	// ENABLE_QUICK_EDIT_MODE / ENABLE_EXTENDED_FLAGS / ENABLE_MOUSE_INPUT
	enableQuickEditMode = 0x0040
	enableExtendedFlags = 0x0080
	enableMouseInput    = 0x0010
)

func disableConsoleQuickEdit() bool {
	if os.Getenv("KTV_KEEP_QUICKEDIT") == "1" {
		return false
	}
	h, _, _ := consoleGetStdHandle.Call(stdInputHandle)
	if h == 0 || h == ^uintptr(0) { // NULL / INVALID_HANDLE_VALUE
		return false
	}
	var mode uint32
	if r, _, _ := consoleGetConsoleMode.Call(h, uintptr(unsafe.Pointer(&mode))); r == 0 {
		// 输出被重定向到文件/管道时没有控制台，跳过即可
		return false
	}
	// 必须同时置位 ENABLE_EXTENDED_FLAGS，否则对 QuickEdit 的修改不生效
	next := (mode | enableExtendedFlags) &^ uint32(enableQuickEditMode|enableMouseInput)
	if next == mode {
		return false
	}
	if r, _, _ := consoleSetConsoleMode.Call(h, uintptr(next)); r == 0 {
		return false
	}
	return true
}
