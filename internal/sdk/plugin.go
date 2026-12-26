package sdk

import (
	"context"
	"time"
)

// Plugin 是所有第一方插件实现的标识接口。
type Plugin interface {
	ID() string
}

// Starter 是可选接口：插件需要启动端口/协程时实现。
type Starter interface {
	Start(ctx context.Context) error
}

// Stopper 是可选接口：插件需要优雅停止时实现。
type Stopper interface {
	Stop(ctx context.Context) error
}

// HealthChecker 是可选接口：插件报告自身健康状态。
type HealthChecker interface {
	Health(ctx context.Context) Health
}

// ToolProvider 是可选接口：插件向 LLM 暴露工具。
type ToolProvider interface {
	Tools() []Tool
}

// HealthStatus 是插件健康状态。
type HealthStatus string

const (
	HealthOK       HealthStatus = "ok"
	HealthDegraded HealthStatus = "degraded"
	HealthFailed   HealthStatus = "failed"
)

// Health 是插件健康快照。
type Health struct {
	Status    HealthStatus
	Message   string
	CheckedAt time.Time
}

// Healthy 返回健康状态。
func Healthy() Health { return Health{Status: HealthOK, CheckedAt: time.Now()} }

// Degraded 返回降级状态。
func Degraded(msg string) Health {
	return Health{Status: HealthDegraded, Message: msg, CheckedAt: time.Now()}
}

// Failed 返回失败状态。
func Failed(msg string) Health {
	return Health{Status: HealthFailed, Message: msg, CheckedAt: time.Now()}
}
