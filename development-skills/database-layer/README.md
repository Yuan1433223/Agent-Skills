# 数据访问层（GORM + Redis + OSS/S3）

## 核心职责

Data层是四层架构的**基础设施层**，负责：
1. 实现Biz层定义的Repo接口
2. 数据库操作（GORM）
3. 缓存操作（Redis）
4. 文件存储操作（OSS/S3）
5. 数据模型转换（Data模型 → Biz领域模型）

## Data层基础设施

**文件**：@data.go

### 1. Data结构体（基础设施容器）

```go
type Data struct {
    db             *gorm.DB          // MySQL数据库连接
    rdb            *redis.Client     // Redis客户端
    redisKeyPrefix string            // Redis键前缀（多租户隔离）
    ossBucket      *oss.Bucket       // 阿里云OSS/S3存储桶
    s3Cfg          *conf.Data_S3     // S3配置
    encryptKey     string            // 数据库敏感字段AES加解密密钥
}
```

### 2. 事务管理

```go
type ctxTxKey struct{}

// DB 返回当前上下文中的数据库实例（事务时返回事务DB）
func (d *Data) DB(ctx context.Context) *gorm.DB {
    if tx, ok := ctx.Value(ctxTxKey{}).(*gorm.DB); ok {
        return tx  // 事务连接
    }
    return d.db.WithContext(ctx)  // 普通连接
}

// InTx 在事务中执行 fn（fn内通过 d.DB(ctx) 自动获取事务连接）
func (d *Data) InTx(ctx context.Context, fn func(ctx context.Context) error) error {
    return d.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
        txCtx := context.WithValue(ctx, ctxTxKey{}, tx)  // 注入事务DB到Context
        return fn(txCtx)
    })
}

// NewTransaction 提供 biz.Transaction 接口实现（Biz层使用）
func NewTransaction(d *Data) biz.Transaction {
    return d
}
```

**事务使用示例（Biz层）**：
```go
// biz/drama_project.go:115-133
func (uc *AgentProjectUsecase) DeleteProject(ctx context.Context, id int64, userID int64) error {
    // 事务中执行多Repo操作
    return uc.tm.InTx(ctx, func(ctx context.Context) error {
        if err := uc.storyboardRepo.DeleteByProject(ctx, id); err != nil {
            return err  // 事务回滚
        }
        if err := uc.assetRepo.DeleteByProject(ctx, id); err != nil {
            return err
        }
        if err := uc.chapterRepo.DeleteByProject(ctx, id); err != nil {
            return err
        }
        return uc.repo.Delete(ctx, id, userID)  // 事务提交
    })
}
```

### 3. 连接池配置（防止连接饥饿）

```go
// data.go:120-128
sqlDB, err := db.DB()
sqlDB.SetMaxOpenConns(50)                  // 最大打开连接数
sqlDB.SetMaxIdleConns(10)                  // 最大空闲连接数（默认2太少）
sqlDB.SetConnMaxLifetime(time.Hour)        // 连接最大存活时间（防止MySQL服务端关闭空闲连接）
sqlDB.SetConnMaxIdleTime(10 * time.Minute) // 空闲连接最大存活时间
```

### 4. 敏感字段加解密

```go
// EncryptField AES加密明文字段（API Key、密码等）
func (d *Data) EncryptField(plaintext string) (string, error) {
    if d.encryptKey == "" || plaintext == "" {
        return plaintext, nil
    }
    encrypted, err := pkg.AESEncryptECB(plaintext, []byte(d.encryptKey))
    if err != nil {
        return "", fmt.Errorf("encrypt field: %w", err)
    }
    return encrypted, nil
}

// DecryptField AES解密字段（解密失败时降级返回原文，兼容存量明文数据）
func (d *Data) DecryptField(ciphertext string) string {
    if d.encryptKey == "" || ciphertext == "" {
        return ciphertext
    }
    plaintext, err := pkg.AESDecryptECB(ciphertext, []byte(d.encryptKey))
    if err != nil {
        return ciphertext  // 降级：旧数据可能是明文
    }
    return plaintext
}
```

**使用示例**：
```go
// data/user.go:155-161
func (r *userRepo) UpdateAPIKey(ctx context.Context, id int64, apiKey string) error {
    encryptedKey, err := r.data.EncryptField(apiKey)  // 加密后存储
    if err != nil {
        return fmt.Errorf("encrypt api_key: %w", err)
    }
    return r.data.db.WithContext(ctx).Model(&models.UserRecord{}).Where("id = ?", id).Update("api_key", encryptedKey).Error
}

// data/user.go:101（toBizUser）
func (r *userRepo) toBizUser(ctx context.Context, m *models.UserRecord) (*biz.User, error) {
    // ...
    APIKey: r.data.DecryptField(m.APIKey),  // 解密后返回
}
```

