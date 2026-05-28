# 用户管理模块（四层架构完整实现）

## 模块概述

用户管理模块完整展示了 **Kratos 四层架构** 的实现细节：
- **Proto定义** → **Service层** → **Biz层** → **Data层** → **Wire依赖注入**

这是理解整个项目架构的最佳起点。

## 模块文件索引

| 层级 | 文件路径 | 核心职责 |
|-----|---------|---------|
| API定义 | `api/user/v1/user_auth.proto` | 登录、注册、OAuth、Token续签接口定义 |
| Service层 | `@user_auth_service.go` | 参数校验、调用Biz层、响应组装 |
| Biz层 | `@user_biz.go` | 领域模型、Repo接口定义、业务用例 |
| Data层 | `@user_data.go` | Repo实现、GORM数据模型、Redis存储 |
| Wire注入 | `@user_wire.go`（data/biz/service ProviderSet） | 依赖声明 |

## 四层职责详解

### 1. Proto API定义层

**文件结构**：`api/user/v1/user_auth.proto`

```protobuf
service UserAuth {
  // 手机号登录
  rpc LoginByPhone (LoginByPhoneRequest) returns (LoginReply) {
    option (google.api.http) = {
      post: "/user/auth/login/phone"
      body: "*"
    };
  };

  // Token续签
  rpc RefreshToken (RefreshTokenRequest) returns (LoginReply);
}

// 请求参数（必须添加中文注释）
message LoginByPhoneRequest {
  // 手机号，必填
  string phone = 1;
  // 验证码，必填，6位数字
  string code = 2;
}

// 响应参数（禁止包含code/msg字段）
message LoginReply {
  // 访问令牌
  string access_token = 1;
  // 刷新令牌
  string refresh_token = 2;
  // 过期时间戳（秒）
  int64 expires_at = 3;
}
```

**关键规范**：
- **请求字段必须添加注释**（protoc-gen-openapi提取为OpenAPI文档）
- **响应字段禁止包含code/msg/message**（HTTP 200即成功）
- **HTTP路由注解**：`google.api.http` 定义RESTful路径

### 2. Service层（HTTP/gRPC接口实现）

**文件**：@user_auth_service.go

**职责**：
- 实现Proto生成的`UserAuthServer`接口
- 参数校验（验证码检查、账号状态判断）
- 调用Biz层业务用例
- 响应组装（生成JWT Token）

**关键代码**：
```go
// Service层结构体（注入Biz层依赖）
type UserAuthService struct {
    v1.UnimplementedUserAuthServer
    uc                *biz.UserAuthUsecase    // Biz层：用户认证用例
    userUC            *biz.UserUsecase         // Biz层：用户管理用例
    authRepo          biz.UserAuthRepo         // Biz层：认证仓储接口（由Data层实现）
    smsSender         *pkg.SmsSender           // 短信发送器
    emailSender       *pkg.SendCloudClient     // 邮件发送器
    wechat            *pkg.WeChatClient        // 微信客户端
    datacenter        datacenter.SDK           // 数据中心SDK
    log               *log.Helper
}

// 登录接口实现
func (s *UserAuthService) LoginByPhone(ctx context.Context, req *v1.LoginByPhoneRequest) (*v1.LoginReply, error) {
    // 1. 登录频率限制检查（防暴力破解）
    if err := s.authRepo.CheckLoginRate(ctx, req.Phone); err != nil {
        return nil, err  // Kratos Error自动映射HTTP状态码
    }

    // 2. Redis验证码校验
    if !s.authRepo.VerifyCode(ctx, req.Phone, req.Code) {
        return nil, kratosErrors.Unauthorized("AUTH_FAILED", "验证码错误或已过期")
    }

    // 3. 调用Biz层查找/创建用户
    user, err := s.uc.FindByPhone(ctx, req.Phone)
    if err != nil {
        if !errors.Is(err, gorm.ErrRecordNotFound) {
            return nil, err
        }
        // 自动注册：新用户创建
        suffix := req.Phone[len(req.Phone)-4:]
        user, err = s.uc.CreateUser(ctx, &biz.User{
            Phone:    req.Phone,
            Nickname: "用户" + suffix,
        })
        if err != nil {
            return nil, err
        }
    }

    // 4. 账号状态检查（禁用账号拒绝登录）
    if user.Status == 2 {
        return nil, kratosErrors.Forbidden("ACCOUNT_DISABLED", "账号已被禁用")
    }

    // 5. 重置登录频率计数（成功登录）
    s.authRepo.ResetLoginRate(ctx, req.Phone)

    // 6. 生成JWT令牌对
    return s.generateTokenPair(ctx, user.ID)
}
```

