# -*- coding: utf-8 -*-
"""AI 伴奏 · 和声模型试听器（tkinter 小窗口，由 启动.bat 用系统 Python 启动）"""
import glob
import os
import queue
import subprocess
import sys
import threading
import time
import traceback
import winsound
import tkinter as tk
from tkinter import ttk, filedialog, messagebox

BASE = os.path.dirname(os.path.abspath(__file__))
OUT = os.path.join(BASE, "outputs")
WORKER = os.path.join(BASE, "separate_worker.py")
PY_ROFORMER = r"E:\Program Files\Pymss Studio\python-runtime\python.exe"
PY_AS = r"F:\VocalRemove\python\python.exe"

MODELS = [
    ("BVE 两步法（官方推荐 · 和声最完整 · 中等偏慢）", "bve2", PY_AS),
    ("Mel-RoFormer Karaoke（和声很完整 · CPU 最慢）", "roformer", PY_ROFORMER),
    ("UVR_MDXNET_KARA_2（KTV 当前在用 · 最快）", "kara2", PY_AS),
    ("UVR-BVE-4B_SN-44100-1（背景和声专用 · 单步）", "bve", PY_AS),
    ("6_HP-Karaoke-UVR（VR · 温和保留和声）", "hp6", PY_AS),
    ("5_HP-Karaoke-UVR（VR · 激进保留和声）", "hp5", PY_AS),
    ("UVR_MDXNET_KARA 一代（对照组 · 快）", "kara1", PY_AS),
]
FILETYPES = [
    ("音频/视频", "*.mp3 *.wav *.flac *.m4a *.aac *.ogg *.wma *.mp4 *.mkv *.avi *.mov *.ts"),
    ("所有文件", "*.*"),
]


def hook(exc_type, exc, tb):
    text = "".join(traceback.format_exception(exc_type, exc, tb))
    try:
        with open(os.path.join(BASE, "error.log"), "a", encoding="utf-8") as f:
            f.write(text + "\n")
    except Exception:
        pass
    try:
        messagebox.showerror("程序错误", str(exc)[:400])
    except Exception:
        pass


