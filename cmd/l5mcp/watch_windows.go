//go:build windows

package main

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"unsafe"
)

// 客户端（Claude Desktop、Codex……）没了就退出。
// 只靠 stdin 关闭不够：客户端崩溃、被强杀，或者经 cmd /c、PowerShell 启动时，管道不会关，l5mcp 会一直挂着，
// exe 也就一直被占用。这里盯住父进程；父进程是 cmd / PowerShell 这类壳的，再往上盯一层，任何一个没了就退。
const synchronize = 0x00100000

var shells = map[string]bool{"cmd.exe": true, "powershell.exe": true, "pwsh.exe": true, "conhost.exe": true,
	"bash.exe": true, "sh.exe": true, "wsl.exe": true, "uv.exe": true, "uvx.exe": true}

type proc struct {
	ppid uint32
	name string
}

func snapshot() map[uint32]proc {
	out := map[uint32]proc{}
	h, err := syscall.CreateToolhelp32Snapshot(syscall.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return out
	}
	defer syscall.CloseHandle(h)
	var e syscall.ProcessEntry32
	e.Size = uint32(unsafe.Sizeof(e))
	for err = syscall.Process32First(h, &e); err == nil; err = syscall.Process32Next(h, &e) {
		out[e.ProcessID] = proc{e.ParentProcessID, strings.ToLower(syscall.UTF16ToString(e.ExeFile[:]))}
	}
	return out
}

func watchParent() {
	ps := snapshot()
	pid := uint32(os.Getppid())
	for depth := 0; depth < 3 && pid != 0; depth++ {
		h, err := syscall.OpenProcess(synchronize, false, pid)
		if err != nil {
			break
		}
		go func(h syscall.Handle) {
			// 只有确实等到「进程结束」（WAIT_OBJECT_0）才退；等待本身出错就当没盯，绝不误退
			if ev, err := syscall.WaitForSingleObject(h, syscall.INFINITE); err == nil && ev == syscall.WAIT_OBJECT_0 {
				os.Exit(0)
			}
		}(h)
		p, ok := ps[pid]
		if !ok || !shells[p.name] {
			break
		}
		pid = p.ppid
	}
}

// listInstances：正在跑的 l5mcp，以及是谁启动的。
func listInstances() {
	ps := snapshot()
	n := 0
	for pid, p := range ps {
		if !strings.HasPrefix(p.name, "l5mcp") {
			continue
		}
		n++
		chain := []string{}
		for up, depth := p.ppid, 0; up != 0 && depth < 3; depth++ {
			q, ok := ps[up]
			if !ok {
				chain = append(chain, fmt.Sprintf("%d（已退出：这是孤儿进程，可以结束）", up))
				break
			}
			chain = append(chain, fmt.Sprintf("%s(%d)", q.name, up))
			up = q.ppid
		}
		fmt.Printf("%-8d %-40s 启动者：%s\n", pid, p.name, strings.Join(chain, " ← "))
	}
	fmt.Printf("共 %d 个\n", n)
}