**设计要点**：
- **Service层只做流程编排**，不包含业务逻辑
- **错误处理统一使用Kratos Error**（自动映射HTTP状态码）
- **Context必须向下传递**（链路追踪、事务传播）

### 3. Biz层（业务逻辑 + Repo接口定义）

**文件**：@user_biz.go

**职责**：
- 定义领域模型（纯业务对象，不含ORM标签）
- 定义Repo接口（仓储模式，由Data层实现）
- 实现业务用例（Usecase）

**领域模型**：
```go
// 领域模型（纯业务对象，不含GORM标签）
type User struct {
    ID                  int64
    Phone               string
    Email               string
    Password            string
    Nickname            string
    AvatarFileID        *int64
    Avatar              string  // 签名后的URL（Data层转换）
    Balance             decimal.Decimal
    WithdrawableBalance decimal.Decimal
    ModelCallCount      uint32
    TotalSpent          decimal.Decimal
    Status              int8  // 1正常 2禁用
    UserType            int8
    CreatedAt           time.Time
    UpdatedAt           time.Time
    LastLoginAt         *time.Time
    LastLoginIP         string
    APIKey              string
}

// OAuth第三方登录关联表
type UserOAuth struct {
    ID          int64
    UserID      int64
    Provider    int8  // 1微信 2数据中心
    OpenID      string
    UnionID     string
    AccessToken string
    Nickname    string
    Avatar      string
}

// RefreshToken（存储在数据库）
type RefreshToken struct {
    ID        int64
    UserID    int64
    Token     string
    ExpiresAt time.Time
}
```

**Repo接口定义**（依赖倒置）：
```go
// UserRepo接口（由Data层实现）
type UserRepo interface {
    FindByPhone(ctx context.Context, phone string) (*User, error)
    FindByEmail(ctx context.Context, email string) (*User, error)
    FindByID(ctx context.Context, id int64) (*User, error)
    Create(ctx context.Context, user *User) (*User, error)
    UpdatePassword(ctx context.Context, id int64, hashedPassword string) error
    UpdateProfile(ctx context.Context, id int64, nickname string, avatarFileID *int64) error
    UpdateLoginMeta(ctx context.Context, id int64, loginAt time.Time, loginIP string) error
    FindByIDForUpdate(ctx context.Context, id int64) (*User, error)  // 悲观锁
    AddBalance(ctx context.Context, id int64, delta decimal.Decimal) error
    DeductBalanceOnly(ctx context.Context, id int64, cost decimal.Decimal) error  // 预扣款
    DeductBalanceAndStats(ctx context.Context, id int64, cost decimal.Decimal, callCountDelta uint32) error  // 直接扣款
    IncrTotalSpentAndCallCount(ctx context.Context, id int64, amount decimal.Decimal, callCountDelta uint32) error  // 确认预扣
}

// UserAuthRepo接口（认证相关：Redis存储）
type UserAuthRepo interface {
    FindByProviderAndOpenID(ctx context.Context, provider int8, openid string) (*UserOAuth, error)
    Upsert(ctx context.Context, oauth *UserOAuth) error

    // Token黑名单（Redis）
    AddBlacklistToken(ctx context.Context, tokenStr string, expiry time.Time) error
    IsTokenBlacklisted(ctx context.Context, tokenStr string) bool

    // RefreshToken管理（MySQL）
    CreateRefreshToken(ctx context.Context, userID int64, token string, expiresAt time.Time) error
    FindRefreshToken(ctx context.Context, token string) (*RefreshToken, error)
    RevokeRefreshToken(ctx context.Context, token string) error

    // 验证码存储（Redis，TTL=5分钟）
    StoreVerifyCode(ctx context.Context, target, code string) error
    VerifyCode(ctx context.Context, target, code string) bool

    // 频率限制（Redis计数器）
    CheckSendCodeRate(ctx context.Context, target string) error  // 验证码发送频率
    CheckLoginRate(ctx context.Context, account string) error    // 登录频率
}
```

