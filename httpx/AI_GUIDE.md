# httpx：LLM 使用指南

本文件说明当前源码快照中的能力。它不会因 go get 自动进入 LLM 上下文，需由使用方显式读取。

- 用途：服务端 HTTP 辅助：严格 JSON 解码、JSON 响应、可注入的错误渲染、分页解析、内嵌前端（SPA）处理器。
- Module：`github.com/bkcarlos/goparts/httpx`；最低 Go 1.21。仅依赖标准库，不导入其他兄弟模块。
- 详细接入：[README](README.md)。真实签名以当前选中版本的 Go 源码和 go doc 为准。

## 使用前核对

在调用方项目中执行（未安装时按项目要求安装指定版本，不自动升级）：

```sh
go list -m -json github.com/bkcarlos/goparts/httpx
go doc github.com/bkcarlos/goparts/httpx
go doc github.com/bkcarlos/goparts/httpx.DecodeJSON
go doc github.com/bkcarlos/goparts/httpx.ErrorConfig
go doc github.com/bkcarlos/goparts/httpx.SPAHandler
```

检查 Version、Dir、Replace；使用 Dir 指向的本地文件，不猜测缓存路径。若有 replace，优先核对实际替换源码。

## API 导航

`DecodeJSON`、`WriteJSON`、`NewErrorResponder`/`WriteError`、`ParsePage`、`SPAHandler`、`RequestError`。这里只列入口，不替代参数和返回值声明。

源码：[json.go](json.go) · [errors.go](errors.go) · [page.go](page.go) · [spa.go](spa.go)。

示例与行为验证：[examples/basic/main.go](examples/basic/main.go) · [httpx_test.go](httpx_test.go)。

## 必须保留的调用语义

- `DecodeJSON(w, r, dst, opts...)` 需要 `w`（用于 `MaxBytesReader`）；失败返回 `*RequestError`（400/413/415），消息只含字段名，不回显提交的值。默认拒绝未知字段、空 Body 和多余数据。
- `WriteJSON` 先序列化再写状态码，序列化失败得到干净的 500；204/304 不写 Body。
- `ErrorResponder` 默认把未知错误渲染为不暴露 `err.Error()` 的 500。对接 apperror 时在 `ErrorConfig.Map` 里用 `apperror.Describe` 与 `Registry.HTTPStatus` 构造 `Problem`；本模块不导入 apperror。
- `Handler()` 的签名与 `middleware.ErrorHandler` 一致，可传给 `middleware.WithErrorHandler`；`middleware.HTTPError` 通过 `HTTPStatus()/PublicMessage()` 被默认映射识别。
- `ParsePage` 对超限的 `page_size` 返回 400 而不是静默截断。
- `SPAHandler`：带扩展名的未知路径与 `NoFallbackPrefixes` 返回 404 而非 HTML；仅允许 GET/HEAD；`assets/` 下文件长缓存，其余 `no-cache`。

## 使用方验证

生成代码后，在业务项目执行相关 `go test` / `go vet`。区分编译成功、本地模拟测试和真实服务联调。
源码中不存在的类型或方法不可凭名字补全；能力不足时明确说明，或通过已有接口注入适配器。

[仓库能力总索引](https://github.com/bkcarlos/goparts/blob/main/AI_GUIDE.md) 用于查找其他模块；
该链接指向主分支，不能替代已安装版本的接口依据。根目录总索引不随这个独立 module 一起下载。
