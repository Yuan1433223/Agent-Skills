package server

import (
	"context"
	"fmt"
	"io"
	stdhttp "net/http"
	neturl "net/url"
	"strconv"
	"strings"
	"time"

	agentv1 "github.com/go-kratos/kratos-layout/api/agent/v1"
	dramav1 "github.com/go-kratos/kratos-layout/api/drama/v1"
	greeterv1 "github.com/go-kratos/kratos-layout/api/helloworld/v1"
	llmv1 "github.com/go-kratos/kratos-layout/api/llm/v1"
	modelv1 "github.com/go-kratos/kratos-layout/api/model/v1"
	openclawv1 "github.com/go-kratos/kratos-layout/api/openclaw/v1"
	userv1 "github.com/go-kratos/kratos-layout/api/user/v1"
	"github.com/go-kratos/kratos-layout/internal/biz"
	"github.com/go-kratos/kratos-layout/internal/conf"
	"github.com/go-kratos/kratos-layout/internal/pkg"
	"github.com/go-kratos/kratos-layout/internal/service"
	"github.com/go-kratos/kratos/v2/middleware/tracing"
	"github.com/golang-jwt/jwt/v5"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	tracesdk "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.4.0"

	"github.com/go-kratos/kratos/v2/log"
	"github.com/go-kratos/kratos/v2/middleware"
	kratosJwt "github.com/go-kratos/kratos/v2/middleware/auth/jwt"
	"github.com/go-kratos/kratos/v2/middleware/recovery"
	"github.com/go-kratos/kratos/v2/middleware/selector"
	"github.com/go-kratos/kratos/v2/transport/http"
)

// publicOperations 定义不需要 JWT 鉴权的公开路由，其余路由默认受保护。
var publicOperations = map[string]struct{}{
	userv1.OperationUserAuthSendSmsCode:                 {},
	userv1.OperationUserAuthLoginByPhone:                {},
	userv1.OperationUserAuthLoginByEmail:                {},
	userv1.OperationUserAuthLoginByPassword:             {},
	userv1.OperationUserAuthGenerateDatacenterOAuthCode: {},
	userv1.OperationUserAuthLoginByDatacenterOAuth:      {},
	userv1.OperationUserAuthRefreshToken:                {},
	userv1.OperationUserAuthGetTimestamp:                {},
	userv1.OperationUserAuthSendEmailCode:               {},
	userv1.OperationUserAuthGetWeChatQRCode:             {},
	userv1.OperationUserAuthLoginByWeChat:               {},
	userv1.OperationUserAuthWeChatCallback:              {},
	greeterv1.OperationGreeterSayHello:                  {},
}

// rateLimitOperations 定义需要频率限制的路由（验证码发送 + 登录接口 + 刷新令牌）。
var rateLimitOperations = map[string]struct{}{
	userv1.OperationUserAuthSendSmsCode:     {},
	userv1.OperationUserAuthSendEmailCode:   {},
	userv1.OperationUserAuthLoginByPhone:    {},
	userv1.OperationUserAuthLoginByEmail:    {},
	userv1.OperationUserAuthLoginByPassword: {},
	userv1.OperationUserAuthRefreshToken:    {},
}

