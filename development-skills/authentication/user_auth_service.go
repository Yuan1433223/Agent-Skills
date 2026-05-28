package service

import (
	"context"
	cryptoRand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	mathrand "math/rand"
	"net"
	"net/url"
	"strings"
	"time"

	v1 "github.com/go-kratos/kratos-layout/api/user/v1"
	"github.com/go-kratos/kratos-layout/internal/biz"
	"github.com/go-kratos/kratos-layout/internal/conf"
	"github.com/go-kratos/kratos-layout/internal/pkg"
	"github.com/go-kratos/kratos-layout/internal/third_party/datacenter"
	"github.com/golang-jwt/jwt/v5"

	kratosErrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/go-kratos/kratos/v2/transport"
	kratosHttp "github.com/go-kratos/kratos/v2/transport/http"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

type UserAuthService struct {
	v1.UnimplementedUserAuthServer

	uc                *biz.UserAuthUsecase
	userUC            *biz.UserUsecase
	authRepo          biz.UserAuthRepo
	smsSender         *pkg.SmsSender
	emailSender       *pkg.SendCloudClient
	wechat            *pkg.WeChatClient
	datacenter        datacenter.SDK
	callbackURL       string
	dcCallbackBaseURL string
	logoutRedirectURL string
	loginFromURL      string
	log               *log.Helper
}

// datacenterOAuthState 数据中心 OAuth state 关联的用户信息，JSON 序列化后存入 Redis。
type datacenterOAuthState struct {
	ExternalID string `json:"external_id"` // 数据中心用户 ID
	Name       string `json:"name"`        // 数据中心用户名
	Email      string `json:"email"`       // 邮箱
	Mobile     string `json:"mobile"`      // 手机号
}

func NewUserAuthService(uc *biz.UserAuthUsecase, userUC *biz.UserUsecase, authRepo biz.UserAuthRepo, smsSender *pkg.SmsSender, emailSender *pkg.SendCloudClient, wechat *pkg.WeChatClient, dc datacenter.SDK, c *conf.Data, logger log.Logger) *UserAuthService {
	var callbackURL, dcCallbackBaseURL, logoutRedirectURL, loginFromURL string
	if c.Wechat != nil {
		callbackURL = c.Wechat.CallbackUrl
	}
	if c.Datacenter != nil {
		dcCallbackBaseURL = c.Datacenter.CallbackBaseUrl
		logoutRedirectURL = c.Datacenter.LogoutRedirectUrl
		loginFromURL = c.Datacenter.LoginFromUrl
	}
	return &UserAuthService{
		uc:                uc,
		userUC:            userUC,
		authRepo:          authRepo,
		smsSender:         smsSender,
		emailSender:       emailSender,
		wechat:            wechat,
		datacenter:        dc,
		callbackURL:       callbackURL,
		dcCallbackBaseURL: dcCallbackBaseURL,
		logoutRedirectURL: logoutRedirectURL,
		loginFromURL:      loginFromURL,
		log:               log.NewHelper(logger),
	}
}

// generateTokenPair 生成 access_token + refresh_token 令牌对
func (s *UserAuthService) generateTokenPair(ctx context.Context, userID int64) (*v1.LoginReply, error) {
	accessToken, expiresAt, err := pkg.GenerateAccessToken(userID)
	if err != nil {
		return nil, err
	}
	refreshToken := pkg.GenerateRefreshToken()
	if err := s.authRepo.CreateRefreshToken(ctx, userID, refreshToken, time.Now().Add(pkg.RefreshTokenExpiry)); err != nil {
		return nil, err
	}
	return &v1.LoginReply{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		ExpiresAt:    expiresAt,
	}, nil
}

func (s *UserAuthService) SendSmsCode(ctx context.Context, req *v1.SendSmsCodeRequest) (*v1.SendCodeReply, error) {
	code := generateCode()

	// 调用阿里云短信服务发送
	var sendErr error
	if s.smsSender != nil {
		sendErr = s.smsSender.Send(ctx, req.Phone, code)
	} else {
		s.log.Warnf("SendSmsCode: smsSender not configured")
	}

	// 记录发送结果
	status := int8(1)
	errMsg := ""
	if sendErr != nil {
		status = 2
		errMsg = sendErr.Error()
		s.log.Errorf("SendSmsCode send failed: phone=%s err=%v", req.Phone, sendErr)
	}
	if err := s.authRepo.SaveSmsRecord(ctx, 1, req.Phone, code, status, errMsg); err != nil {
		s.log.Warnf("SendSmsCode save record failed: %v", err)
	}

	if sendErr != nil {
		return nil, kratosErrors.InternalServer("SMS_ERROR", "短信发送失败，请稍后重试")
	}

	// 存储验证码到 Redis（5分钟有效）
	if err := s.authRepo.StoreVerifyCode(ctx, req.Phone, code); err != nil {
		s.log.Errorf("SendSmsCode store failed: %v", err)
		return nil, kratosErrors.InternalServer("SMS_ERROR", "发送失败，请稍后重试")
	}

	s.log.Infof("SendSmsCode: phone=%s code=%s", req.Phone, code)
	return &v1.SendCodeReply{}, nil
}

func (s *UserAuthService) SendEmailCode(ctx context.Context, req *v1.SendEmailCodeRequest) (*v1.SendCodeReply, error) {
	code := generateCode()

	// 调用 SendCloud 邮件服务发送
	var sendErr error
	if s.emailSender != nil {
		sendErr = s.emailSender.SendVerifyCode(ctx, req.Email, code)
	} else {
		s.log.Warnf("SendEmailCode: emailSender not configured")
	}

	// 记录发送结果
	status := int8(1)
	errMsg := ""
	if sendErr != nil {
		status = 2
		errMsg = sendErr.Error()
		s.log.Errorf("SendEmailCode send failed: email=%s err=%v", req.Email, sendErr)
	}
	if err := s.authRepo.SaveSmsRecord(ctx, 2, req.Email, code, status, errMsg); err != nil {
		s.log.Warnf("SendEmailCode save record failed: %v", err)
	}

	if sendErr != nil {
		return nil, kratosErrors.InternalServer("EMAIL_ERROR", "邮件发送失败，请稍后重试")
	}

	// 存储验证码到 Redis（5分钟有效）
	if err := s.authRepo.StoreVerifyCode(ctx, req.Email, code); err != nil {
		s.log.Errorf("SendEmailCode store failed: %v", err)
		return nil, kratosErrors.InternalServer("EMAIL_ERROR", "发送失败，请稍后重试")
	}

	s.log.Infof("SendEmailCode: email=%s code=%s", req.Email, code)
	return &v1.SendCodeReply{}, nil
}

func generateCode() string {
	r := mathrand.New(mathrand.NewSource(time.Now().UnixNano()))
	return fmt.Sprintf("%06d", r.Intn(1000000))
}

func (s *UserAuthService) LoginByPhone(ctx context.Context, req *v1.LoginByPhoneRequest) (*v1.LoginReply, error) {
	if err := s.authRepo.CheckLoginRate(ctx, req.Phone); err != nil {
		return nil, err
	}
	if !s.authRepo.VerifyCode(ctx, req.Phone, req.Code) {
		return nil, kratosErrors.Unauthorized("AUTH_FAILED", "验证码错误或已过期")
	}

	user, err := s.uc.FindByPhone(ctx, req.Phone)
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		suffix := req.Phone
		if len(suffix) > 4 {
			suffix = suffix[len(suffix)-4:]
		}
		user, err = s.uc.CreateUser(ctx, &biz.User{
			Phone:    req.Phone,
			Nickname: "用户" + suffix,
		})
		if err != nil {
			return nil, err
		}
	}

	if user.Status == 2 {
		return nil, kratosErrors.Forbidden("ACCOUNT_DISABLED", "账号已被禁用，请联系客服")
	}
	s.authRepo.ResetLoginRate(ctx, req.Phone)
	return s.generateTokenPair(ctx, user.ID)
}