### 5. OpenTelemetry链路追踪

```go
// data.go:131-133 GORM OpenTelemetry插件
if err := db.Use(otelgorm.NewPlugin()); err != nil {
    log.Warnf("failed to register otelgorm plugin: %v", err)
}

// data.go:186-189 Redis OpenTelemetry链路追踪
if err := redisotel.InstrumentTracing(rdb); err != nil {
    log.Warnf("failed to instrument redis tracing: %v", err)
    return nil, nil, err
}
```

**效果**：Jaeger/Grafana Tempo可视化展示：
- SQL查询耗时
- Redis操作耗时
- 跨服务调用链路

## GORM数据模型规范

### 1. 模型定义（internal/data/models/）

```go
// 数据模型（包含GORM标签，不导出到其他层）
type UserRecord struct {
    ID                  int64           `gorm:"primaryKey;autoIncrement"`
    Phone               *string         `gorm:"type:varchar(20);uniqueIndex"`  // 可为空（OAuth登录）
    Email               string          `gorm:"type:varchar(100);uniqueIndex"`
    Nickname            string          `gorm:"type:varchar(50);index"`        // 添加索引提升查询性能
    AvatarFileID        *int64          `gorm:"index"`
    Balance             decimal.Decimal `gorm:"type:decimal(12,2);default:0"`
    Status              int8            `gorm:"type:tinyint;default:1"`
    CreatedAt           time.Time
    UpdatedAt           time.Time
    DeletedAt           gorm.DeletedAt  `gorm:"index"`  // 软删除
    File                *FileRecord     `gorm:"foreignKey:AvatarFileID"`  // 关联查询
}

func (UserRecord) TableName() string { return "users" }
```

**关键规范**：
- **模型放在 `internal/data/models/` 子包**（避免污染Biz层）
- **字段使用指针表示可空**（`*string`、`*int64`、`*time.Time`）
- **索引字段标注 `gorm:"index"`**（频繁查询字段）
- **软删除字段：`gorm.DeletedAt`**（Delete操作自动变成UPDATE）
- **关联查询：`gorm:"foreignKey:xxx"`**（Preload预加载）

### 2. 查询操作

**基础查询**：
```go
// 根据ID查询（Preload预加载关联表）
func (r *userRepo) FindByID(ctx context.Context, id int64) (*biz.User, error) {
    var m models.UserRecord
    if err := r.data.db.WithContext(ctx).Preload("File").First(&m, id).Error; err != nil {
        return nil, err
    }
    return r.toBizUser(ctx, &m)
}

// 条件查询
func (r *userRepo) FindByPhone(ctx context.Context, phone string) (*biz.User, error) {
    var m models.UserRecord
    if err := r.data.db.WithContext(ctx).Where("phone = ?", phone).First(&m).Error; err != nil {
        return nil, err
    }
    return r.toBizUser(ctx, &m)
}
```

**批量查询**：
```go
// 批量查询文件（一次查询，避免N+1问题）
func (r *fileRepo) FindByIDs(ctx context.Context, ids []int64) ([]*biz.File, error) {
    if len(ids) == 0 {
        return nil, nil
    }
    var records []models.FileRecord
    if err := r.data.db.WithContext(ctx).Where("id IN ?", ids).Find(&records).Error; err != nil {
        return nil, err
    }
    // 批量转换为Biz模型
    files := make([]*biz.File, 0, len(records))
    for _, rec := range records {
        files = append(files, r.toBizFile(ctx, &rec))
    }
    return files, nil
}
```

**分页查询**：
```go
func (r *projectRepo) List(ctx context.Context, userID int64, status int8, page, pageSize int) ([]*biz.AgentProject, int32, error) {
    var records []models.AgentProjectRecord
    var total int64

    // 构建查询条件
    query := r.data.db.WithContext(ctx).Model(&models.AgentProjectRecord{}).Where("user_id = ?", userID)
    if status > 0 {
        query = query.Where("status = ?", status)
    }

    // 查询总数
    if err := query.Count(&total).Error; err != nil {
        return nil, 0, err
    }

    // 分页查询
    offset := (page - 1) * pageSize
    if err := query.Order("created_at DESC").Offset(offset).Limit(pageSize).Find(&records).Error; err != nil {
        return nil, 0, err
    }

    // 批量转换
    projects := make([]*biz.AgentProject, 0, len(records))
    for _, rec := range records {
        projects = append(projects, r.toBizProject(&rec))
    }
    return projects, int32(total), nil
}
```

