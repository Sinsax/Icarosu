// Command icarosu 是 Icarosu 微内核运行时的命令行入口。
// 子命令与装配逻辑分别位于 internal/cli 与 internal/runtime。
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"icarosu/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(cli.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
