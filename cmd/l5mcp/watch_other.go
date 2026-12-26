//go:build !windows

package main

import (
	"fmt"
	"os"
	"time"
)

// 客户端没了就退出：父进程一变（被收养给 init / launchd），说明启动它的客户端已经退出。
func watchParent() {
	pp := os.Getppid()
	go func() {
		for range time.Tick(5 * time.Second) {
			if os.Getppid() != pp {
				os.Exit(0)
			}
		}
	}()
}

func listInstances() {
	fmt.Println("用 ps -ef | grep l5mcp 查看")
}