class App:
    def __init__(self, root):
        self.root = root
        root.title("AI 伴奏 · 和声模型试听器")
        root.geometry("860x620")
        root.minsize(760, 540)
        self.q = queue.Queue()
        self.proc = None
        self.done_ok = False
        self.user_stopped = False
        self.last_result = ""
        self.last_original = ""
        self.result_paths = {}
        os.makedirs(OUT, exist_ok=True)
        self.build()
        self.refresh_results()
        root.after(100, self.poll)

    def build(self):
        top = ttk.Frame(self.root, padding=(12, 10, 12, 6))
        top.pack(fill="x")
        top.columnconfigure(1, weight=1)

        ttk.Label(top, text="音频文件：").grid(row=0, column=0, sticky="w", pady=4)
        self.file_var = tk.StringVar()
        ttk.Entry(top, textvariable=self.file_var).grid(row=0, column=1, columnspan=3, sticky="ew", pady=4)
        ttk.Button(top, text="浏览…", command=self.browse).grid(row=0, column=4, padx=(6, 0), pady=4)

        ttk.Label(top, text="试听区间：").grid(row=1, column=0, sticky="w", pady=4)
        seg = ttk.Frame(top)
        seg.grid(row=1, column=1, columnspan=4, sticky="w", pady=4)
        self.start_var = tk.StringVar(value="0")
        ttk.Spinbox(seg, from_=0, to=3600, textvariable=self.start_var, width=6).pack(side="left")
        ttk.Label(seg, text="秒起，取").pack(side="left", padx=(4, 4))
        self.sec_var = tk.StringVar(value="15")
        ttk.Spinbox(seg, from_=0, to=600, textvariable=self.sec_var, width=6).pack(side="left")
        ttk.Label(seg, text="秒（0=整首；快的模型约实时，Mel-RoFormer 约 5~8 倍实时）",
                  foreground="#666").pack(side="left", padx=(8, 0))

        ttk.Label(top, text="分离模型：").grid(row=2, column=0, sticky="w", pady=4)
        self.model_cb = ttk.Combobox(top, values=[m[0] for m in MODELS],
                                     state="readonly", width=48)
        self.model_cb.grid(row=2, column=1, columnspan=3, sticky="ew", pady=4)
        self.model_cb.current(0)

        self.start_btn = ttk.Button(top, text="开始分离", command=self.start)
        self.start_btn.grid(row=3, column=1, sticky="w", pady=(8, 2))
        self.stop_btn = ttk.Button(top, text="停止任务", command=self.stop_task, state="disabled")
        self.stop_btn.grid(row=3, column=2, sticky="w", pady=(8, 2), padx=(8, 0))

        mid = ttk.Frame(self.root, padding=(12, 4))
        mid.pack(fill="both", expand=True)
        mid.columnconfigure(0, weight=1)

        ttk.Label(mid, text="分离结果（双击播放伴奏）").grid(row=0, column=0, sticky="w")
        self.listbox = tk.Listbox(mid, height=8, activestyle="dotbox")
        self.listbox.grid(row=1, column=0, rowspan=5, sticky="nsew", pady=(2, 4))
        scroll = ttk.Scrollbar(mid, orient="vertical", command=self.listbox.yview)
        scroll.grid(row=1, column=1, rowspan=5, sticky="ns")
        self.listbox.configure(yscrollcommand=scroll.set)
        self.listbox.bind("<Double-Button-1>", lambda e: self.play_selected())

        btns = ttk.Frame(mid, padding=(10, 0))
        btns.grid(row=1, column=2, rowspan=5, sticky="n")
        ttk.Button(btns, text="▶ 播放原曲", command=self.play_original, width=16).pack(pady=3)
        ttk.Button(btns, text="▶ 播放伴奏", command=self.play_selected, width=16).pack(pady=3)
        ttk.Button(btns, text="■ 停止播放", command=self.stop_play, width=16).pack(pady=3)
        ttk.Button(btns, text="打开输出目录", command=self.open_dir, width=16).pack(pady=(14, 3))

        logf = ttk.LabelFrame(self.root, text="运行日志", padding=(6, 4))
        logf.pack(fill="both", expand=True, padx=12, pady=(4, 4))
        self.logbox = tk.Text(logf, height=9, wrap="word", state="disabled")
        self.logbox.pack(side="left", fill="both", expand=True)
        ls = ttk.Scrollbar(logf, orient="vertical", command=self.logbox.yview)
        ls.pack(side="right", fill="y")
        self.logbox.configure(yscrollcommand=ls.set)

        self.status = ttk.Label(self.root, text="就绪 · 选好文件后点「开始分离」",
                                anchor="w", padding=(12, 6))
        self.status.pack(fill="x")

    def log(self, text):
        self.logbox.configure(state="normal")
        self.logbox.insert("end", text + "\n")
        self.logbox.see("end")
        self.logbox.configure(state="disabled")

    def set_status(self, text):
        self.status.configure(text=text)

    def browse(self):
        p = filedialog.askopenfilename(title="选择要试听的歌曲", filetypes=FILETYPES)
        if p:
            self.file_var.set(p)

    def parse_start(self):
        try:
            return max(0.0, min(3600.0, float(self.start_var.get())))
        except ValueError:
            return 0.0

    def parse_seconds(self):
        try:
            v = float(self.sec_var.get())
            return max(0.0, min(600.0, v))
        except ValueError:
            return 15.0

    def start(self):
        if self.proc and self.proc.poll() is None:
            messagebox.showinfo("提示", "已有任务在运行")
            return
        src = self.file_var.get().strip().strip('"')
        if not os.path.isfile(src):
            messagebox.showwarning("提示", "请先选择存在的音频/视频文件")
            return
        idx = self.model_cb.current()
        if idx < 0:
            idx = 0
        label, engine, pyexe = MODELS[idx]
        if not os.path.isfile(pyexe):
            messagebox.showerror("缺少运行环境", "找不到解释器：\n" + pyexe)
            return
        sec = self.parse_seconds()
        start_at = self.parse_start()
        tag = time.strftime("%m%d_%H%M%S")
        env = os.environ.copy()
        env["PYTHONIOENCODING"] = "utf-8"
        env["PYTHONUTF8"] = "1"
        cmd = [pyexe, WORKER, "--engine", engine, "--input", src,
               "--seconds", str(sec), "--start", str(start_at),
               "--outdir", OUT, "--tag", tag]
        self.done_ok = False
        self.user_stopped = False
        self.log(">>> %s | %s | 从 %ss 起取 %ss" % (label, os.path.basename(src), start_at, sec))
        self.set_status("运行中：" + label)
        self.start_btn.configure(state="disabled")
        self.stop_btn.configure(state="normal")
        try:
            self.proc = subprocess.Popen(
                cmd, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                text=True, encoding="utf-8", errors="replace", bufsize=1, env=env,
                creationflags=subprocess.CREATE_NO_WINDOW)
        except Exception as e:
            self.log("启动失败：" + str(e))
            self.start_btn.configure(state="normal")
            self.stop_btn.configure(state="disabled")
            return
        threading.Thread(target=self.reader, args=(self.proc,), daemon=True).start()

    def reader(self, p):
        try:
            for line in p.stdout:
                self.q.put(line.rstrip("\r\n"))
        except Exception as e:
            self.q.put("ERROR:读取进程输出失败 " + str(e))
        self.q.put("__END__")

    def poll(self):
        while True:
            try:
                line = self.q.get_nowait()
            except queue.Empty:
                break
            if line == "__END__":
                rc = self.proc.returncode if self.proc else 0
                self.start_btn.configure(state="normal")
                self.stop_btn.configure(state="disabled")
                self.proc = None
                if self.done_ok:
                    self.set_status("完成 · 可点「播放伴奏」试听，或换模型再跑一次做 A/B 对比")
                elif self.user_stopped:
                    self.set_status("已停止任务")
                    self.log("已停止任务")
                else:
                    self.set_status("失败 · 详情见日志（退出码 %s）" % rc)
                    self.log("任务失败，退出码 %s；详细库日志见 outputs/<tag>_stderr.log" % rc)
                continue
            self.handle(line)
        self.root.after(100, self.poll)

    def handle(self, line):
        if line.startswith("STAGE:"):
            text = line[6:]
            self.set_status("运行中：" + text)
            self.log(text)
        elif line.startswith("ORIGINAL:"):
            self.last_original = line[9:]
        elif line.startswith("RESULT:"):
            self.last_result = line[7:]
            self.log("伴奏已生成：" + os.path.basename(self.last_result))
            self.refresh_results()
            self.select_path(self.last_result)
        elif line.startswith("STEM:"):
            self.log("采用音轨：" + line[5:])
        elif line == "DONE":
            self.done_ok = True
            self.log("完成")
        elif line.startswith("ERROR:"):
            self.log("后端报错：")
        else:
            self.log(line)

    def stop_task(self):
        if self.proc and self.proc.poll() is None:
            self.user_stopped = True
            try:
                self.proc.terminate()
                self.log("已请求停止任务")
            except Exception as e:
                self.log("停止失败：" + str(e))
        else:
            self.set_status("当前没有运行中的任务")

    def refresh_results(self):
        self.listbox.delete(0, "end")
        self.result_paths = {}
        paths = glob.glob(os.path.join(OUT, "*_accompaniment.wav"))
        paths.sort(key=os.path.getmtime, reverse=True)
        for p in paths:
            name = os.path.basename(p)
            self.result_paths[name] = p
            self.listbox.insert("end", name)

    def select_path(self, path):
        name = os.path.basename(path)
        items = self.listbox.get(0, "end")
        if name in items:
            self.listbox.selection_clear(0, "end")
            self.listbox.selection_set(items.index(name))
            self.listbox.see(items.index(name))

    def selected(self):
        sel = self.listbox.curselection()
        if sel:
            return self.result_paths.get(self.listbox.get(sel[0]))
        return self.last_result or None

    def play(self, path):
        if not path or not os.path.isfile(path):
            messagebox.showinfo("提示", "还没有可播放的音频，请先跑一次分离")
            return
        try:
            winsound.PlaySound(path, winsound.SND_FILENAME | winsound.SND_ASYNC)
            self.set_status("正在播放：" + os.path.basename(path))
        except Exception as e:
            messagebox.showerror("播放失败", str(e))

    def play_selected(self):
        self.play(self.selected())

    def play_original(self):
        path = self.last_original
        cur = self.selected()
        if cur:
            prefix = os.path.basename(cur)[:-len("_accompaniment.wav")]
            tag = prefix.rsplit("_", 1)[0]
            guess = os.path.join(OUT, tag + "_original.wav")
            if os.path.isfile(guess):
                path = guess
        self.play(path)

    def stop_play(self):
        try:
            winsound.PlaySound(None, winsound.SND_PURGE)
            self.set_status("已停止播放")
        except Exception as e:
            self.log(str(e))

    def open_dir(self):
        os.makedirs(OUT, exist_ok=True)
        try:
            os.startfile(OUT)
        except Exception as e:
            messagebox.showerror("打开失败", str(e))


if __name__ == "__main__":
    sys.excepthook = hook
    root = tk.Tk()
    root.report_callback_exception = lambda et, ev, tb: hook(et, ev, tb)
    App(root)
    root.mainloop()
