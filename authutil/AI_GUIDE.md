# authutil：LLM 使用指南

本文件说明当前源码快照中的能力。它不会因 go get 自动进入 LLM 上下文，需由使用方显式读取。

- 用途：认证相关安全原语：Argon2id（PHC）口令哈希与防用户枚举的 DummyVerify、安全令牌与摘要、PKCE S256、防开放重定向校验。
- Module：`github.com/bkcarlos/goparts/authutil`；最低 Go 1.21。依赖标准库与 `golang.org/x/crypto`（argon2），不导入其他兄弟模块。
- 详细接入：[README](README.md)。真实签名以当前选中版本的 Go 源码和 go doc 为准。

## 使用前核对

在调用方项目中执行（未安装时按项目要求安装指定版本，不自动升级）：

```sh
go list -m -json github.com/bkcarlos/goparts/authutil
go doc github.com/bkcarlos/goparts/authutil
go doc github.com/bkcarlos/goparts/authutil.PasswordHasher
go doc github.com/bkcarlos/goparts/authutil.ValidateRedirect
go doc github.com/bkcarlos/goparts/authutil.NewPrefixedToken
```

检查 Version、Dir、Replace；使用 Dir 指向的本地文件，不猜测缓存路径。若有 replace，优先核对实际替换源码。

## API 导航

`NewPasswordHasher`/`HashPassword`/`VerifyPassword`/`DummyVerify`、`NewToken`/`NewPrefixedToken`/`SHA256Hex`/`SecureEqual`、`PKCEChallengeS256`/`VerifyPKCES256`、`ValidateRedirect`/`SafeRedirect`。这里只列入口，不替代参数和返回值声明。

源码：[password.go](password.go) · [token.go](token.go) · [redirect.go](redirect.go)。

示例与行为验证：[examples/basic/main.go](examples/basic/main.go) · [authutil_test.go](authutil_test.go)。

## 必须保留的调用语义

- 这是原语集合而非认证框架：不存储数据，也不决定锁定、会话或口令策略。
- `Verify` 只在存储的哈希损坏时返回错误（`ErrInvalidHash`），口令错误是 `(false, nil)`；校验使用哈希中保存的参数，解析时限制内存/迭代上限以防恶意记录。
- 用户不存在或被禁用时也要调用 `DummyVerify`，使耗时与真实校验接近；`NeedsRehash` 为 true 时在登录成功后重新哈希保存。
- 每次哈希占用 `Params.Memory` 内存，需要时对并发登录加信号量；默认 64 MiB、t=3、p=2，请按硬件调参。
- 高熵令牌只存 `SHA256Hex` 摘要；口令不要用 SHA-256。比较用 `SecureEqual`，不要用 `==`。
- `ValidateRedirect` 只返回通过校验的原值；相对路径必须以单个 `/` 开头，绝对 URL 的主机须在白名单内，通配符 `*.example.com` 不匹配裸域名。无白名单时拒绝所有绝对 URL。

## 使用方验证

生成代码后，在业务项目执行相关 `go test` / `go vet`。区分编译成功、本地模拟测试和真实服务联调。
源码中不存在的类型或方法不可凭名字补全；能力不足时明确说明，或通过已有接口注入适配器。

[仓库能力总索引](https://github.com/bkcarlos/goparts/blob/main/AI_GUIDE.md) 用于查找其他模块；
该链接指向主分支，不能替代已安装版本的接口依据。根目录总索引不随这个独立 module 一起下载。
