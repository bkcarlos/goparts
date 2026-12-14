# Scheduler 独立模块

[LLM 使用指南](AI_GUIDE.md)：按当前版本查找能力、源码入口和调用约定。

[返回模块总览](../README.md) · [生命周期](../lifecycle/README.md) · [工作池](../workerpool/README.md)

模块名 `github.com/bkcarlos/goparts/scheduler`，Go 1.21+，仅依赖标准库。用来替代手写的
`time.NewTicker + select`：多个命名周期作业，支持立即执行、随机抖动、单次超时、不重入、panic 恢复和观测回调。

## 使用

```go
s := scheduler.New(scheduler.Config{
    Observer: func(e scheduler.Event) {
        if e.Err != nil { log.Printf("job %s failed: %v", e.Job, e.Err) }
    },
})
_ = s.Add(scheduler.Job{
    Name:       "session-cleanup",
    Interval:   time.Minute,
    RunOnStart: true,
    Timeout:    30 * time.Second,
    Jitter:     0.1, // 每次等待 Interval×(0.9~1.1)，避免多副本同时触发
    Run:        func(ctx context.Context) error { return store.Cleanup(ctx) },
})

mgr.Add("jobs", s.Run) // 接入 lifecycle；ctx 结束后等待在途任务返回
```

完整可运行示例：[examples/basic/main.go](examples/basic/main.go)。

## 语义

| 项目 | 行为 |
| --- | --- |
| 防重入 | 作业永不与自身重叠。运行期间到期的 tick 被跳过；下一次从上次开始起算一个 Interval，已错过则结束后立即执行 |
| `RunOnStart` | 启动时立即执行一次，否则等待一个（抖动后的）Interval |
| `Timeout` | 通过单次运行的 ctx 生效；`Run` 必须响应取消，不会被强杀 |
| `Jitter` | `[0,1)`，每次等待为 `Interval×(1±Jitter)`；`Config.Rand` 可注入随机源 |
| panic | 恢复为 `*PanicError`（含堆栈）经 `Observer` 报告，调度继续 |
| 关闭 | ctx 结束后取消在途运行并等待它们返回；`Run` 随后返回 nil。只因关闭而取消的运行报告为 `Canceled`，`Err` 为 nil |
| `Trigger(name)` | 额外请求立即运行；作业忙或已有排队触发返回 `ErrBusy`，未运行返回 `ErrNotRunning` |

`Observer` 在作业 goroutine 上同步调用，应快速返回并支持并发。调度状态在进程内；多副本各自运行，需要互斥请使用分布式锁。
`Add` 必须在 `Run` 前，`Run` 只能调用一次。

## 验证

本目录 `GOWORK=off go test -race ./...`。测试覆盖参数校验、启动即运行、不重入、超时、panic 与错误后继续、
关闭时等待在途任务、Trigger 忙碌/未运行和抖动边界。仅为进程内行为，没有跨进程联调。
