package biz

import (
	"context"
	"fmt"
	"time"

	kratosErrors "github.com/go-kratos/kratos/v2/errors"
	"github.com/go-kratos/kratos/v2/log"
	"github.com/shopspring/decimal"
)

// OAuth 第三方登录 Provider 常量，对应 user_oauth 表的 provider 字段。
const (
	OAuthProviderWeChat     int8 = 1 // 微信
	OAuthProviderDatacenter int8 = 2 // 数据中心（快快）
)

type User struct {
	ID                  int64
	Phone               string
	Email               string
	Password            string
	Nickname            string
	AvatarFileID        *int64
	Avatar              string
	Balance             decimal.Decimal
	WithdrawableBalance decimal.Decimal
	ModelCallCount      uint32
	TotalSpent          decimal.Decimal
	Status              int8
	UserType            int8
	CreatedAt           time.Time
	UpdatedAt           time.Time
	LastLoginAt         *time.Time
	LastLoginIP         string
	APIKey              string
}

type UserRepo interface {
	FindByPhone(ctx context.Context, phone string) (*User, error)
	FindByEmail(ctx context.Context, email string) (*User, error)
	FindByID(ctx context.Context, id int64) (*User, error)
	Create(ctx context.Context, user *User) (*User, error)
	UpdatePassword(ctx context.Context, id int64, hashedPassword string) error
	UpdateProfile(ctx context.Context, id int64, nickname string, avatarFileID *int64) error
	UpdatePhone(ctx context.Context, id int64, phone string) error
	UpdateEmail(ctx context.Context, id int64, email string) error
	UpdateLoginMeta(ctx context.Context, id int64, loginAt time.Time, loginIP string) error
	FindByIDForUpdate(ctx context.Context, id int64) (*User, error)
	AddBalance(ctx context.Context, id int64, delta decimal.Decimal) error
	// DeductBalanceOnly 仅扣减余额（用于预扣款），不更新 total_spent/model_call_count
	DeductBalanceOnly(ctx context.Context, id int64, cost decimal.Decimal) error
	// DeductBalanceAndStats 扣减余额并同步更新统计（用于直接扣款）
	DeductBalanceAndStats(ctx context.Context, id int64, cost decimal.Decimal, callCountDelta uint32) error
	// IncrTotalSpentAndCallCount 在任务实际完成时写入累计消耗和调用次数（用于确认预扣）
	IncrTotalSpentAndCallCount(ctx context.Context, id int64, amount decimal.Decimal, callCountDelta uint32) error
	UpdateAPIKey(ctx context.Context, id int64, apiKey string) error
}

type UserAuthUsecase struct {
	repo     UserRepo
	authRepo UserAuthRepo
	log      *log.Helper
}

func NewUserAuthUsecase(repo UserRepo, authRepo UserAuthRepo, logger log.Logger) *UserAuthUsecase {
	return &UserAuthUsecase{repo: repo, authRepo: authRepo, log: log.NewHelper(logger)}
}

func (uc *UserAuthUsecase) FindByPhone(ctx context.Context, phone string) (*User, error) {
	return uc.repo.FindByPhone(ctx, phone)
}

func (uc *UserAuthUsecase) FindByEmail(ctx context.Context, email string) (*User, error) {
	return uc.repo.FindByEmail(ctx, email)
}

func (uc *UserAuthUsecase) CreateUser(ctx context.Context, user *User) (*User, error) {
	return uc.repo.Create(ctx, user)
}

func (uc *UserAuthUsecase) FindOrCreateByWeChat(ctx context.Context, openid, unionid, accessToken, nickname, avatar string) (*User, error) {
	oauth, err := uc.authRepo.FindByProviderAndOpenID(ctx, OAuthProviderWeChat, openid)
	if err == nil && oauth != nil {
		_ = uc.authRepo.Upsert(ctx, &UserOAuth{
			UserID:      oauth.UserID,
			Provider:    OAuthProviderWeChat,
			OpenID:      openid,
			UnionID:     unionid,
			AccessToken: accessToken,
		})
		return uc.repo.FindByID(ctx, oauth.UserID)
	}

	if nickname == "" {
		suffix := openid
		if len(suffix) > 4 {
			suffix = suffix[len(suffix)-4:]
		}
		nickname = "微信用户" + suffix
	}
	user, err := uc.repo.Create(ctx, &User{Nickname: nickname})
	if err != nil {
		return nil, err
	}

	if err := uc.authRepo.Upsert(ctx, &UserOAuth{
		UserID:      user.ID,
		Provider:    OAuthProviderWeChat,
		OpenID:      openid,
		UnionID:     unionid,
		AccessToken: accessToken,
		Nickname:    nickname,
		Avatar:      avatar,
	}); err != nil {
		return nil, err
	}

	return user, nil
}

// FindOrCreateByDatacenter 通过数据中心用户 ID 查找或创建本地用户。
// 先在 user_oauth 表中按 provider=OAuthProviderDatacenter + externalID 查找，
// 找到则返回关联的本地用户；未找到则尝试按手机号/邮箱匹配已有用户并绑定，
// 都匹配不到才创建新用户。
func (uc *UserAuthUsecase) FindOrCreateByDatacenter(ctx context.Context, externalID, username, email, mobile string) (*User, error) {
	// 1. 已绑定过，直接返回
	oauth, err := uc.authRepo.FindByProviderAndOpenID(ctx, OAuthProviderDatacenter, externalID)
	if err == nil && oauth != nil {
		return uc.repo.FindByID(ctx, oauth.UserID)
	}

	nickname := username
	if nickname == "" {
		suffix := externalID
		if len(suffix) > 6 {
			suffix = suffix[len(suffix)-6:]
		}
		nickname = "快快账号用户" + suffix
	}

	// 2. 未绑定，尝试按手机号/邮箱匹配已有用户（同一个人可能已通过手机号注册过）
	var user *User
	if mobile != "" {
		user, _ = uc.repo.FindByPhone(ctx, mobile)
	}
	if user == nil && email != "" {
		user, _ = uc.repo.FindByEmail(ctx, email)
	}

	// 3. 都找不到，创建新用户（不带重复的手机号/邮箱，避免唯一索引冲突）
	if user == nil {
		user, err = uc.repo.Create(ctx, &User{
			Nickname: nickname,
		})
		if err != nil {
			return nil, err
		}
	}

	// 4. 写入 user_oauth 绑定记录
	if err := uc.authRepo.Upsert(ctx, &UserOAuth{
		UserID:   user.ID,
		Provider: OAuthProviderDatacenter,
		OpenID:   externalID,
		Nickname: nickname,
	}); err != nil {
		return nil, err
	}

	return user, nil
}