func (s *UserAuthService) LoginByEmail(ctx context.Context, req *v1.LoginByEmailRequest) (*v1.LoginReply, error) {
	if err := s.authRepo.CheckLoginRate(ctx, req.Email); err != nil {
		return nil, err
	}
	if !s.authRepo.VerifyCode(ctx, req.Email, req.Code) {
		return nil, kratosErrors.Unauthorized("AUTH_FAILED", "验证码错误或已过期")
	}

	user, err := s.uc.FindByEmail(ctx, req.Email)
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		user, err = s.uc.CreateUser(ctx, &biz.User{
			Email:    req.Email,
			Nickname: req.Email,
		})
		if err != nil {
			return nil, err
		}
	}

	if user.Status == 2 {
		return nil, kratosErrors.Forbidden("ACCOUNT_DISABLED", "账号已被禁用，请联系客服")
	}
	s.authRepo.ResetLoginRate(ctx, req.Email)
	return s.generateTokenPair(ctx, user.ID)
}

func (s *UserAuthService) LoginByPassword(ctx context.Context, req *v1.LoginByPasswordRequest) (*v1.LoginReply, error) {
	if err := s.authRepo.CheckLoginRate(ctx, req.Account); err != nil {
		return nil, err
	}
	user, err := s.uc.FindByPhone(ctx, req.Account)
	if err != nil {
		if !errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, err
		}
		user, err = s.uc.FindByEmail(ctx, req.Account)
		if err != nil {
			return nil, kratosErrors.Unauthorized("AUTH_FAILED", "账号或密码错误")
		}
	}

	if user.Password == "" {
		return nil, kratosErrors.Unauthorized("AUTH_FAILED", "账号或密码错误")
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(req.Password)); err != nil {
		return nil, kratosErrors.Unauthorized("AUTH_FAILED", "账号或密码错误")
	}
	if user.Status == 2 {
		return nil, kratosErrors.Forbidden("ACCOUNT_DISABLED", "账号已被禁用，请联系客服")
	}
	s.authRepo.ResetLoginRate(ctx, req.Account)
	return s.generateTokenPair(ctx, user.ID)
}

