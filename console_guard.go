package main

// 控制台防冻结：Windows 控制台默认开启「快速编辑模式」，鼠标左键点一下窗口
// 就会进入选择/标记状态，conhost 随即阻塞所有对控制台缓冲区的写入。log 包
// 有全局互斥锁，一次写日志卡住，其他所有打日志的 HTTP handler 都会排队卡死
// —— 表现就是「控制台不滚动 + 前端点歌点不动」，按回车后积压日志一次性刷出。
//
// 两层防护：
//   1) 启动时关掉 QuickEdit（平台实现见 console_win.go / console_other.go）
//   2) log 输出改成非阻塞异步写，任何控制台 I/O 停顿都不会拖住请求
// 需要保留鼠标框选日志时，设置环境变量 KTV_KEEP_QUICKEDIT=1。

import (
	"log"
	"os"
	"sync/atomic"
)

const asyncLogQueueSize = 2048

type asyncLogWriter struct {
	ch      chan []byte
	dropped int64
}

func (w *asyncLogWriter) Write(p []byte) (int, error) {
	// log.Logger 调用 Write 后不会再复用 p，但仍复制一份避免任何别名风险
	b := make([]byte, len(p))
	copy(b, p)
	select {
	case w.ch <- b:
	default:
		// 队列满（例如控制台被系统菜单标记冻结）时宁可丢日志，绝不阻塞请求
		atomic.AddInt64(&w.dropped, 1)
	}
	return len(p), nil
}

func (w *asyncLogWriter) loop() {
	for b := range w.ch {
		_, _ = os.Stderr.Write(b)
	}
}

var logSink *asyncLogWriter

// installConsoleGuard 返回是否真的关闭了快速编辑模式。stdout 被重定向到文件
// 时没有控制台，返回 false 属正常情况。
func installConsoleGuard() bool {
	quickEditOff := disableConsoleQuickEdit()
	logSink = &asyncLogWriter{ch: make(chan []byte, asyncLogQueueSize)}
	go logSink.loop()
	log.SetOutput(logSink)
	return quickEditOff
}

func logDropped() int64 {
	if logSink == nil {
		return 0
	}
	return atomic.LoadInt64(&logSink.dropped)
}