### 3. 创建与更新

**创建记录**：
```go
func (r *userRepo) Create(ctx context.Context, user *biz.User) (*biz.User, error) {
    m := &models.UserRecord{
        Email:        user.Email,
        Password:     user.Password,  // bcrypt哈希后的密码
        Nickname:     user.Nickname,
        AvatarFileID: user.AvatarFileID,
        Balance:      decimal.Zero,
        Status:       1,
        UserType:     1,
    }
    if user.Phone != "" {
        m.Phone = &user.Phone  // 可空字段赋值
    }
    if err := r.data.db.WithContext(ctx).Create(m).Error; err != nil {
        return nil, err
    }
    return r.toBizUser(ctx, m), nil
}
```

**更新字段**：
```go
// 更新单个字段
func (r *userRepo) UpdatePassword(ctx context.Context, id int64, hashedPassword string) error {
    return r.data.db.WithContext(ctx).Model(&models.UserRecord{}).Where("id = ?", id).Update("password", hashedPassword).Error
}

// 更新多个字段（map方式）
func (r *userRepo) UpdateProfile(ctx context.Context, id int64, nickname string, avatarFileID *int64) error {
    updates := map[string]interface{}{}
    if nickname != "" {
        updates["nickname"] = nickname
    }
    if avatarFileID != nil {
        updates["avatar_file_id"] = *avatarFileID
    }
    if len(updates) == 0 {
        return nil
    }
    return r.data.db.WithContext(ctx).Model(&models.UserRecord{}).Where("id = ?", id).Updates(updates).Error
}
```

### 4. 事务与悲观锁

**悲观锁（FOR UPDATE）**：
```go
// 扣款前先锁定用户行（防止并发扣款超扣）
func (r *userRepo) FindByIDForUpdate(ctx context.Context, id int64) (*biz.User, error) {
    var m models.UserRecord
    if err := r.data.DB(ctx).Clauses(clause.Locking{Strength: "UPDATE"}).First(&m, id).Error; err != nil {
        if errors.Is(err, gorm.ErrRecordNotFound) {
            return nil, biz.ErrRecordNotFound
        }
        return nil, err
    }
    return r.toBizUser(ctx, &m)
}
```

**事务内扣款**：
```go
// 扣减余额（乐观锁：balance >= cost）
func (r *userRepo) DeductBalanceOnly(ctx context.Context, id int64, cost decimal.Decimal) error {
    result := r.data.DB(ctx).Model(&models.UserRecord{}).
        Where("id = ? AND balance >= ?", id, cost).  // 余额不足时RowsAffected=0
        Update("balance", gorm.Expr("balance - ?", cost))
    if result.Error != nil {
        return result.Error
    }
    if result.RowsAffected == 0 {
        return fmt.Errorf("余额不足或用户不存在")
    }
    return nil
}
```

## Redis缓存规范

### 1. Redis客户端初始化

```go
// data.go:172-198
if c.Redis != nil && c.Redis.Url != "" {
    opt, err := redis.ParseURL(c.Redis.Url)
    opt.DB = int(c.Redis.Db)
    rdb := redis.NewClient(opt)

    // OpenTelemetry链路追踪
    redisotel.InstrumentTracing(rdb)

    d.rdb = rdb
    d.redisKeyPrefix = c.Redis.KeyPrefix  // 键前缀（多租户隔离）
}
```

### 2. Redis键命名规范

**格式**：`{prefix}:{namespace}:{identifier}`

```go
// 验证码
verify_code:{phone}         // 例：verify_code:13800138000

// Token黑名单
blacklist:{token_hash}      // 例：blacklist:abc123def456

// 登录频率限制
login_rate:{account}        // 例：login_rate:13800138000

// 微信登录临时键
wx_login:{login_key}        // 例：wx_login:wx_login_id_20260101123456

// 数据中心OAuth state
datacenter_oauth_state:{state}  // 例：datacenter_oauth_state:abc123
```

**实现示例**：
```go
// data/user_auth.go
func (r *userAuthRepo) StoreVerifyCode(ctx context.Context, target, code string) error {
    key := fmt.Sprintf("%sverify_code:%s", r.data.redisKeyPrefix, target)
    return r.data.rdb.Set(ctx, key, code, 5*time.Minute).Err()
}

func (r *userAuthRepo) IsTokenBlacklisted(ctx context.Context, tokenStr string) bool {
    key := fmt.Sprintf("%sblacklist:%s", r.data.redisKeyPrefix, tokenStr)
    return r.data.rdb.Exists(ctx, key).Val() > 0
}
```