func (s *UserAuthService) RefreshToken(ctx context.Context, req *v1.RefreshTokenRequest) (*v1.LoginReply, error) {
	rt, err := s.authRepo.FindRefreshToken(ctx, req.RefreshToken)
	if err != nil {
		return nil, kratosErrors.Unauthorized("TOKEN_EXPIRED", "登录已过期，请重新登录")
	}
	if rt.ExpiresAt.Before(time.Now()) {
		_ = s.authRepo.RevokeRefreshToken(ctx, req.RefreshToken)
		return nil, kratosErrors.Unauthorized("TOKEN_EXPIRED", "登录已过期，请重新登录")
	}
	_ = s.authRepo.RevokeRefreshToken(ctx, req.RefreshToken)
	// 禁用账号不允许续签 token
	if s.userUC != nil {
		if u, err := s.userUC.FindByID(ctx, rt.UserID); err == nil && u != nil && u.Status == 2 {
			return nil, kratosErrors.Forbidden("ACCOUNT_DISABLED", "账号已被禁用，请联系客服")
		}
	}
	return s.generateTokenPair(ctx, rt.UserID)
}

func (s *UserAuthService) GetTimestamp(_ context.Context, _ *v1.GetTimestampRequest) (*v1.GetTimestampReply, error) {
	return &v1.GetTimestampReply{Timestamp: time.Now().Unix()}, nil
}

func (s *UserAuthService) Logout(ctx context.Context, _ *v1.LogoutRequest) (*v1.LogoutReply, error) {
	if tr, ok := transport.FromServerContext(ctx); ok {
		authHeader := tr.RequestHeader().Get("Authorization")
		if strings.HasPrefix(authHeader, "Bearer ") {
			tokenStr := strings.TrimPrefix(authHeader, "Bearer ")
			claims := &pkg.Claims{}
			if _, err := jwt.ParseWithClaims(tokenStr, claims, func(t *jwt.Token) (interface{}, error) {
				return pkg.JwtSecret, nil
			}); err == nil && claims.ExpiresAt != nil {
				if err := s.authRepo.AddBlacklistToken(ctx, tokenStr, claims.ExpiresAt.Time); err != nil {
					s.log.Warnf("failed to add token to blacklist: %v", err)
				}
			}
		}
	}
	userID, ok := pkg.UserIDFromContext(ctx)
	if ok {
		_ = s.authRepo.RevokeUserRefreshTokens(ctx, userID)
	}
	redirectURL := s.logoutRedirectURL
	if redirectURL != "" && s.loginFromURL != "" {
		separator := "?"
		if strings.Contains(redirectURL, "?") {
			separator = "&"
		}
		redirectURL = fmt.Sprintf("%s%slogin_from=%s", redirectURL, separator, url.QueryEscape(s.loginFromURL))
	}
	return &v1.LogoutReply{RedirectUrl: redirectURL}, nil
}

