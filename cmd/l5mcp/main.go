// l5mcp：给 Windows / macOS / Linux 上的智能体客户端用的 L5 MCP 桥（stdio）。
//
// 和 `l5 mcp` 一样，但不依赖 SQLite、不需要 cgo，能编译成各平台的单个小程序：
// Claude Desktop、Claude Code、Cursor、Codex CLI、Cherry Studio 等在本机启动它，它再通过 HTTP 连到 158 上的 L5。
//
// 环境变量：
//
//	L5_URL      L5 地址，例如 http://192.168.1.158:9110
//	L5_TOKEN    写入令牌（不填就只能检索和读取）
//	L5_E5_KEY   经 158 的 Nginx 访问时要带的 E5 API Key
//	L5_CALLER   调用方名字，例如 claude-desktop / codex / cursor（使用日报里区分是谁在用）
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"l5mem/internal/agent"
	"l5mem/internal/client"
)

var version = "dev"

type backend struct{ c *client.Client }

func (b backend) Call(op string, args map[string]any) (json.RawMessage, error) {
	var raw json.RawMessage
	err := b.c.Call(op, nil, args, &raw)
	var ae *client.APIError
	if errors.As(err, &ae) && ae.Code == 401 {
		if strings.Contains(ae.Msg, "E5") { // 158 的 Nginx 拦下的：缺 E5 的 API Key，读写都不行
			return nil, fmt.Errorf("158 网关拒绝访问：请在客户端配置 L5_E5_KEY（E5 的 API Key）")
		}
		return nil, agent.ErrUnauthorized
	}
	return raw, err
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version", "--version":
			fmt.Println(version)
			return
		case "check": // 自检：连不连得上、能不能写
			c := client.New()
			var h map[string]any
			if err := c.Call("health", nil, nil, &h); err != nil {
				fmt.Fprintln(os.Stderr, "连不上 L5：", err)
				os.Exit(1)
			}
			fmt.Printf("已连上 %s（服务端版本 %v），调用方 %s，%s\n", c.Via, h["version"], c.Caller,
				map[bool]string{true: "可以写入", false: "只读（没配 L5_TOKEN）"}[c.CanWrite()])
			return
		case "install": // 换新版：正在运行的旧版被占用也能换
			if len(os.Args) < 3 {
				fmt.Fprintln(os.Stderr, "用法：新版l5mcp install <客户端配置里写的 l5mcp 路径>")
				os.Exit(2)
			}
			if err := install(os.Args[2]); err != nil {
				fmt.Fprintln(os.Stderr, "安装失败：", err)
				os.Exit(1)
			}
			return
		case "ps": // 正在跑的 l5mcp 和启动它们的客户端
			listInstances()
			return
		default:
			fmt.Fprintln(os.Stderr, "用法：l5mcp（由 MCP 客户端启动）| l5mcp check | l5mcp version | l5mcp ps | 新版l5mcp install <路径>")
			os.Exit(2)
		}
	}
	cleanupOld()
	watchParent() // 客户端没了就退出，不留孤儿进程占着 exe
	c := client.New()
	if os.Getenv("L5_CALLER") == "" {
		c.Caller = "mcp"
	}
	m := &agent.MCP{B: backend{c}, Version: version, CanWrite: c.CanWrite()}
	if err := m.ServeStdio(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "错误："+err.Error())
		os.Exit(1)
	}
}
