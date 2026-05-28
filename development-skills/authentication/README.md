# JWT认证与鉴权体系

## 核心认证方案

本项目采用 **Kratos JWT Middleware** + **Access Token + Refresh Token 双令牌机制**，实现无状态认证 + 安全续签。

### 令牌设计

```
┌──────────────────────────────────────────────┐
│ Access Token（JWT）                           │
│ - 有效期：7天                                 │
│ - 存储位置：前端 localStorage/cookie         │
│ - 请求携带：Authorization: Bearer <token>    │
│ - 内容：UserID + ExpiresAt（HS256签名）      │
└──────────────────────────────────────────────┘

┌──────────────────────────────────────────────┐
│ Refresh Token（随机字符串）                   │
│ - 有效期：14天                                │
│ - 存储位置：数据库 user_refresh_tokens表     │
│ - 用途：续签Access Token                      │
│ - 安全：使用一次即失效（防重放攻击）          │
└──────────────────────────────────────────────┘
```

## 三层防护机制

### 1. JWT签名验证（Kratos Middleware）
```go
// http.go:139-152
selector.Server(
    kratosJwt.Server(
        func(token *jwt.Token) (interface{}, error) {
            return pkg.JwtSecret, nil  // 密钥验证
        },
        kratosJwt.WithClaims(func() jwt.Claims {
            return &pkg.Claims{}       // 自定义Claims
        }),
    ),
    TokenBlacklistMiddleware(...),     // 黑名单检查
).Match(func(ctx context.Context, operation string) bool {
    _, isPublic := publicOperations[operation]
    return !isPublic  // 仅非公开路由需鉴权
}).Build()
```

### 2. Token黑名单实时校验
- **触发时机**：用户 Logout → Access Token加入Redis黑名单（TTL=剩余有效期）
- **检查逻辑**：`TokenBlacklistMiddleware` → Redis `GET blacklist:{token}`
- **效果**：禁用账号立即生效，无需等待7天过期

### 3. 用户状态实时检查
```go
// middleware.go:40-46
if claims, ok := kratosJwt.FromContext(ctx); ok {
    if c, ok := claims.(*pkg.Claims); ok && c.UserID > 0 {
        if u, err := userRepo.FindByID(ctx, c.UserID); err == nil && u != nil && u.Status == 2 {
            return nil, kratosErrors.Forbidden("ACCOUNT_DISABLED", "账号已被禁用")
        }
    }
}
```

## 公开路由白名单

```go
// http.go:42-56
var publicOperations = map[string]struct{}{
    userv1.OperationUserAuthSendSmsCode:          {},  // 发送短信验证码
    userv1.OperationUserAuthLoginByPhone:         {},  // 手机号登录
    userv1.OperationUserAuthLoginByEmail:         {},  // 邮箱登录
    userv1.OperationUserAuthRefreshToken:         {},  // Token续签
    userv1.OperationUserAuthGetWeChatQRCode:      {},  // 微信扫码登录
    // ... 其他公开接口
}
```

**路由Operation命名规则**：
- Proto Service名 + RPC方法名 → `UserAuth_LoginByPhone` → `OperationUserAuthLoginByPhone`

## 认证流程

### 登录流程（多种方式）

```
┌──────────┐    POST /user/auth/login/phone     ┌───────────────┐
│  前端    │ ────────────────────────────────→ │ Service层     │
│          │   {phone: "138xxxx", code: "123456"}│ LoginByPhone  │
└──────────┘                                     └───────────────┘
                                                        ↓
                                                 ┌───────────────┐
                                                 │ Biz层         │
                                                 │ FindByPhone   │
                                                 └───────────────┘
                                                        ↓
                                                 ┌───────────────┐
                                                 │ Data层        │
                                                 │ Redis验证码   │
                                                 │ MySQL查用户   │
                                                 └───────────────┘
                                                        ↓
                                                 ┌───────────────┐
                                                 │ Service层     │
                                                 │ generateToken │
                                                 │ Pair()        │
                                                 └───────────────┘
                                                        ↓
┌──────────┐   LoginReply                        ┌───────────────┐
│  前端    │ ←───────────────────────────────── │ Access Token  │
│          │ {access_token, refresh_token}       │ Refresh Token │
└──────────┘                                     └───────────────┘
```

### Token续签流程