func NewHTTPServer(
	c *conf.Server,
	dc *conf.Data,
	tc *conf.Trace,
	greeter *service.GreeterService,
	userAuth *service.UserAuthService,
	user *service.UserService,
	agent *service.AgentService,
	llmModel *service.LlmModelService,
	dramaAsset *service.DramaAssetService,
	dramaProject *service.DramaProjectService,
	dramaStyle *service.DramaStyleService,
	dramaChapter *service.DramaChapterService,
	storyboardVideo *service.StoryboardVideoService,
	chatHandler *service.ChatHandler,
	chapterChatHandler *service.ChapterChatHandler,
	modelChat *service.ModelChatService,
	modelTask *service.ModelTaskService,
	modelRole *service.ModelRoleService,
	modelMulti *service.ModelMultiService,
	dramaStoryboard *service.DramaStoryboardService,
	userWork *service.UserWorkService,
	openclawInstance *service.OpenClawInstanceService,
	openclawChannel *service.OpenClawChannelService,
	openclawSkill *service.OpenClawSkillService,
	openclawProvider *service.OpenClawProviderService,
	openclawCron *service.OpenClawCronService,
	announcement *service.AnnouncementService,
	kuaipay *service.KuaipayService,
	videoUc *biz.StoryboardVideoUsecase,
	taskUc *biz.TaskUsecase,
	authRepo biz.UserAuthRepo,
	userRepo biz.UserRepo,
	fileUc *biz.FileUsecase,
	logger log.Logger,
) *http.Server {
	// 从配置初始化 JWT 密钥
	pkg.InitJwtSecret(c.JwtSecret)

	// 仅在配置了 trace endpoint 时启用链路追踪
	tracingEnabled := tc != nil && tc.Endpoint != ""
	if tracingEnabled {
		if err := initTracer(tc); err != nil {
			log.NewHelper(logger).Warnf("failed to init tracer, tracing disabled: %v", err)
			tracingEnabled = false
		}
	}

	middlewares := []middleware.Middleware{
		recovery.Recovery(),
	}
	if tracingEnabled {
		middlewares = append(middlewares, tracing.Server())
	}
	middlewares = append(middlewares, chineseValidate())

	middlewares = append(middlewares,
		selector.Server(
			RateLimitMiddleware(authRepo),
		).Match(func(ctx context.Context, operation string) bool {
			_, needRateLimit := rateLimitOperations[operation]
			return needRateLimit
		}).Build(),
		// 数据中心下游鉴权：仅对 GenerateDatacenterOAuthCode 接口生效
		// 该接口由数据中心后台服务器调用（非用户），使用独立的 Bearer Token + IP 白名单鉴权（非 JWT）
		selector.Server(
			DatacenterAuthMiddleware(dc),
		).Match(func(ctx context.Context, operation string) bool {
			return operation == userv1.OperationUserAuthGenerateDatacenterOAuthCode
		}).Build(),
		selector.Server(
			kratosJwt.Server(
				func(token *jwt.Token) (interface{}, error) {
					return pkg.JwtSecret, nil
				},
				kratosJwt.WithClaims(func() jwt.Claims {
					return &pkg.Claims{}
				}),
			),
			TokenBlacklistMiddleware(authRepo, userRepo),
		).Match(func(ctx context.Context, operation string) bool {
			_, isPublic := publicOperations[operation]
			return !isPublic
		}).Build(),
	)

	var opts = []http.ServerOption{
		http.RequestDecoder(func(r *stdhttp.Request, v interface{}) error {
			if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
				return nil
			}
			return http.DefaultRequestDecoder(r, v)
		}),
		http.Middleware(middlewares...),
	}
	if c.Http.Network != "" {
		opts = append(opts, http.Network(c.Http.Network))
	}
	if c.Http.Addr != "" {
		opts = append(opts, http.Address(c.Http.Addr))
	}
	if c.Http.Timeout != nil {
		opts = append(opts, http.Timeout(c.Http.Timeout.AsDuration()))
	}
	srv := http.NewServer(opts...)

	// Proto 服务注册（路由自动生成，鉴权由 kratosJwt 中间件统一处理）
	greeterv1.RegisterGreeterHTTPServer(srv, greeter)
	userv1.RegisterUserAuthHTTPServer(srv, userAuth)
	userv1.RegisterUserHTTPServer(srv, user)
	userv1.RegisterUserWorkHTTPServer(srv, userWork)
	userv1.RegisterUserAnnouncementHTTPServer(srv, announcement)
	agentv1.RegisterAgentHTTPServer(srv, agent)
	llmv1.RegisterLlmModelHTTPServer(srv, llmModel)

	dramav1.RegisterDramaAssetHTTPServer(srv, dramaAsset)
	dramav1.RegisterDramaProjectHTTPServer(srv, dramaProject)
	dramav1.RegisterDramaStyleHTTPServer(srv, dramaStyle)
	dramav1.RegisterDramaChapterHTTPServer(srv, dramaChapter)
	dramav1.RegisterStoryboardVideoHTTPServer(srv, storyboardVideo)
	dramav1.RegisterDramaStoryboardHTTPServer(srv, dramaStoryboard)

	modelv1.RegisterModelChatHTTPServer(srv, modelChat)
	modelv1.RegisterModelTaskHTTPServer(srv, modelTask)
	modelv1.RegisterModelRoleHTTPServer(srv, modelRole)
	modelv1.RegisterModelMultiHTTPServer(srv, modelMulti)

	openclawv1.RegisterOpenClawInstanceHTTPServer(srv, openclawInstance)
	openclawv1.RegisterOpenClawChannelHTTPServer(srv, openclawChannel)
	openclawv1.RegisterOpenClawSkillHTTPServer(srv, openclawSkill)
	openclawv1.RegisterOpenClawProviderHTTPServer(srv, openclawProvider)
	openclawv1.RegisterOpenClawCronHTTPServer(srv, openclawCron)
	userv1.RegisterUserKuaipayHTTPServer(srv, kuaipay)

	// 不需要鉴权的公开占位路由
	siteConfig := map[string]interface{}{}
	if dc.Datacenter != nil {
		if dc.Datacenter.RechargeUrl != "" {
			siteConfig["recharge_url"] = dc.Datacenter.RechargeUrl
		}
		if dc.Datacenter.LogoutRedirectUrl != "" && dc.Datacenter.LoginFromUrl != "" {
			loginURL := dc.Datacenter.LogoutRedirectUrl
			separator := "?"
			if strings.Contains(loginURL, "?") {
				separator = "&"
			}
			siteConfig["datacenter_login_url"] = fmt.Sprintf("%s%slogin_from=%s", loginURL, separator, neturl.QueryEscape(dc.Datacenter.LoginFromUrl))
		}
	}
	registerPublicStubRoutes(srv, siteConfig)

	// 需要 JWT 鉴权的自定义路由（自定义 handler 不走 Kratos 中间件链，用 JWTFilter 校验）
	auth := srv.Route("/", JWTFilter(authRepo, userRepo))

	// 需要鉴权的占位路由
	registerAuthStubRoutes(auth)

	// SSE 对话（Proto 不支持 streaming，保持自定义 handler）
	auth.POST("/model/send", chatHandler.HandleChatCompletions)

	// 章节对话 SSE 流式
	auth.POST("/drama/chapter/chat", chapterChatHandler.HandleChapterChat)

	// OpenClaw 飞书扫码创建（流式接口）
	auth.POST("/openclaw/feishu/create", openclawChannel.HandleFeishuCreate)

	// OpenClaw 飞书绑定配对码
	auth.POST("/openclaw/feishu/bind-pairing", openclawChannel.HandleFeishuBindPairing)

	// 文件代理下载（绕过 CDN 跨域限制，鉴权后按 file_id 代理返回文件）
	auth.GET("/file/download", func(ctx http.Context) error {
		r := ctx.Request()
		w := ctx.Response()
		userID, _ := pkg.UserIDFromContext(r.Context())

		fileIDStr := r.URL.Query().Get("file_id")
		fileID, err := strconv.ParseInt(fileIDStr, 10, 64)
		if err != nil || fileID <= 0 {
			w.WriteHeader(stdhttp.StatusBadRequest)
			return nil
		}
		records, err := fileUc.FindByIDs(r.Context(), []int64{fileID})
		if err != nil || len(records) == 0 {
			w.WriteHeader(stdhttp.StatusNotFound)
			return nil
		}
		rec := records[0]
		// 归属校验：文件必须属于当前用户
		if rec.UploaderID != nil && *rec.UploaderID != uint64(userID) {
			w.WriteHeader(stdhttp.StatusForbidden)
			return nil
		}

		// 使用带超时的 context 发起代理请求（防止慢速上游长期占用连接）
		proxyCtx, proxyCancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer proxyCancel()
		req, err := stdhttp.NewRequestWithContext(proxyCtx, stdhttp.MethodGet, rec.FileUrl, nil)
		if err != nil {
			w.WriteHeader(stdhttp.StatusBadGateway)
			return nil
		}
		resp, err := stdhttp.DefaultClient.Do(req)
		if err != nil {
			w.WriteHeader(stdhttp.StatusBadGateway)
			return nil
		}
		defer resp.Body.Close()

		name := sanitizeFilename(r.URL.Query().Get("name"), "download.mp4")
		ct := resp.Header.Get("Content-Type")
		if ct == "" {
			ct = "video/mp4"
		}
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
		if resp.ContentLength > 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(resp.ContentLength, 10))
		}
		// 限制响应体最大 500 MB，防止超大文件耗尽内存/磁盘
		io.Copy(w, io.LimitReader(resp.Body, 500*1024*1024)) //nolint:errcheck
		return nil
	})

	// 生成预签名下载 URL（OSS 直链含 Content-Disposition，文件走用户带宽）
	// 优先用 file_id 查库；缺失时从 url 参数提取 object key 直接生成预签名 URL
	auth.GET("/file/download-url", func(ctx http.Context) error {
		r := ctx.Request()
		w := ctx.Response()
		userID, _ := pkg.UserIDFromContext(r.Context())

		name := sanitizeFilename(r.URL.Query().Get("name"), "download.mp4")

		var downloadURL string
		fileIDStr := r.URL.Query().Get("file_id")
		fileID, ferr := strconv.ParseInt(fileIDStr, 10, 64)
		if ferr == nil && fileID > 0 {
			downloadURL, _ = fileUc.PresignedDownloadURL(r.Context(), fileID, name, userID)
		}

		if downloadURL == "" {
			rawURL := r.URL.Query().Get("url")
			parsed, perr := neturl.Parse(rawURL)
			if perr != nil || parsed.Path == "" || parsed.Path == "/" {
				w.WriteHeader(stdhttp.StatusBadRequest)
				return nil
			}
			objectKey := strings.TrimPrefix(parsed.Path, "/")
			downloadURL, _ = fileUc.PresignedDownloadURLByObjectKey(r.Context(), objectKey, name)
		}

		if downloadURL == "" {
			w.WriteHeader(stdhttp.StatusNotFound)
			return nil
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"url":%q}`, downloadURL)
		return nil
	})

	// 启动视频生成状态轮询 worker（分镜视频 + 聊天视频统一轮询）
	go videoUc.StartPollWorker(10*time.Second, taskUc.PollChatVideoTasks)

	return srv
}

// sanitizeFilename 去除 filename 中的双引号和 CRLF，防止 Content-Disposition 头注入。
// 若结果为空则返回 defaultName。
func sanitizeFilename(name, defaultName string) string {
	name = strings.NewReplacer(`"`, "", "\r", "", "\n", "", "\t", "").Replace(name)
	if strings.TrimSpace(name) == "" {
		return defaultName
	}
	return name
}

// 设置全局trace
func initTracer(tc *conf.Trace) error {
	opts := []otlptracehttp.Option{
		otlptracehttp.WithEndpoint(tc.Endpoint),
	}
	if tc.Insecure {
		opts = append(opts, otlptracehttp.WithInsecure())
	}
	exporter, err := otlptracehttp.New(context.Background(), opts...)
	if err != nil {
		return err
	}

	sampleRate := tc.SampleRate
	if sampleRate <= 0 {
		sampleRate = 1.0
	}
	serviceName := tc.ServiceName
	if serviceName == "" {
		serviceName = "ai-apply-portal"
	}

	tp := tracesdk.NewTracerProvider(
		tracesdk.WithSampler(tracesdk.ParentBased(tracesdk.TraceIDRatioBased(sampleRate))),
		tracesdk.WithBatcher(exporter),
		tracesdk.WithResource(resource.NewSchemaless(
			semconv.ServiceNameKey.String(serviceName),
		)),
	)
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	return nil
}