func (s *UserAuthService) GetWeChatQRCode(ctx context.Context, _ *v1.GetWeChatQRCodeRequest) (*v1.GetWeChatQRCodeReply, error) {
	if s.wechat == nil {
		return nil, kratosErrors.InternalServer("WECHAT_NOT_CONFIGURED", "微信功能未配置")
	}
	loginKey := "wx_login_id_" + time.Now().Format("20060102150405") + generateCode()
	if err := s.authRepo.CreateWxLogin(ctx, loginKey); err != nil {
		s.log.Errorf("GetWeChatQRCode create redis key failed: %v", err)
		return nil, kratosErrors.InternalServer("REDIS_ERROR", "服务异常，请稍后重试")
	}
	qrcode, err := s.wechat.RequestQRCode(loginKey, s.callbackURL)
	if err != nil {
		s.log.Errorf("GetWeChatQRCode request qrcode failed: %v", err)
		return nil, kratosErrors.InternalServer("WECHAT_ERROR", "获取二维码失败，请稍后重试")
	}
	return &v1.GetWeChatQRCodeReply{LoginKey: loginKey, Qrcode: qrcode}, nil
}

func (s *UserAuthService) LoginByWeChat(ctx context.Context, req *v1.LoginByWeChatRequest) (*v1.LoginByWeChatReply, error) {
	openid, err := s.authRepo.GetWxLoginOpenID(ctx, req.LoginKey)
	if err != nil {
		return nil, kratosErrors.InternalServer("REDIS_ERROR", "服务异常，请稍后重试")
	}
	if openid == "" {
		return &v1.LoginByWeChatReply{Status: "waiting"}, nil
	}
	user, err := s.uc.FindOrCreateByWeChat(ctx, openid, "", "", "", "")
	if err != nil {
		s.log.Errorf("LoginByWeChat FindOrCreateByWeChat failed: %v", err)
		return nil, kratosErrors.InternalServer("INTERNAL_ERROR", "登录失败，请稍后重试")
	}
	s.authRepo.DeleteWxLogin(ctx, req.LoginKey)
	if user.Status == 2 {
		return nil, kratosErrors.Forbidden("ACCOUNT_DISABLED", "账号已被禁用，请联系客服")
	}
	reply, err := s.generateTokenPair(ctx, user.ID)
	if err != nil {
		return nil, err
	}
	return &v1.LoginByWeChatReply{
		Status:       "success",
		AccessToken:  reply.AccessToken,
		RefreshToken: reply.RefreshToken,
		ExpiresAt:    reply.ExpiresAt,
	}, nil
}

func (s *UserAuthService) WeChatCallback(ctx context.Context, req *v1.WeChatCallbackRequest) (*v1.WeChatCallbackReply, error) {
	if err := s.authRepo.SetWxLoginOpenID(ctx, req.WxLoginKey, req.Openid); err != nil {
		s.log.Errorf("WeChatCallback set openid failed: key=%s err=%v", req.WxLoginKey, err)
		return nil, kratosErrors.InternalServer("REDIS_ERROR", "服务异常")
	}
	s.log.Infof("WeChatCallback: key=%s openid=%s", req.WxLoginKey, req.Openid)
	return &v1.WeChatCallbackReply{}, nil
}

