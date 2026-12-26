package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"
)

// install：把这个程序装到 target。target 正在被运行（Windows 上会被占用，不能覆盖也不能删）时，
// 先把它改名成 target.old-时间（运行中的 exe 允许改名），再放新的上去：正在用的会话不受影响，
// 新开的会话用新版。旧文件等没人用了，下次启动时自动清掉。
func install(target string) error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if target, err = filepath.Abs(target); err != nil {
		return err
	}
	if same(self, target) {
		return fmt.Errorf("目标就是当前程序本身：请用新版程序来安装（新版.exe install %s）", target)
	}
	moved := ""
	if _, err := os.Stat(target); err == nil {
		if err := os.Remove(target); err != nil {
			moved = fmt.Sprintf("%s.old-%s", target, time.Now().Format("20060102150405"))
			if err := os.Rename(target, moved); err != nil {
				return fmt.Errorf("旧版既删不掉也改不了名：%w", err)
			}
		}
	}
	if err := copyFile(self, target); err != nil {
		if moved != "" {
			os.Rename(moved, target)
		}
		return err
	}
	fmt.Printf("已安装到 %s（版本 %s）\n", target, version)
	if moved != "" {
		fmt.Printf("旧版还有会话在用，已改名为 %s；那些会话结束后，下次启动时会自动删掉\n", filepath.Base(moved))
	}
	return nil
}

func same(a, b string) bool {
	sa, err1 := os.Stat(a)
	sb, err2 := os.Stat(b)
	return err1 == nil && err2 == nil && os.SameFile(sa, sb)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// cleanupOld：删掉安装时改名留下的旧版（还在运行的删不掉，跳过）。
func cleanupOld() {
	self, err := os.Executable()
	if err != nil {
		return
	}
	olds, _ := filepath.Glob(self + ".old-*")
	for _, f := range olds {
		os.Remove(f)
	}
}
