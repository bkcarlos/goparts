# scheduler：LLM 使用指南

本文件说明当前源码快照中的能力。它不会因 go get 自动进入 LLM 上下文，需由使用方显式读取。

- 用途：命名周期任务：立即执行、抖动、单次超时、不重入、panic 恢复和观测回调。
- Module：`github.com/bkcarlos/goparts/scheduler`；最低 Go 1.21。仅依赖标准库，不导入其他兄弟模块。
- 详细接入：[README](README.md)。真实签名以当前选中版本的 Go 源码和 go doc 为准。

## 使用前核对

在调用方项目中执行（未安装时按项目要求安装指定版本，不自动升级）：

```sh
go list -m -json github.com/bkcarlos/goparts/scheduler
go doc github.com/bkcarlos/goparts/scheduler
go doc github.com/bkcarlos/goparts/scheduler.New
go doc github.com/bkcarlos/goparts/scheduler.Job
go doc github.com/bkcarlos/goparts/scheduler.Scheduler.Run
```

检查 Version、Dir、Replace；使用 Dir 指向的本地文件，不猜测缓存路径。若有 replace，优先核对实际替换源码。

## API 导航

`New`、`Scheduler.Add`、`Scheduler.Run`、`Scheduler.Trigger`、`Job`、`Event`、`PanicError`。这里只列入口，不替代参数和返回值声明。

源码：[scheduler.go](scheduler.go)。

示例与行为验证：[examples/basic/main.go](examples/basic/main.go) · [scheduler_test.go](scheduler_test.go)。

## 必须保留的调用语义

- `Run(ctx)` 签名即 lifecycle 任务：`mgr.Add("jobs", s.Run)`；ctx 结束后取消在途任务并等待其返回，随后返回 nil。
- 作业永不与自身重叠：运行期间到期的 tick 被跳过；下一次在上次**开始**后一个（抖动后的）Interval，已错过则运行结束后立即执行。
- `Add` 必须在 `Run` 之前；`Run` 只能调用一次。`Job.Run` 必须响应 ctx 取消，`Timeout` 只通过 ctx 生效，不会强杀 goroutine。
- panic 被恢复为 `*PanicError`（含堆栈）通过 `Observer` 报告；作业出错或 panic 后调度继续，不会让 `Run` 返回。
- `Trigger(name)` 额外请求一次立即运行，作业忙或已有排队触发时返回 `ErrBusy`。
- 进程内调度，多副本各自运行；需要跨实例互斥请另用分布式锁。

## 使用方验证

生成代码后，在业务项目执行相关 `go test` / `go vet`。区分编译成功、本地模拟测试和真实服务联调。
源码中不存在的类型或方法不可凭名字补全；能力不足时明确说明，或通过已有接口注入适配器。

[仓库能力总索引](https://github.com/bkcarlos/goparts/blob/main/AI_GUIDE.md) 用于查找其他模块；
该链接指向主分支，不能替代已安装版本的接口依据。根目录总索引不随这个独立 module 一起下载。