// GenerateDatacenterOAuthCode 由数据中心后台调用（需 Bearer 鉴权 + IP 白名单，在 DatacenterAuthMiddleware 中校验）。
// 流程：用 username/password 调数据中心登录接口 → 生成随机 state → 存入 Redis（TTL=60s）→ 返回前端 callback URL。
func (s *UserAuthService) GenerateDatacenterOAuthCode(ctx context.Context, req *v1.GenerateDatacenterOAuthCodeRequest) (*v1.GenerateDatacenterOAuthCodeReply, error) {
	if s.datacenter == nil {
		return nil, kratosErrors.InternalServer("DATACENTER_NOT_CONFIGURED", "数据中心登录未配置")
	}
	callbackBase := strings.TrimRight(s.dcCallbackBaseURL, "/")
	if callbackBase == "" {
		return nil, kratosErrors.InternalServer("DATACENTER_NOT_CONFIGURED", "数据中心回调地址未配置")
	}
	kuaiUser, err := s.datacenter.UserLogin(req.Username, req.Password)
	if err != nil {
		s.log.Errorf("GenerateDatacenterOAuthCode user login failed: %v", err)
		return nil, kratosErrors.Unauthorized("AUTH_FAILED", "数据中心账号或密码错误")
	}
	externalID := strings.TrimSpace(fmt.Sprint(kuaiUser.ID))
	if externalID == "" {
		return nil, kratosErrors.InternalServer("DATACENTER_ERROR", "数据中心用户信息异常")
	}
	state := randomToken(12)
	code := randomToken(32)
	payload, err := json.Marshal(datacenterOAuthState{
		ExternalID: externalID,
		Name:       kuaiUser.Name,
		Email:      kuaiUser.Email,
		Mobile:     kuaiUser.Mobile,
	})
	if err != nil {
		return nil, kratosErrors.InternalServer("INTERNAL_ERROR", "登录失败，请稍后重试")
	}
	if err := s.authRepo.StoreDatacenterOAuthState(ctx, state, string(payload)); err != nil {
		s.log.Errorf("GenerateDatacenterOAuthCode store state failed: %v", err)
		return nil, kratosErrors.InternalServer("REDIS_ERROR", "服务异常，请稍后重试")
	}
	return &v1.GenerateDatacenterOAuthCodeReply{
		Callback: fmt.Sprintf("%s/#/oauth/datacenter?code=%s&state=%s", callbackBase, code, state),
	}, nil
}

func (s *UserAuthService) LoginByDatacenterOAuth(ctx context.Context, req *v1.LoginByDatacenterOAuthRequest) (*v1.LoginReply, error) {
	payload, err := s.authRepo.GetDatacenterOAuthState(ctx, req.State)
	if err != nil {
		s.log.Errorf("LoginByDatacenterOAuth get state failed: %v", err)
		return nil, kratosErrors.InternalServer("REDIS_ERROR", "服务异常，请稍后重试")
	}
	if payload == "" {
		return nil, kratosErrors.Unauthorized("TOKEN_EXPIRED", "登录已过期，请重新发起")
	}
	defer s.authRepo.DeleteDatacenterOAuthState(ctx, req.State)

	var state datacenterOAuthState
	if err := json.Unmarshal([]byte(payload), &state); err != nil {
		s.log.Errorf("LoginByDatacenterOAuth unmarshal state failed: %v", err)
		return nil, kratosErrors.InternalServer("INTERNAL_ERROR", "登录失败，请稍后重试")
	}
	if state.ExternalID == "" {
		return nil, kratosErrors.InternalServer("DATACENTER_ERROR", "数据中心用户信息异常")
	}
	user, err := s.uc.FindOrCreateByDatacenter(ctx, state.ExternalID, state.Name, state.Email, state.Mobile)
	if err != nil {
		s.log.Errorf("LoginByDatacenterOAuth find or create user failed: %v", err)
		return nil, kratosErrors.InternalServer("INTERNAL_ERROR", "登录失败，请稍后重试")
	}
	if s.userUC != nil {
		if err := s.userUC.UpdateLoginMeta(ctx, user.ID, time.Now(), getRequestIP(ctx)); err != nil {
			s.log.Warnf("LoginByDatacenterOAuth update login meta failed: %v", err)
		}
	}
	if user.Status == 2 {
		return nil, kratosErrors.Forbidden("ACCOUNT_DISABLED", "账号已被禁用，请联系客服")
	}
	return s.generateTokenPair(ctx, user.ID)
}

func randomToken(size int) string {
	if size <= 0 {
		return ""
	}
	buf := make([]byte, size)
	if _, err := cryptoRand.Read(buf); err != nil {
		return generateCode()
	}
	return hex.EncodeToString(buf)[:size]
}

func getRequestIP(ctx context.Context) string {
	tr, ok := transport.FromServerContext(ctx)
	if !ok {
		return "unknown"
	}
	if ip := strings.TrimSpace(tr.RequestHeader().Get("X-Real-IP")); ip != "" {
		return ip
	}
	if forwarded := strings.TrimSpace(tr.RequestHeader().Get("X-Forwarded-For")); forwarded != "" {
		return strings.TrimSpace(strings.Split(forwarded, ",")[0])
	}
	if ht, ok := tr.(*kratosHttp.Transport); ok {
		if req := ht.Request(); req != nil && req.RemoteAddr != "" {
			ip, _, err := net.SplitHostPort(req.RemoteAddr)
			if err == nil && ip != "" {
				return ip
			}
			return req.RemoteAddr
		}
	}
	return "unknown"
}
