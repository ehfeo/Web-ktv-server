//go:build !windows
// +build !windows

package main

func disableConsoleQuickEdit() bool { return false }