**业务用例（Usecase）**：
```go
type UserAuthUsecase struct {
    repo     UserRepo
    authRepo UserAuthRepo
    log      *log.Helper
}

// 微信登录：查找或创建用户
func (uc *UserAuthUsecase) FindOrCreateByWeChat(ctx context.Context, openid, unionid, accessToken, nickname, avatar string) (*User, error) {
    // 1. 查找已绑定OAuth的用户
    oauth, err := uc.authRepo.FindByProviderAndOpenID(ctx, OAuthProviderWeChat, openid)
    if err == nil && oauth != nil {
        // 已绑定，更新AccessToken并返回用户
        _ = uc.authRepo.Upsert(ctx, &UserOAuth{
            UserID:      oauth.UserID,
            Provider:    OAuthProviderWeChat,
            OpenID:      openid,
            AccessToken: accessToken,
        })
        return uc.repo.FindByID(ctx, oauth.UserID)
    }

    // 2. 新用户：创建用户 + 绑定OAuth
    if nickname == "" {
        suffix := openid[len(openid)-4:]
        nickname = "微信用户" + suffix
    }
    user, err := uc.repo.Create(ctx, &User{Nickname: nickname})
    if err != nil {
        return nil, err
    }

    // 3. 写入OAuth绑定记录
    if err := uc.authRepo.Upsert(ctx, &UserOAuth{
        UserID:      user.ID,
        Provider:    OAuthProviderWeChat,
        OpenID:      openid,
        AccessToken: accessToken,
    }); err != nil {
        return nil, err
    }

    return user, nil
}
```

**设计要点**：
- **Biz层不依赖具体数据实现**（只依赖Repo接口）
- **领域模型不含ORM标签**（与数据库解耦）
- **业务逻辑集中在Usecase**（Service层只做编排）

### 4. Data层（Repo实现 + 数据模型）

**文件**：@user_data.go

**职责**：
- 实现Biz层定义的Repo接口
- GORM数据模型定义（含ORM标签）
- 数据库操作 + 模型转换
- Redis存储实现

**数据模型（GORM）**：
```go
// Data层内部模型（包含GORM标签，不导出）
type UserRecord struct {
    ID                  int64           `gorm:"primaryKey;autoIncrement"`
    Phone               *string         `gorm:"type:varchar(20);uniqueIndex"`  // 可为空（OAuth登录）
    Email               string          `gorm:"type:varchar(100);uniqueIndex"`
    Password            string          `gorm:"type:varchar(255)"`  // bcrypt哈希
    Nickname            string          `gorm:"type:varchar(50);index"`
    AvatarFileID        *int64          `gorm:"index"`
    Balance             decimal.Decimal `gorm:"type:decimal(12,2);default:0"`
    WithdrawableBalance decimal.Decimal `gorm:"type:decimal(12,2);default:0"`
    ModelCallCount      uint32          `gorm:"default:0"`
    TotalSpent          decimal.Decimal `gorm:"type:decimal(12,2);default:0"`
    Status              int8            `gorm:"type:tinyint;default:1"`  // 1正常 2禁用
    UserType            int8            `gorm:"type:tinyint;default:1"`
    APIKey              string          `gorm:"type:varchar(255)"`  // AES加密存储
    CreatedAt           time.Time
    UpdatedAt           time.Time
    DeletedAt           gorm.DeletedAt  `gorm:"index"`  // 软删除
    LastLoginAt         *time.Time
    LastLoginIP         string          `gorm:"type:varchar(50)"`
    File                *FileRecord     `gorm:"foreignKey:AvatarFileID"`  // 关联查询
}

func (UserRecord) TableName() string { return "users" }
```

