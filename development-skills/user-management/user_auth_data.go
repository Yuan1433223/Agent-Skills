package data

import (
	"context"
	"fmt"
	"time"

	"github.com/go-kratos/kratos-layout/internal/biz"
	"github.com/go-kratos/kratos-layout/internal/data/models"
	"github.com/go-kratos/kratos-layout/internal/pkg"
	kratosErrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/log"
	"gorm.io/gorm"
)

const (
	verifyCodeTTL           = 5 * time.Minute
	wechatLoginTTL          = 300 * time.Second
	datacenterOAuthStateTTL = 60 * time.Second // 数据中心 OAuth state 有效期，超过后 state 失效
	sendCodeRateTTL         = 60 * time.Second
	ipRateTTL               = 60 * time.Second
	ipRateLimit             = 5
	loginRateTTL            = 60 * time.Second
	loginRateLimit          = 5
)

// UserOAuthRecord 第三方 OAuth 绑定记录，每个用户可绑定多个第三方账号。
// Provider 和 OpenID 组合唯一，用于通过第三方 ID 查找本地用户。
type UserOAuthRecord struct {
	ID          int64  `gorm:"type:bigint unsigned;primaryKey;autoIncrement"`
	UserID      int64  `gorm:"type:bigint unsigned;not null;index"`
	Provider    int8   `gorm:"type:tinyint;not null;comment:1=微信 2=数据中心"`
	OpenID      string `gorm:"column:openid;type:varchar(128);not null;uniqueIndex:idx_provider_openid"` // 第三方平台用户唯一标识
	UnionID     string `gorm:"column:unionid;type:varchar(128)"`
	AccessToken string `gorm:"type:varchar(255)"`
	Nickname    string `gorm:"type:varchar(100)"`
	Avatar      string `gorm:"type:varchar(255)"`
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeletedAt   gorm.DeletedAt `gorm:"index"`
}

func (UserOAuthRecord) TableName() string { return "user_oauth" }

// UserRefreshTokenRecord 刷新令牌存储模型
type UserRefreshTokenRecord struct {
	ID        int64     `gorm:"type:bigint unsigned;primaryKey;autoIncrement"`
	UserID    int64     `gorm:"type:bigint unsigned;not null;index"`
	Token     string    `gorm:"type:varchar(128);not null;uniqueIndex"`
	ExpiresAt time.Time `gorm:"not null"`
	CreatedAt time.Time
	DeletedAt gorm.DeletedAt `gorm:"index"`
}

func (UserRefreshTokenRecord) TableName() string { return "user_refresh_tokens" }

type userAuthRepo struct {
	data  *Data
	store *pkg.RedisStore
	log   *log.Helper
}

func NewUserAuthRepo(data *Data, store *pkg.RedisStore, logger log.Logger) biz.UserAuthRepo {
	return &userAuthRepo{data: data, store: store, log: log.NewHelper(logger)}
}

// --- OAuth 数据库方法 ---

func (r *userAuthRepo) FindByProviderAndOpenID(ctx context.Context, provider int8, openid string) (*biz.UserOAuth, error) {
	var m UserOAuthRecord
	if err := r.data.db.WithContext(ctx).Where("provider = ? AND openid = ?", provider, openid).First(&m).Error; err != nil {
		return nil, err
	}
	return toBizUserOAuth(&m), nil
}

func (r *userAuthRepo) FindByUserAndProvider(ctx context.Context, userID int64, provider int8) (*biz.UserOAuth, error) {
	var m UserOAuthRecord
	if err := r.data.db.WithContext(ctx).Where("user_id = ? AND provider = ?", userID, provider).First(&m).Error; err != nil {
		return nil, err
	}
	return toBizUserOAuth(&m), nil
}

