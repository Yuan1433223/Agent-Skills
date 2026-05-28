package data

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aliyun/aliyun-oss-go-sdk/oss"
	"github.com/go-kratos/kratos-layout/internal/biz"
	"github.com/go-kratos/kratos-layout/internal/conf"
	"github.com/go-kratos/kratos-layout/internal/data/models"
	"github.com/go-kratos/kratos-layout/internal/pkg"
	"github.com/redis/go-redis/extra/redisotel/v9"
	"github.com/redis/go-redis/v9"
	"github.com/uptrace/opentelemetry-go-extra/otelgorm"

	"github.com/go-kratos/kratos/v2/log"
	"github.com/google/wire"
	"gorm.io/driver/mysql"
	"gorm.io/gorm"
)

var ProviderSet = wire.NewSet(
	NewData,
	NewTransaction,
	NewGreeterRepo,
	NewUserRepo,
	NewUserAuthRepo,
	NewAgentRepo,
	NewModelRepo,
	NewStorageRepo,
	NewFileRepo,
	NewModelGroupChannelRepo,
	NewModelParameterRepo,
	NewModelParameterOptionRepo,
	NewSystemConfigRepo,
	NewConversationRepo,
	NewMessageRepo,
	NewTaskRepo,
	NewTaskResultRepo,
	NewLLMClient,
	NewProjectAssetRepo,
	NewAgentProjectRepo,
	NewProjectChapterRepo,
	NewChapterStoryboardRepo,
	NewStoryboardVideoRepo,
	NewDramaAI,
	NewRedisStore,
	NewSmsSender,
	NewWeChatClient,
	NewSendCloudClient,
	NewDatacenterClient,
	NewDatacenterAPIClient,
	NewFileUploadConfig,
	NewRoleRepo,
	NewAIVideoClient,
	NewMultiConversationRepo,
	NewMultiMessageRepo,
	NewStoryboardGenerator,
	NewUsageRecordRepo,
	NewDramaStyleRepo,
	NewUserWorkRepo,
	NewAccountTransactionRepo,
	NewRechargeOrderRepo,
	NewOpenClawInstanceRepo,
	NewInstanceSpecRepo,
	NewOpenClawSkillRepo,
	NewOpenClawProviderRepo,
	NewOpenClawCronJobRepo,
	NewOpenClawChannelRepo,
	NewOpenClawEscChannelRepo,
	NewAnnouncementRepo,
	NewURLSigner,
)

type Data struct {
	db             *gorm.DB
	rdb            *redis.Client
	redisKeyPrefix string
	ossBucket      *oss.Bucket
	s3Cfg          *conf.Data_S3
	encryptKey     string // 数据库敏感字段 AES 加解密密钥
}

type ctxTxKey struct{}

// DB 返回当前上下文中的数据库实例，如果有事务则返回事务 db
func (d *Data) DB(ctx context.Context) *gorm.DB {
	if tx, ok := ctx.Value(ctxTxKey{}).(*gorm.DB); ok {
		return tx
	}
	return d.db.WithContext(ctx)
}

// InTx 在事务中执行 fn，fn 内通过 d.DB(ctx) 自动获取事务连接
func (d *Data) InTx(ctx context.Context, fn func(ctx context.Context) error) error {
	return d.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		txCtx := context.WithValue(ctx, ctxTxKey{}, tx)
		return fn(txCtx)
	})
}

// NewTransaction 提供 biz.Transaction 接口实现
func NewTransaction(d *Data) biz.Transaction {
	return d
}