**Repo实现**：
```go
// Repo实现（小写未导出结构体）
type userRepo struct {
    data   *Data          // Data层基础设施（DB、Redis、OSS）
    signer *URLSigner     // 文件URL签名器
    log    *log.Helper
}

// 构造函数（返回Biz层接口类型）
func NewUserRepo(data *Data, signer *URLSigner, logger log.Logger) biz.UserRepo {
    return &userRepo{data: data, signer: signer, log: log.NewHelper(logger)}
}

// 实现Repo接口：查询用户
func (r *userRepo) FindByPhone(ctx context.Context, phone string) (*biz.User, error) {
    var m UserRecord
    // Context传递（链路追踪、超时控制）
    if err := r.data.db.WithContext(ctx).Where("phone = ?", phone).First(&m).Error; err != nil {
        return nil, err
    }
    // 模型转换：Data模型 → Biz领域模型
    return r.toBizUser(ctx, &m)
}

// 模型转换函数（关键）
func (r *userRepo) toBizUser(ctx context.Context, m *UserRecord) (*biz.User, error) {
    // 1. 文件URL签名（头像）
    var avatar string
    if m.File != nil && m.File.FilePath != "" {
        signedURL, err := r.signer.SignImageURL(ctx, m.File.FilePath)
        if err != nil {
            return nil, err
        }
        avatar = signedURL
    }

    // 2. 可空字段处理
    var phone string
    if m.Phone != nil {
        phone = *m.Phone
    }

    // 3. 解密敏感字段（API Key）
    apiKey := r.data.DecryptField(m.APIKey)

    // 4. 返回Biz领域模型
    return &biz.User{
        ID:                  m.ID,
        Phone:               phone,
        Email:               m.Email,
        Password:            m.Password,
        Nickname:            m.Nickname,
        AvatarFileID:        m.AvatarFileID,
        Avatar:              avatar,
        Balance:             m.Balance,
        WithdrawableBalance: m.WithdrawableBalance,
        ModelCallCount:      m.ModelCallCount,
        TotalSpent:          m.TotalSpent,
        Status:              m.Status,
        UserType:            m.UserType,
        CreatedAt:           m.CreatedAt,
        UpdatedAt:           m.UpdatedAt,
        LastLoginAt:         m.LastLoginAt,
        LastLoginIP:         m.LastLoginIP,
        APIKey:              apiKey,
    }, nil
}
```

**Redis实现（UserAuthRepo）**：
```go
// user_auth.go（Data层）
type userAuthRepo struct {
    data *Data
    log  *log.Helper
}

// 验证码存储（Redis）
func (r *userAuthRepo) StoreVerifyCode(ctx context.Context, target, code string) error {
    key := fmt.Sprintf("%sverify_code:%s", r.data.redisKeyPrefix, target)
    return r.data.rdb.Set(ctx, key, code, 5*time.Minute).Err()  // TTL=5分钟
}

// 验证码校验
func (r *userAuthRepo) VerifyCode(ctx context.Context, target, code string) bool {
    key := fmt.Sprintf("%sverify_code:%s", r.data.redisKeyPrefix, target)
    stored, err := r.data.rdb.Get(ctx, key).Result()
    if err != nil || stored != code {
        return false
    }
    r.data.rdb.Del(ctx, key)  // 校验成功后删除（一次性使用）
    return true
}

// Token黑名单（Logout时写入）
func (r *userAuthRepo) AddBlacklistToken(ctx context.Context, tokenStr string, expiry time.Time) error {
    key := fmt.Sprintf("%sblacklist:%s", r.data.redisKeyPrefix, tokenStr)
    ttl := time.Until(expiry)  // TTL=Access Token剩余有效期
    if ttl <= 0 {
        return nil  // 已过期的token无需加入黑名单
    }
    return r.data.rdb.Set(ctx, key, "1", ttl).Err()
}

// 黑名单检查（中间件调用）
func (r *userAuthRepo) IsTokenBlacklisted(ctx context.Context, tokenStr string) bool {
    key := fmt.Sprintf("%sblacklist:%s", r.data.redisKeyPrefix, tokenStr)
    return r.data.rdb.Exists(ctx, key).Val() > 0
}
```