func (r *userAuthRepo) Upsert(ctx context.Context, oauth *biz.UserOAuth) error {
	var existing UserOAuthRecord
	err := r.data.db.WithContext(ctx).Where("user_id = ? AND provider = ?", oauth.UserID, oauth.Provider).First(&existing).Error
	if err != nil && err != gorm.ErrRecordNotFound {
		return err
	}
	if err == gorm.ErrRecordNotFound {
		m := &UserOAuthRecord{
			UserID:      oauth.UserID,
			Provider:    oauth.Provider,
			OpenID:      oauth.OpenID,
			UnionID:     oauth.UnionID,
			AccessToken: oauth.AccessToken,
			Nickname:    oauth.Nickname,
			Avatar:      oauth.Avatar,
		}
		return r.data.db.WithContext(ctx).Create(m).Error
	}
	return r.data.db.WithContext(ctx).Model(&existing).Updates(map[string]interface{}{
		"openid":       oauth.OpenID,
		"unionid":      oauth.UnionID,
		"access_token": oauth.AccessToken,
		"nickname":     oauth.Nickname,
		"avatar":       oauth.Avatar,
	}).Error
}

func toBizUserOAuth(m *UserOAuthRecord) *biz.UserOAuth {
	return &biz.UserOAuth{
		ID:          m.ID,
		UserID:      m.UserID,
		Provider:    m.Provider,
		OpenID:      m.OpenID,
		UnionID:     m.UnionID,
		AccessToken: m.AccessToken,
		Nickname:    m.Nickname,
		Avatar:      m.Avatar,
	}
}

// --- Token 黑名单 ---

func (r *userAuthRepo) AddBlacklistToken(ctx context.Context, tokenStr string, expiry time.Time) error {
	ttl := time.Until(expiry)
	if ttl <= 0 {
		return nil
	}
	return r.store.Set(ctx, fmt.Sprintf("token:blacklist:%s", tokenStr), "1", ttl)
}

func (r *userAuthRepo) IsTokenBlacklisted(ctx context.Context, tokenStr string) bool {
	exists, _ := r.store.Exists(ctx, fmt.Sprintf("token:blacklist:%s", tokenStr))
	return exists
}

// --- 验证码 ---

func (r *userAuthRepo) StoreVerifyCode(ctx context.Context, target, code string) error {
	return r.store.Set(ctx, fmt.Sprintf("verify:code:%s", target), code, verifyCodeTTL)
}

func (r *userAuthRepo) VerifyCode(ctx context.Context, target, code string) bool {
	if !r.store.Available() {
		return false
	}
	key := fmt.Sprintf("verify:code:%s", target)
	val, err := r.store.Get(ctx, key)
	if err != nil {
		return false
	}
	if val != code {
		return false
	}
	r.store.Del(ctx, key)
	return true
}

// --- Refresh Token ---

func (r *userAuthRepo) CreateRefreshToken(ctx context.Context, userID int64, token string, expiresAt time.Time) error {
	record := &UserRefreshTokenRecord{
		UserID:    userID,
		Token:     token,
		ExpiresAt: expiresAt,
	}
	return r.data.db.WithContext(ctx).Create(record).Error
}

func (r *userAuthRepo) FindRefreshToken(ctx context.Context, token string) (*biz.RefreshToken, error) {
	var m UserRefreshTokenRecord
	if err := r.data.db.WithContext(ctx).Where("token = ?", token).First(&m).Error; err != nil {
		return nil, err
	}
	return &biz.RefreshToken{
		ID:        m.ID,
		UserID:    m.UserID,
		Token:     m.Token,
		ExpiresAt: m.ExpiresAt,
	}, nil
}

func (r *userAuthRepo) RevokeRefreshToken(ctx context.Context, token string) error {
	return r.data.db.WithContext(ctx).Where("token = ?", token).Delete(&UserRefreshTokenRecord{}).Error
}

func (r *userAuthRepo) RevokeUserRefreshTokens(ctx context.Context, userID int64) error {
	return r.data.db.WithContext(ctx).Where("user_id = ?", userID).Delete(&UserRefreshTokenRecord{}).Error
}

// --- 微信登录 ---

func (r *userAuthRepo) CreateWxLogin(ctx context.Context, loginKey string) error {
	return r.store.Set(ctx, loginKey, "0", wechatLoginTTL)
}

func (r *userAuthRepo) SetWxLoginOpenID(ctx context.Context, loginKey, openid string) error {
	return r.store.Set(ctx, loginKey, openid, wechatLoginTTL)
}