### 3. Redis操作模式

**验证码存储（一次性）**：
```go
// 存储（TTL=5分钟）
r.data.rdb.Set(ctx, key, code, 5*time.Minute)

// 校验（成功后删除）
stored := r.data.rdb.Get(ctx, key).Result()
if stored == code {
    r.data.rdb.Del(ctx, key)  // 删除键，防止重复使用
    return true
}
```

**频率限制（计数器 + TTL）**：
```go
// 检查发送频率（同一手机号60秒内只能发送1次）
func (r *userAuthRepo) CheckSendCodeRate(ctx context.Context, target string) error {
    key := fmt.Sprintf("%ssend_code_rate:%s", r.data.redisKeyPrefix, target)
    count, err := r.data.rdb.Incr(ctx, key).Result()
    if err != nil {
        return err
    }
    if count > 1 {
        return kratosErrors.BadRequest("RATE_LIMIT", "发送频率过快，请稍后再试")
    }
    r.data.rdb.Expire(ctx, key, 60*time.Second)  // 设置TTL
    return nil
}
```

**Token黑名单（TTL=剩余有效期）**：
```go
// Logout时写入黑名单
func (r *userAuthRepo) AddBlacklistToken(ctx context.Context, tokenStr string, expiry time.Time) error {
    key := fmt.Sprintf("%sblacklist:%s", r.data.redisKeyPrefix, tokenStr)
    ttl := time.Until(expiry)
    if ttl <= 0 {
        return nil  // 已过期token无需加入黑名单
    }
    return r.data.rdb.Set(ctx, key, "1", ttl).Err()
}
```

## OSS/S3文件存储

### 1. OSS初始化

```go
// data.go:200-221
if c.S3 != nil && c.S3.Endpoint != "" {
    endpoint := fmt.Sprintf("%s://%s", scheme, c.S3.Endpoint)
    client, err := oss.New(endpoint, c.S3.AccessKey, c.S3.SecretKey,
        oss.AuthVersion(oss.AuthV4),
        oss.Region(c.S3.Region),
    )
    bucket, err := client.Bucket(c.S3.Bucket)
    d.ossBucket = bucket
    d.s3Cfg = c.S3
}
```

### 2. 预签名URL生成

```go
// data/storage.go
func (r *storageRepo) PresignedURL(ctx context.Context, objectKey string, expiry time.Duration) (string, error) {
    signedURL, err := r.data.ossBucket.SignURL(objectKey, oss.HTTPGet, int64(expiry.Seconds()))
    if err != nil {
        return "", err
    }
    return signedURL, nil
}

// 图片URL签名（添加图片处理参数）
func (r *storageRepo) PresignedImageURL(ctx context.Context, objectKey string, expiry time.Duration) (string, error) {
    process := "image/resize,w_200,h_200"  // OSS图片处理样式
    signedURL, err := r.data.ossBucket.SignURL(objectKey, oss.HTTPGet, int64(expiry.Seconds()), oss.Process(process))
    return signedURL, err
}
```

**使用场景**：
- **头像URL**：`PresignedImageURL`（缩略图）
- **视频下载**：`PresignedURL`（原始文件）

## AutoMigrate数据库迁移

```go
// data.go:136-165（仅开发环境使用）
db.AutoMigrate(
    &models.UserRecord{},
    &models.AgentRecord{},
    &models.FileRecord{},
    &UserRefreshTokenRecord{},
    &UserOAuthRecord{},
)
```

**生产环境建议**：
- 使用数据库迁移工具（如 `golang-migrate/migrate`）
- 禁止AutoMigrate（避免运行时自动修改表结构）

## Data层设计要点总结

1. **Context必须传递**：`.WithContext(ctx)` 保证链路追踪、超时控制
2. **模型转换完整**：Data层负责URL签名、字段解密、可空字段处理
3. **事务通过Context传播**：`InTx` 注入事务DB到Context，Repo使用 `d.DB(ctx)` 自动获取
4. **批量查询避免N+1问题**：一次查询多记录，批量转换
5. **Redis键前缀隔离**：多租户环境使用不同前缀
6. **敏感字段加密存储**：API Key、密码使用AES加密（兼容存量明文降级）
7. **OpenTelemetry链路追踪**：GORM/Redis自动注入追踪信息

---

**延伸阅读**：
- [user-management/README.md](../user-management/README.md) - Repo接口实现示例
- [wire-dependency/README.md](../wire-dependency/README.md) - Data层ProviderSet声明