func NewData(c *conf.Data) (*Data, func(), error) {
	if c.EncryptKey == "" {
		return nil, nil, fmt.Errorf("missing required config: data.encrypt_key must be set")
	}
	db, err := gorm.Open(mysql.Open(c.Database.Source), &gorm.Config{
		DisableForeignKeyConstraintWhenMigrating: true,
	})
	if err != nil {
		return nil, nil, err
	}

	// 配置连接池：防止连接饥饿导致大面积 context deadline exceeded
	sqlDB, err := db.DB()
	if err != nil {
		return nil, nil, fmt.Errorf("get sql.DB failed: %w", err)
	}
	sqlDB.SetMaxOpenConns(50)                  // 最大打开连接数
	sqlDB.SetMaxIdleConns(10)                  // 最大空闲连接数（默认2太少）
	sqlDB.SetConnMaxLifetime(time.Hour)        // 连接最大存活时间，防止 MySQL 服务端关闭空闲连接
	sqlDB.SetConnMaxIdleTime(10 * time.Minute) // 空闲连接最大存活时间

	// GORM OpenTelemetry 链路追踪
	if err := db.Use(otelgorm.NewPlugin()); err != nil {
		log.Warnf("failed to register otelgorm plugin: %v", err)
	}

	// AutoMigrate
	if err := db.AutoMigrate(
		&models.UserRecord{},
		&models.ModelParameterOptionRecord{},
		&models.OpenClawInstanceRecord{},
		&models.OpenClawEscChannelRecord{},
		//&models.InstanceSpecRecord{},
		//&models.OpenClawCronJobRecord{},
		//&models.OpenClawProviderRecord{},
		//&models.OpenClawSkillRecord{},
		&UserRefreshTokenRecord{},
		&UserOAuthRecord{},
		&models.RechargeOrderRecord{},
		&models.AccountTransactionRecord{},
		// 	&models.FileRecord{},
		// 	&models.AIModelRecord{},
		// 	&models.ModelGroupRecord{},
		// 	&models.ModelChannelRecord{},
		// 	&models.ModelParameterRecord{},
		// 	&models.SystemConfigRecord{},
		// 	&models.RoleRecord{},
		// 	&models.MessageRecord{},
		// 	&models.TaskRecord{},
		// 	&models.AccountTransactionRecord{},
		// 	&models.ConversationRecord{},
		// 	&models.SmsRecord{},
		// 	&models.MultiConversationRecord{},
		// 	&models.MultiMessageRecord{},
	); err != nil {
		return nil, nil, err
	}

	d := &Data{db: db, encryptKey: c.EncryptKey}

	// 填充测试数据（仅在表为空时插入）
	//seedData(db)

	if c.Redis != nil && c.Redis.Url != "" {
		opt, err := redis.ParseURL(c.Redis.Url)
		if err != nil {
			log.Warnf("redis url parse failed, redis disabled: %v", err)
		} else {
			opt.DB = int(c.Redis.Db)
			if c.Redis.ReadTimeout != nil {
				opt.ReadTimeout = c.Redis.ReadTimeout.AsDuration()
			}
			if c.Redis.WriteTimeout != nil {
				opt.WriteTimeout = c.Redis.WriteTimeout.AsDuration()
			}
			rdb := redis.NewClient(opt)
			// Redis OpenTelemetry 链路追踪
			if err := redisotel.InstrumentTracing(rdb); err != nil {
				log.Warnf("failed to instrument redis tracing: %v", err)
				return nil, nil, err
			}
			if err := rdb.Ping(context.Background()).Err(); err != nil {
				log.Warnf("redis connect failed, token blacklist disabled: %v", err)
				return nil, nil, err
			} else {
				d.rdb = rdb
				d.redisKeyPrefix = c.Redis.KeyPrefix
			}
		}
	}

	if c.S3 != nil && c.S3.Endpoint != "" {
		scheme := "http"
		if c.S3.UseSsl {
			scheme = "https"
		}

		// 原始 endpoint 客户端：用于上传/删除等操作
		endpoint := fmt.Sprintf("%s://%s", scheme, c.S3.Endpoint)
		client, err := oss.New(endpoint, c.S3.AccessKey, c.S3.SecretKey,
			oss.AuthVersion(oss.AuthV4),
			oss.Region(c.S3.Region),
		)
		if err != nil {
			return nil, nil, fmt.Errorf("create oss client: %w", err)
		}
		bucket, err := client.Bucket(c.S3.Bucket)
		if err != nil {
			return nil, nil, fmt.Errorf("get oss bucket: %w", err)
		}
		d.ossBucket = bucket
		d.s3Cfg = c.S3
	}

	cleanup := func() {
		log.Info("closing the data resources")
		if d.rdb != nil {
			d.rdb.Close()
		}
		if sqlDB, err := db.DB(); err == nil {
			sqlDB.Close()
		}
	}
	return d, cleanup, nil
}

// EncryptField 使用 AES 加密明文字段，key 或明文为空时原样返回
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

// DecryptField 使用 AES 解密字段，解密失败时降级返回原文（兼容存量明文数据）
func (d *Data) DecryptField(ciphertext string) string {
	if d.encryptKey == "" || ciphertext == "" {
		return ciphertext
	}
	plaintext, err := pkg.AESDecryptECB(ciphertext, []byte(d.encryptKey))
	if err != nil {
		return ciphertext // 降级：旧数据可能是明文
	}
	return plaintext
}

// ensureMySQLCharset 确保 MySQL DSN 包含 charset=utf8mb4 参数。
// 如果 DSN 中已包含 charset 参数则不修改，否则自动追加。
func ensureMySQLCharset(dsn string) string {
	if strings.Contains(dsn, "charset=") {
		return dsn
	}
	if strings.Contains(dsn, "?") {
		return dsn + "&charset=utf8mb4"
	}
	return dsn + "?charset=utf8mb4"
}