type UserUsecase struct {
	repo     UserRepo
	authRepo UserAuthRepo
	log      *log.Helper
}

func NewUserUsecase(repo UserRepo, authRepo UserAuthRepo, logger log.Logger) *UserUsecase {
	return &UserUsecase{repo: repo, authRepo: authRepo, log: log.NewHelper(logger)}
}

func (uc *UserUsecase) FindByID(ctx context.Context, id int64) (*User, error) {
	return uc.repo.FindByID(ctx, id)
}

func (uc *UserUsecase) UpdatePassword(ctx context.Context, id int64, hashedPassword string) error {
	return uc.repo.UpdatePassword(ctx, id, hashedPassword)
}

func (uc *UserUsecase) UpdateProfile(ctx context.Context, id int64, nickname string, avatarFileID *int64) error {
	return uc.repo.UpdateProfile(ctx, id, nickname, avatarFileID)
}

func (uc *UserUsecase) ChangePhone(ctx context.Context, id int64, phone string) error {
	existing, err := uc.repo.FindByPhone(ctx, phone)
	if err == nil && existing != nil && existing.ID != id {
		return kratosErrors.BadRequest("PHONE_ALREADY_USED", "该手机号已被其他账户使用")
	}
	return uc.repo.UpdatePhone(ctx, id, phone)
}

func (uc *UserUsecase) ChangeEmail(ctx context.Context, id int64, email string) error {
	existing, err := uc.repo.FindByEmail(ctx, email)
	if err == nil && existing != nil && existing.ID != id {
		return kratosErrors.BadRequest("EMAIL_ALREADY_USED", "该邮箱已被其他账户使用")
	}
	return uc.repo.UpdateEmail(ctx, id, email)
}

// UpdateLoginMeta 更新用户最后登录时间和 IP。
func (uc *UserUsecase) UpdateLoginMeta(ctx context.Context, id int64, loginAt time.Time, loginIP string) error {
	return uc.repo.UpdateLoginMeta(ctx, id, loginAt, loginIP)
}

func (uc *UserUsecase) BindWeChat(ctx context.Context, userID int64, openid, unionid, accessToken string) error {
	return uc.authRepo.Upsert(ctx, &UserOAuth{
		UserID:      userID,
		Provider:    OAuthProviderWeChat,
		OpenID:      openid,
		UnionID:     unionid,
		AccessToken: accessToken,
	})
}

// FormatOAuthUserName 生成 OAuth 用户名，格式为 prefix_externalID（如 kk_12345）。
func FormatOAuthUserName(prefix string, externalID any) string {
	return fmt.Sprintf("%s_%v", prefix, externalID)
}

type UserOAuth struct {
	ID          int64
	UserID      int64
	Provider    int8
	OpenID      string
	UnionID     string
	AccessToken string
	Nickname    string
	Avatar      string
}

type RefreshToken struct {
	ID        int64
	UserID    int64
	Token     string
	ExpiresAt time.Time
}

type UserAuthRepo interface {
	FindByProviderAndOpenID(ctx context.Context, provider int8, openid string) (*UserOAuth, error)
	FindByUserAndProvider(ctx context.Context, userID int64, provider int8) (*UserOAuth, error)
	Upsert(ctx context.Context, oauth *UserOAuth) error

	AddBlacklistToken(ctx context.Context, tokenStr string, expiry time.Time) error
	IsTokenBlacklisted(ctx context.Context, tokenStr string) bool

	CreateRefreshToken(ctx context.Context, userID int64, token string, expiresAt time.Time) error
	FindRefreshToken(ctx context.Context, token string) (*RefreshToken, error)
	RevokeRefreshToken(ctx context.Context, token string) error
	RevokeUserRefreshTokens(ctx context.Context, userID int64) error

	StoreVerifyCode(ctx context.Context, target, code string) error
	VerifyCode(ctx context.Context, target, code string) bool

	CreateWxLogin(ctx context.Context, loginKey string) error
	SetWxLoginOpenID(ctx context.Context, loginKey, openid string) error
	GetWxLoginOpenID(ctx context.Context, loginKey string) (string, error)
	DeleteWxLogin(ctx context.Context, loginKey string)

	// 数据中心 OAuth state（Redis，TTL=60s，key=datacenter_oauth_state:<state>）
	StoreDatacenterOAuthState(ctx context.Context, state, payload string) error
	GetDatacenterOAuthState(ctx context.Context, state string) (string, error)
	DeleteDatacenterOAuthState(ctx context.Context, state string)

	SaveSmsRecord(ctx context.Context, smsType int8, target, code string, status int8, errMsg string) error

	CheckSendCodeRate(ctx context.Context, target string) error
	CheckIPRate(ctx context.Context, ip string) error
	CheckLoginRate(ctx context.Context, account string) error
	ResetLoginRate(ctx context.Context, account string)
}
