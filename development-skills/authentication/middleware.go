package server

import (
	"context"
	"net"
	"net/http"
	"strings"

	userv1 "github.com/go-kratos/kratos-layout/api/user/v1"
	"github.com/go-kratos/kratos-layout/internal/biz"
	"github.com/go-kratos/kratos-layout/internal/conf"
	"github.com/go-kratos/kratos-layout/internal/pkg"

	kratosErrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/middleware"
	kratosJwt "github.com/go-kratos/kratos/v2/middleware/auth/jwt"
	"github.com/go-kratos/kratos/v2/middleware/validate"
	"github.com/go-kratos/kratos/v2/transport"
	kratosHttp "github.com/go-kratos/kratos/v2/transport/http"
	"github.com/golang-jwt/jwt/v5"
)

// TokenBlacklistMiddleware 返回 Kratos 中间件，在 JWT 验证通过后检查 token 是否已被加入黑名单，
// 同时实时检查用户状态，禁用账号立即拒绝所有请求。
func TokenBlacklistMiddleware(authRepo biz.UserAuthRepo, userRepo biz.UserRepo) middleware.Middleware {
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req interface{}) (interface{}, error) {
			tr, ok := transport.FromServerContext(ctx)
			if !ok {
				return handler(ctx, req)
			}
			authHeader := tr.RequestHeader().Get("Authorization")
			if authHeader == "" || !strings.HasPrefix(authHeader, "Bearer ") {
				return handler(ctx, req)
			}
			tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
			if authRepo.IsTokenBlacklisted(ctx, tokenStr) {
				return nil, kratosJwt.ErrTokenInvalid
			}
			// 实时检查用户禁用状态
			if claims, ok := kratosJwt.FromContext(ctx); ok {
				if c, ok := claims.(*pkg.Claims); ok && c.UserID > 0 {
					if u, err := userRepo.FindByID(ctx, c.UserID); err == nil && u != nil && u.Status == 2 {
						return nil, kratosErrors.Forbidden("ACCOUNT_DISABLED", "账号已被禁用，请联系客服")
					}
				}
			}
			return handler(ctx, req)
		}
	}
}

// JWTFilter 返回用于自定义路由（SSE、占位路由等）的 JWT 鉴权 FilterFunc。
// 自定义 handler 不走 Kratos 中间件链，因此需要独立的 HTTP 级别鉴权。
// token 格式：Authorization: Bearer <token>（与 kratosJwt.Server 保持一致）
func JWTFilter(authRepo biz.UserAuthRepo, userRepo biz.UserRepo) kratosHttp.FilterFunc {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authHeader := r.Header.Get("Authorization")
			if authHeader == "" || !strings.HasPrefix(authHeader, "Bearer ") {
				kratosHttp.DefaultErrorEncoder(w, r, kratosErrors.Unauthorized("UNAUTHORIZED", "未提供token"))
				return
			}

			tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
			claims := &pkg.Claims{}
			token, err := jwt.ParseWithClaims(tokenStr, claims, func(t *jwt.Token) (interface{}, error) {
				return pkg.JwtSecret, nil
			})
			if err != nil || !token.Valid {
				kratosHttp.DefaultErrorEncoder(w, r, kratosErrors.Unauthorized("UNAUTHORIZED", "token无效或已过期"))
				return
			}

			if authRepo.IsTokenBlacklisted(r.Context(), tokenStr) {
				kratosHttp.DefaultErrorEncoder(w, r, kratosErrors.Unauthorized("UNAUTHORIZED", "token已失效"))
				return
			}

			// 实时检查用户禁用状态
			if claims.UserID > 0 {
				if u, err := userRepo.FindByID(r.Context(), claims.UserID); err == nil && u != nil && u.Status == 2 {
					kratosHttp.DefaultErrorEncoder(w, r, kratosErrors.Forbidden("ACCOUNT_DISABLED", "账号已被禁用，请联系客服"))
					return
				}
			}

			ctx := kratosJwt.NewContext(r.Context(), claims)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// RateLimitMiddleware 验证码发送频率限制中间件，需配合 selector 仅对发送验证码接口生效。
func RateLimitMiddleware(authRepo biz.UserAuthRepo) middleware.Middleware {
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req interface{}) (interface{}, error) {
			// 提取发送目标（手机号/邮箱）
			var target string
			switch r := req.(type) {
			case *userv1.SendSmsCodeRequest:
				target = r.Phone
			case *userv1.SendEmailCodeRequest:
				target = r.Email
			}

			// 目标频率检查：同一手机号/邮箱 60 秒内只能发送 1 次
			if target != "" {
				if err := authRepo.CheckSendCodeRate(ctx, target); err != nil {
					return nil, err
				}
			}

			// IP 频率检查：同一 IP 每分钟最多 5 次
			if ip := getClientIP(ctx); ip != "" {
				if err := authRepo.CheckIPRate(ctx, ip); err != nil {
					return nil, err
				}
			}

			return handler(ctx, req)
		}
	}
}