func (r *userAuthRepo) GetWxLoginOpenID(ctx context.Context, loginKey string) (string, error) {
	if !r.store.Available() {
		return "", nil
	}
	val, err := r.store.Get(ctx, loginKey)
	if err != nil {
		return "", nil
	}
	if val == "0" {
		return "", nil
	}
	return val, nil
}

func (r *userAuthRepo) DeleteWxLogin(ctx context.Context, loginKey string) {
	r.store.Del(ctx, loginKey)
}

// --- 数据中心 OAuth state ---

// StoreDatacenterOAuthState 将数据中心 OAuth state 和关联的用户信息 payload 存入 Redis（TTL=60s）。
func (r *userAuthRepo) StoreDatacenterOAuthState(ctx context.Context, state, payload string) error {
	return r.store.Set(ctx, datacenterOAuthStateKey(state), payload, datacenterOAuthStateTTL)
}

// GetDatacenterOAuthState 从 Redis 读取 state 对应的用户信息 payload。
// state 不存在或已过期时返回空字符串。
func (r *userAuthRepo) GetDatacenterOAuthState(ctx context.Context, state string) (string, error) {
	if !r.store.Available() {
		return "", nil
	}
	val, err := r.store.Get(ctx, datacenterOAuthStateKey(state))
	if err != nil {
		return "", nil
	}
	return val, nil
}

// DeleteDatacenterOAuthState 删除已使用的 state，防止重放。
func (r *userAuthRepo) DeleteDatacenterOAuthState(ctx context.Context, state string) {
	r.store.Del(ctx, datacenterOAuthStateKey(state))
}

func datacenterOAuthStateKey(state string) string {
	return fmt.Sprintf("datacenter_oauth_state:%s", state)
}

// --- 防刷限流 ---

// --- 短信记录 ---

func (r *userAuthRepo) SaveSmsRecord(ctx context.Context, smsType int8, target, code string, status int8, errMsg string) error {
	record := &models.SmsRecord{
		Type:         smsType,
		Target:       target,
		Code:         code,
		Status:       status,
		ErrorMessage: errMsg,
	}
	return r.data.DB(ctx).Create(record).Error
}

// --- 防刷限流 ---

func (r *userAuthRepo) CheckSendCodeRate(ctx context.Context, target string) error {
	if !r.store.Available() {
		return kratosErrors.InternalServer("SERVICE_UNAVAILABLE", "服务暂时不可用，请稍后重试")
	}
	key := fmt.Sprintf("rate:code:%s", target)
	ok, err := r.store.SetNX(ctx, key, "1", sendCodeRateTTL)
	if err != nil {
		return err
	}
	if !ok {
		return kratosErrors.New(429, "TOO_MANY_REQUESTS", "操作过于频繁，请稍后再试")
	}
	return nil
}

func (r *userAuthRepo) CheckIPRate(ctx context.Context, ip string) error {
	if !r.store.Available() {
		return kratosErrors.InternalServer("SERVICE_UNAVAILABLE", "服务暂时不可用，请稍后重试")
	}
	key := fmt.Sprintf("rate:ip:%s", ip)
	count, err := r.store.Incr(ctx, key)
	if err != nil {
		return err
	}
	if count == 1 {
		r.store.Expire(ctx, key, ipRateTTL)
	}
	if count > int64(ipRateLimit) {
		return kratosErrors.New(429, "TOO_MANY_REQUESTS", "请求过于频繁，请稍后再试")
	}
	return nil
}

func (r *userAuthRepo) CheckLoginRate(ctx context.Context, account string) error {
	if !r.store.Available() {
		return kratosErrors.InternalServer("SERVICE_UNAVAILABLE", "服务暂时不可用，请稍后重试")
	}
	key := fmt.Sprintf("rate:login:%s", account)
	count, err := r.store.Incr(ctx, key)
	if err != nil {
		return err
	}
	if count == 1 {
		r.store.Expire(ctx, key, loginRateTTL)
	}
	if count > int64(loginRateLimit) {
		return kratosErrors.New(429, "TOO_MANY_REQUESTS", "登录尝试过于频繁，请稍后再试")
	}
	return nil
}

func (r *userAuthRepo) ResetLoginRate(ctx context.Context, account string) {
	r.store.Del(ctx, fmt.Sprintf("rate:login:%s", account))
}
