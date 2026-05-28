# 中间件系统（Middleware）

## Kratos中间件体系

Kratos中间件采用**洋葱模型**，请求依次经过各中间件，响应逆向返回：

```
Request → Recovery → Tracing → Validate → JWT → RateLimit → Service Handler
                                                                      ↓
Response ← Recovery ← Tracing ← Validate ← JWT ← RateLimit ← ←←←←←←←
```

## HTTP服务器中间件注册

**文件**：@http.go:116-152

```go
middlewares := []middleware.Middleware{
    recovery.Recovery(),        // 全局：panic自动恢复
}

// 链路追踪（可选）
if tracingEnabled {
    middlewares = append(middlewares, tracing.Server())
}

// 参数校验（将英文错误转为中文）
middlewares = append(middlewares, chineseValidate())

// 选择性中间件：频率限制（仅对特定路由生效）
middlewares = append(middlewares,
    selector.Server(
        RateLimitMiddleware(authRepo),
    ).Match(func(ctx context.Context, operation string) bool {
        _, needRateLimit := rateLimitOperations[operation]  // 白名单路由
        return needRateLimit
    }).Build(),
)

// JWT鉴权（非公开路由）
middlewares = append(middlewares,
    selector.Server(
        kratosJwt.Server(...),
        TokenBlacklistMiddleware(authRepo, userRepo),  // 黑名单 + 用户状态检查
    ).Match(func(ctx context.Context, operation string) bool {
        _, isPublic := publicOperations[operation]
        return !isPublic  // 公开路由跳过JWT
    }).Build(),
)

http.NewServer(http.Middleware(middlewares...))
```

**关键机制**：`selector.Server(...).Match(...)` 实现路由选择性中间件。

## 自定义中间件开发

### 1. Token黑名单中间件

**文件**：@middleware.go:25-51

```go
func TokenBlacklistMiddleware(authRepo biz.UserAuthRepo, userRepo biz.UserRepo) middleware.Middleware {
    return func(handler middleware.Handler) middleware.Handler {
        return func(ctx context.Context, req interface{}) (interface{}, error) {
            // 1. 提取Authorization头
            tr, ok := transport.FromServerContext(ctx)
            if !ok {
                return handler(ctx, req)
            }
            authHeader := tr.RequestHeader().Get("Authorization")
            if authHeader == "" || !strings.HasPrefix(authHeader, "Bearer ") {
                return handler(ctx, req)
            }
            tokenStr := strings.TrimPrefix(authHeader, "Bearer ")

            // 2. Redis黑名单检查
            if authRepo.IsTokenBlacklisted(ctx, tokenStr) {
                return nil, kratosJwt.ErrTokenInvalid
            }

            // 3. 实时检查用户禁用状态
            if claims, ok := kratosJwt.FromContext(ctx); ok {
                if c, ok := claims.(*pkg.Claims); ok && c.UserID > 0 {
                    if u, err := userRepo.FindByID(ctx, c.UserID); err == nil && u != nil && u.Status == 2 {
                        return nil, kratosErrors.Forbidden("ACCOUNT_DISABLED", "账号已被禁用")
                    }
                }
            }

            // 4. 继续执行后续handler
            return handler(ctx, req)
        }
    }
}
```

**设计要点**：
- 从Kratos transport提取请求头（不依赖HTTP Request对象）
- Context中提取JWT Claims（Kratos JWT中间件注入）
- 失败返回Kratos Error（自动映射HTTP状态码）

### 2. 验证码频率限制中间件

**文件**：@middleware.go:94-124

```go
func RateLimitMiddleware(authRepo biz.UserAuthRepo) middleware.Middleware {
    return func(handler middleware.Handler) middleware.Handler {
        return func(ctx context.Context, req interface{}) (interface{}, error) {
            // 1. 提取发送目标（手机号/邮箱）
            var target string
            switch r := req.(type) {
            case *userv1.SendSmsCodeRequest:
                target = r.Phone
            case *userv1.SendEmailCodeRequest:
                target = r.Email
            }

            // 2. 目标频率检查（同一手机号60秒内只能发送1次）
            if target != "" {
                if err := authRepo.CheckSendCodeRate(ctx, target); err != nil {
                    return nil, err
                }
            }

            // 3. IP频率检查（同一IP每分钟最多5次）
            if ip := getClientIP(ctx); ip != "" {
                if err := authRepo.CheckIPRate(ctx, ip); err != nil {
                    return nil, err
                }
            }

            return handler(ctx, req)
        }
    }
}
```

**路由白名单**：
```go
var rateLimitOperations = map[string]struct{}{
    userv1.OperationUserAuthSendSmsCode:     {},
    userv1.OperationUserAuthSendEmailCode:   {},
}
```

### 3. 数据中心OAuth鉴权中间件

**文件**：@middleware.go:126-172

