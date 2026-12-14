# Httpx 独立模块

[LLM 使用指南](AI_GUIDE.md)：按当前版本查找能力、源码入口和调用约定。

[返回模块总览](../README.md) · [中间件](../middleware/README.md) · [编码错误](../apperror/README.md)

模块名 `github.com/bkcarlos/goparts/httpx`，Go 1.21+，仅依赖标准库。提供服务端 handler 里反复手写的部分：
严格 JSON 解码、JSON 响应、可注入的统一错误渲染、分页参数解析，以及内嵌前端的 SPA 处理器。

## 使用

```go
responder := httpx.NewErrorResponder(httpx.ErrorConfig{})

func create(w http.ResponseWriter, r *http.Request) {
    var in CreateUser
    if err := httpx.DecodeJSON(w, r, &in, httpx.MaxBytes(64<<10)); err != nil {
        responder.Write(w, r, err) // 400/413/415，消息不回显提交的值
        return
    }
    page, err := httpx.ParsePage(r, httpx.PageConfig{DefaultSize: 20, MaxSize: 100})
    if err != nil { responder.Write(w, r, err); return }
    _ = httpx.WriteJSON(w, http.StatusCreated, result)
}
```

完整可运行示例：[examples/basic/main.go](examples/basic/main.go)。

## JSON 请求与响应

- `DecodeJSON`：大小上限（默认 1 MiB，超出 413）、Content-Type 存在时必须是 `application/json` 或 `+json`（415）、
  拒绝未知字段、类型不符、空 Body、截断和尾随数据（400）。选项：`MaxBytes`、`AllowUnknownFields`、`AllowEmptyBody`、`SkipMediaTypeCheck`。
- `WriteJSON`：先序列化再写状态码，失败得到干净的 500；204/304 不写 Body。

## 统一错误

`ErrorResponder` 把任意 error 渲染为 `{"error":{"code","message","details"}}`（`Envelope` 可换格式）。
默认映射识别带有 `HTTPStatus()`、`ErrorCode()`、`PublicMessage()` 方法的错误（`*RequestError` 和 `middleware.HTTPError` 都满足），
未知错误一律是不暴露 `err.Error()` 的 500；`OnError` 钩子用于记录原始错误。

对接 apperror（本模块不导入它）：

```go
resp := httpx.NewErrorResponder(httpx.ErrorConfig{
    Map: func(err error) httpx.Problem {
        d := apperror.Describe(err)
        return httpx.Problem{Status: registry.HTTPStatus(err), Code: d.Code, Message: d.Message}
    },
})
// 中间件错误使用同一格式：
mw := middleware.Recover(onPanic, middleware.WithErrorHandler(resp.Handler()))
```

## 分页

`ParsePage(r, PageConfig{PageParam, SizeParam, DefaultSize, MaxSize})` 解析 `page`（从 1 起）和 `page_size`，返回
`Page{Number, Size, Offset, Limit}`。非法、非正数或超过 `MaxSize` 的值返回 400，不静默截断。

## 内嵌前端

```go
//go:embed dist
var dist embed.FS
sub, _ := fs.Sub(dist, "dist")
mux.Handle("/", httpx.SPAHandler(sub, httpx.SPAConfig{NoFallbackPrefixes: []string{"api/"}}))
```

存在的文件带 ETag/Range 支持；`assets/` 下按内容哈希的文件长缓存（immutable），其余（含入口页）`no-cache`；
无扩展名的未知路径回退到 `index.html`（History API）；带扩展名的未知路径和 `NoFallbackPrefixes` 返回 404，不返回 HTML；只接受 GET/HEAD。

## 验证

本目录 `GOWORK=off go test -race ./...`。测试覆盖解码各类拒绝路径与不泄露提交值、序列化失败、
错误映射与自定义信封、分页边界、SPA 回退/缓存头/条件请求/路径穿越。