**设计要点**：
- **Repo实现使用小写未导出结构体**（防止被其他层直接使用）
- **构造函数返回Biz层接口类型**（依赖倒置）
- **模型转换必须完整**（Data层负责文件URL签名、字段解密等）
- **Context必须传递**（`.WithContext(ctx)`）

### 5. Wire依赖注入

**各层ProviderSet声明**：

```go
// data/data.go
var ProviderSet = wire.NewSet(
    NewData,              // 基础设施（DB、Redis、OSS）
    NewTransaction,       // 事务管理器
    NewUserRepo,          // 实现 biz.UserRepo
    NewUserAuthRepo,      // 实现 biz.UserAuthRepo
    NewRedisStore,        // Redis客户端
    NewSmsSender,         // 短信发送器
    // ...其他Repo
)

// biz/biz.go
var ProviderSet = wire.NewSet(
    NewUserAuthUsecase,   // 需要注入 biz.UserRepo + biz.UserAuthRepo
    NewUserUsecase,       // 需要注入 biz.UserRepo
    // ...其他Usecase
)

// service/service.go
var ProviderSet = wire.NewSet(
    NewUserAuthService,   // 需要注入 biz.UserAuthUsecase + biz.UserUsecase + biz.UserAuthRepo
    NewUserService,       // 需要注入 biz.UserUsecase
    // ...其他Service
)
```

**Wire自动生成**（`make generate`）：
```go
// cmd/server/wire_gen.go（自动生成，禁止手动修改）
func wireApp(...) (*kratos.App, func(), error) {
    data cleanup := data.NewData(...)
    userRepo := data.NewUserRepo(data, ...)
    userAuthRepo := data.NewUserAuthRepo(data, ...)
    userAuthUsecase := biz.NewUserAuthUsecase(userRepo, userAuthRepo, ...)
    userUsecase := biz.NewUserUsecase(userRepo, userAuthRepo, ...)
    userAuthService := service.NewUserAuthService(userAuthUsecase, userUsecase, userAuthRepo, ...)
    // ...所有依赖自动组装
    srv := server.NewHTTPServer(..., userAuthService, ...)
    app := newApp(srv, ...)
    return app, cleanup, nil
}
```

## 完整开发流程（新增模块参考）

**从Proto到实现的完整步骤**：
1. `kratos proto add api/user/v1/user_profile.proto` → 创建Proto骨架
2. 编辑Proto：补充字段注释、HTTP路由注解
3. `kratos proto client api/user/v1/user_profile.proto` → 生成Go代码
4. `kratos proto server api/user/v1/user_profile.proto -t internal/service` → 生成Service骨架
5. 实现 `internal/biz/user_profile.go`：领域模型 + Repo接口 + Usecase
6. 实现 `internal/data/user_profile.go`：Repo实现 + GORM模型 + 模型转换
7. 完善 Service层：注入Biz层依赖
8. 更新 Wire ProviderSet：各层添加NewProvider
9. 更新 `internal/server/http.go`：注册HTTP路由
10. `make generate` → Wire自动生成依赖注入代码

---

**延伸阅读**：
- [wire-dependency/README.md](../wire-dependency/README.md) - Wire依赖注入详解
- [database-layer/README.md](../database-layer/README.md) - GORM + Redis数据访问层