```go
func DatacenterAuthMiddleware(c *conf.Data) middleware.Middleware {
    return func(handler middleware.Handler) middleware.Handler {
        return func(ctx context.Context, req interface{}) (interface{}, error) {
            // 1. 检查配置
            if c == nil || c.Datacenter == nil || c.Datacenter.BearerToken == "" {
                return nil, kratosErrors.Unauthorized("UNAUTHORIZED", "未注册数据中心鉴权配置")
            }

            // 2. 校验Bearer Token（非JWT，简单字符串比对）
            tr, ok := transport.FromServerContext(ctx)
            authHeader := strings.TrimSpace(tr.RequestHeader().Get("Authorization"))
            tokenStr := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
            if tokenStr != c.Datacenter.BearerToken {
                return nil, kratosErrors.Unauthorized("UNAUTHORIZED", "无效的 access token")
            }

            // 3. IP白名单校验（可选）
            if len(c.Datacenter.IpWhiteList) > 0 {
                clientIP := getClientIP(ctx)
                if _, allowed := c.Datacenter.IpWhiteList[clientIP]; !allowed {
                    return nil, kratosErrors.Unauthorized("UNAUTHORIZED", "ip白名单校验不通过")
                }
            }

            return handler(ctx, req)
        }
    }
}
```

**路由匹配**：
```go
selector.Server(DatacenterAuthMiddleware(dc)).Match(func(ctx context.Context, operation string) bool {
    return operation == userv1.OperationUserAuthGenerateDatacenterOAuthCode
}).Build()
```

## 自定义路由中间件（JWTFilter）

**场景**：SSE流式接口、文件下载等自定义Handler（不走Kratos中间件链）

**文件**：@middleware.go:53-92

```go
func JWTFilter(authRepo biz.UserAuthRepo, userRepo biz.UserRepo) kratosHttp.FilterFunc {
    return func(next http.Handler) http.Handler {
        return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
            // 1. 手动提取Authorization头
            authHeader := r.Header.Get("Authorization")
            if authHeader == "" || !strings.HasPrefix(authHeader, "Bearer ") {
                kratosHttp.DefaultErrorEncoder(w, r, kratosErrors.Unauthorized("UNAUTHORIZED", "未提供token"))
                return
            }

            // 2. 手动解析JWT
            tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
            claims := &pkg.Claims{}
            token, err := jwt.ParseWithClaims(tokenStr, claims, func(t *jwt.Token) (interface{}, error) {
                return pkg.JwtSecret, nil
            })
            if err != nil || !token.Valid {
                kratosHttp.DefaultErrorEncoder(w, r, kratosErrors.Unauthorized("UNAUTHORIZED", "token无效"))
                return
            }

            // 3. 黑名单检查
            if authRepo.IsTokenBlacklisted(r.Context(), tokenStr) {
                kratosHttp.DefaultErrorEncoder(w, r, kratosErrors.Unauthorized("UNAUTHORIZED", "token已失效"))
                return
            }

            // 4. 用户状态检查
            if claims.UserID > 0 {
                if u, err := userRepo.FindByID(r.Context(), claims.UserID); err == nil && u != nil && u.Status == 2 {
                    kratosHttp.DefaultErrorEncoder(w, r, kratosErrors.Forbidden("ACCOUNT_DISABLED", "账号已被禁用"))
                    return
                }
            }

            // 5. 注入Claims到Context
            ctx := kratosJwt.NewContext(r.Context(), claims)
            next.ServeHTTP(w, r.WithContext(ctx))
        })
    }
}
```

**使用方式**：
```go
// http.go:220
auth := srv.Route("/", JWTFilter(authRepo, userRepo))  // 路由组前置JWT校验
auth.POST("/model/send", chatHandler.HandleChatCompletions)
auth.GET("/file/download", fileDownloadHandler)
```

## 客户端IP提取

**文件**：@middleware.go:174-196

```go
func getClientIP(ctx context.Context) string {
    tr, ok := transport.FromServerContext(ctx)
    if !ok {
        return "unknown"
    }

    // 优先级：X-Real-IP > X-Forwarded-For > RemoteAddr
    if ip := tr.RequestHeader().Get("X-Real-IP"); ip != "" {
        return strings.TrimSpace(ip)
    }
    if forwarded := tr.RequestHeader().Get("X-Forwarded-For"); forwarded != "" {
        return strings.TrimSpace(strings.Split(forwarded, ",")[0])  // 取第一个IP
    }

    // 从HTTP Request提取RemoteAddr
    if ht, ok := tr.(*kratosHttp.Transport); ok {
        if r := ht.Request(); r != nil && r.RemoteAddr != "" {
            ip, _, _ := net.SplitHostPort(r.RemoteAddr)
            if ip != "" {
                return ip
            }
        }
    }

    return "unknown"
}
```

## 中间件开发要点

1. **使用Kratos transport提取请求头**（不依赖HTTP Request对象）
2. **返回Kratos Error**（自动映射HTTP状态码）
3. **Context传递**：中间件注入的信息通过Context向下传递（如JWT Claims）
4. **选择性中间件**：`selector.Server().Match()` 按路由白名单匹配
5. **自定义路由中间件**：使用 `http.FilterFunc`（HTTP级别，非Kratos Middleware）

---

**延伸阅读**：
- [authentication/README.md](../authentication/README.md) - JWT认证体系