```
前端请求 → POST /user/auth/refresh-token {refresh_token: "xxx"}
         ↓
Service层 → authRepo.FindRefreshToken(token)
         ↓ 校验有效性（未过期 + 未被撤销）
         ↓ Revoke旧RefreshToken（防重放）
         ↓ 生成新Access Token + 新Refresh Token
         ↓ 返回新令牌对
```

### Logout流程

```
前端请求 → POST /user/auth/logout (携带Access Token)
         ↓
Service层 → 解析JWT获取过期时间
         ↓ authRepo.AddBlacklistToken(token, expiry)
         ↓ authRepo.RevokeUserRefreshTokens(userID)
         ↓ 返回LogoutReply{redirect_url}
```

## 自定义路由鉴权（SSE流式接口）

Proto生成的路由自动走Kratos中间件链，但**SSE流式接口需要自定义Handler**（不走中间件），因此需独立鉴权：

```go
// http.go:220-223
auth := srv.Route("/", JWTFilter(authRepo, userRepo))  // 自定义路由组（前置JWT校验）
auth.POST("/model/send", chatHandler.HandleChatCompletions)  // SSE对话
auth.POST("/drama/chapter/chat", chapterChatHandler.HandleChapterChat)  // 章节对话
```

**JWTFilter实现**：@middleware.go:56-92
- HTTP级别FilterFunc（非Kratos Middleware）
- 手动解析JWT → 黑名单检查 → 用户状态校验
- 失败返回401/403，成功注入Claims到Context

## Context提取UserID

```go
// auth_context.go:9-19
func UserIDFromContext(ctx context.Context) (int64, bool) {
    claims, ok := kratosJwt.FromContext(ctx)  // Kratos JWT中间件注入
    if !ok {
        return 0, false
    }
    customClaims, ok := claims.(*pkg.Claims)  // 类型断言
    if !ok {
        return 0, false
    }
    return customClaims.UserID, true
}

// Service层使用示例：
userID, ok := pkg.UserIDFromContext(ctx)
if !ok {
    return nil, kratosErrors.Unauthorized("UNAUTHORIZED", "未登录")
}
```

## OAuth第三方登录

### 微信扫码登录流程

```
1. 前端 → GetWeChatQRCode → 返回loginKey + 二维码URL
2. 用户扫码 → 微信回调 → WeChatCallback → Redis存储openid
3. 前端轮询 → LoginByWeChat{loginKey} → 检查openid状态
4. openid已写入 → FindOrCreateByWeChat → 创建/查找用户 → 返回JWT
```

### 数据中心OAuth（下游服务调用）

**独立鉴权方案**（非JWT）：
- **调用方**：数据中心后台服务器（Bearer Token + IP白名单）
- **中间件**：`DatacenterAuthMiddleware` → 仅对 `GenerateDatacenterOAuthCode` 接口生效
- **流程**：
  1. 数据中心用户登录 → 生成随机state → Redis存储（TTL=60s）
  2. 返回callback URL（含code + state）
  3. 前端跳转 → `LoginByDatacenterOAuth` → 验证state → 创建/绑定本地用户 → 返回JWT

## 安全防护措施

### 1. 验证码频率限制
```go
// middleware.go:94-124 RateLimitMiddleware
- 同一手机号/邮箱：60秒内只能发送1次
- 同一IP：每分钟最多5次
- Redis计数器 + TTL自动过期
```

### 2. 登录频率限制
```go
// authRepo.CheckLoginRate(account)
- 同一账号连续失败：锁定5分钟
- 成功登录后重置计数
- 防暴力破解
```

### 3. 用户归属校验
```go
// file.go:256-259 文件下载归属校验
if rec.UploaderID != nil && *rec.UploaderID != uint64(userID) {
    w.WriteHeader(stdhttp.StatusForbidden)  // 禁止下载他人文件
    return nil
}
```

## 代码文件索引

| 文件 | 功能 |
|-----|-----|
| @jwt.go | JWT生成/解析、Claims定义 |
| @auth_context.go | Context提取UserID |
| @middleware.go | Token黑名单中间件、JWTFilter、限流中间件 |
| @http.go | HTTP服务器初始化、中间件注册、公开路由白名单 |
| @user_auth.go（Service） | 登录接口实现、Token续签、OAuth流程 |
| @user_auth.go（Data） | Redis验证码存储、黑名单、RefreshToken管理 |

---

**延伸阅读**：
- [middleware-system/README.md](../middleware-system/README.md) - 自定义中间件开发
- [user-management/README.md](../user-management/README.md) - 用户管理业务逻辑