// DatacenterAuthMiddleware 数据中心下游调用鉴权中间件。
// 通过 selector 仅对 GenerateDatacenterOAuthCode 接口生效。
// 校验规则：
//  1. Authorization: Bearer <token> 必须匹配配置的 bearer_token
//  2. 若配置了 ip_white_list，则客户端 IP 必须在白名单中（精确匹配）
func DatacenterAuthMiddleware(c *conf.Data) middleware.Middleware {
	return func(handler middleware.Handler) middleware.Handler {
		return func(ctx context.Context, req interface{}) (interface{}, error) {
			// 检查数据中心鉴权配置是否完整（addr、bearer_token 等），未配置则拒绝所有请求
			if c == nil || c.Datacenter == nil || c.Datacenter.BearerToken == "" {
				return nil, kratosErrors.Unauthorized("UNAUTHORIZED", "未注册数据中心鉴权配置")
			}

			// 从 Kratos transport 上下文获取请求头信息
			tr, ok := transport.FromServerContext(ctx)
			if !ok {
				return nil, kratosErrors.Unauthorized("UNAUTHORIZED", "请求上下文异常")
			}

			// 校验步骤 1：提取并验证 Bearer Token
			// 数据中心调用时需在请求头携带 Authorization: Bearer <配置的 bearer_token>
			authHeader := strings.TrimSpace(tr.RequestHeader().Get("Authorization"))
			if authHeader == "" {
				return nil, kratosErrors.Unauthorized("UNAUTHORIZED", "未提供 access token")
			}
			// 去掉 "Bearer " 前缀，得到实际 token
			// 若 tokenStr == authHeader 说明原始值不含 "Bearer " 前缀，格式不合法
			tokenStr := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
			if tokenStr == authHeader || tokenStr != c.Datacenter.BearerToken {
				return nil, kratosErrors.Unauthorized("UNAUTHORIZED", "无效的 access token")
			}

			// 校验步骤 2：IP 白名单（可选）
			// 若配置了 ip_white_list，则客户端 IP 必须在白名单中；白名单为空则跳过此检查
			// 格式：map[IP地址]描述，如 {"10.0.1.100": "数据中心服务器"}
			if len(c.Datacenter.IpWhiteList) > 0 {
				clientIP := getClientIP(ctx)
				if _, allowed := c.Datacenter.IpWhiteList[clientIP]; !allowed {
					return nil, kratosErrors.Unauthorized("UNAUTHORIZED", "ip白名单校验不通过")
				}
			}

			// 鉴权通过，继续执行后续 handler（进入 Service 层）
			return handler(ctx, req)
		}
	}
}

// getClientIP 从 Kratos transport context 提取客户端 IP（优先 X-Real-IP > X-Forwarded-For > RemoteAddr）。
func getClientIP(ctx context.Context) string {
	tr, ok := transport.FromServerContext(ctx)
	if !ok {
		return "unknown"
	}
	if ip := tr.RequestHeader().Get("X-Real-IP"); ip != "" {
		return strings.TrimSpace(ip)
	}
	if ip := tr.RequestHeader().Get("X-Forwarded-For"); ip != "" {
		return strings.TrimSpace(strings.Split(ip, ",")[0])
	}
	// 尝试从 HTTP Request 获取 RemoteAddr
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

// chineseValidate 包装 Kratos validate 中间件，将 protoc-gen-validate 生成的英文错误转为中文提示。
func chineseValidate() middleware.Middleware {
	v := validate.Validator()
	return func(handler middleware.Handler) middleware.Handler {
		wrapped := v(handler)
		return func(ctx context.Context, req interface{}) (interface{}, error) {
			reply, err := wrapped(ctx, req)
			if err != nil {
				if se := kratosErrors.FromError(err); se.Reason == "VALIDATOR" {
					return nil, kratosErrors.BadRequest("INVALID_PARAM", "参数校验失败")
				}
			}
			return reply, err
		}
	}
}
