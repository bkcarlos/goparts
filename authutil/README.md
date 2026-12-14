# Authutil 独立模块

[LLM 使用指南](AI_GUIDE.md)：按当前版本查找能力、源码入口和调用约定。

[返回模块总览](../README.md) · [中间件](../middleware/README.md) · [限流](../ratelimit/README.md)

模块名 `github.com/bkcarlos/goparts/authutil`，Go 1.21+，依赖标准库和 `golang.org/x/crypto`（仅用 argon2）。
收集认证代码里反复手写又容易写错的安全原语。它不是认证框架：不存储数据，也不决定锁定、会话或口令策略。

## 口令哈希（Argon2id，PHC 格式）

```go
hasher, _ := authutil.NewPasswordHasher(authutil.DefaultParams) // 64 MiB, t=3, p=2

stored, _ := hasher.Hash(password) // $argon2id$v=19$m=65536,t=3,p=2$<salt>$<key>

user, err := repo.Find(username)
if err != nil || !user.Active {
    hasher.DummyVerify(password) // 耗时与真实校验接近，避免暴露用户名是否存在
    return errInvalidCredentials
}
ok, err := hasher.Verify(password, user.Hash) // err 仅表示哈希损坏
if err != nil || !ok { return errInvalidCredentials }
if hasher.NeedsRehash(user.Hash) { /* 重新 Hash 并保存，平滑升级成本参数 */ }
```

校验使用哈希里保存的参数，因此提高成本后旧哈希仍可验证。解析时对内存、迭代、线程和长度设上限，被篡改的记录无法让服务分配巨量内存。
与参考实现的向量兼容（测试内含）。每次哈希占用 `Params.Memory`，小机器上请限制并发登录数。

## 令牌与摘要

- `NewToken(n)`（base64url，至少 16 字节熵）、`NewPrefixedToken("vmcp_", 32)`（便于密钥扫描和日志脱敏匹配）、`HasPrefix`。
- `SHA256Hex(token)`：数据库只存高熵令牌的摘要；口令请用上面的 Argon2id，不要用 SHA-256。
- `SecureEqual(a, b)`：先哈希再常量时间比较，对内容和长度都不泄露。

## PKCE S256

`NewPKCEVerifier`、`PKCEChallengeS256`、`VerifyPKCES256`（按 RFC 7636 校验 verifier 的长度与字符集，常量时间比较；含 RFC 附录向量测试）。

## 开放重定向

```go
next := authutil.SafeRedirect(r.URL.Query().Get("next"), "/", "app.example.com", "*.corp.example.com")
http.Redirect(w, r, next, http.StatusSeeOther)
```

接受以单个 `/` 开头的站内路径，以及主机在白名单内的 http(s) 绝对 URL（`*.example.com` 在标签边界匹配，不含裸域名）。
拒绝 `//host`、反斜杠、控制字符（浏览器会剥掉 tab/换行）、`javascript:`/`data:` 等协议、用户信息（`good.com@evil.com`）、
`/%2F`、`/%5C` 开头的编码斜杠，以及后缀/前缀欺骗域名。基于解析后的主机判断，包含模糊测试。

## 验证

本目录 `GOWORK=off go test -race ./...`；`go test -run='^$' -fuzz=FuzzValidateRedirect -fuzztime=10s .` 运行重定向模糊测试。
本模块提供原语，密码学参数是否满足你的合规要求需自行评估。
