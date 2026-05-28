package data

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/go-kratos/kratos-layout/internal/biz"
	"github.com/go-kratos/kratos-layout/internal/data/models"

	"github.com/go-kratos/kratos/v2/log"
	"github.com/shopspring/decimal"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type userRepo struct {
	data   *Data
	signer *URLSigner
	log    *log.Helper
}

func NewUserRepo(data *Data, signer *URLSigner, logger log.Logger) biz.UserRepo {
	return &userRepo{data: data, signer: signer, log: log.NewHelper(logger)}
}

func (r *userRepo) FindByPhone(ctx context.Context, phone string) (*biz.User, error) {
	var m models.UserRecord
	if err := r.data.db.WithContext(ctx).Where("phone = ?", phone).First(&m).Error; err != nil {
		return nil, err
	}
	return r.toBizUser(ctx, &m)
}

func (r *userRepo) FindByEmail(ctx context.Context, email string) (*biz.User, error) {
	var m models.UserRecord
	if err := r.data.db.WithContext(ctx).Where("email = ?", email).First(&m).Error; err != nil {
		return nil, err
	}
	return r.toBizUser(ctx, &m)
}

func (r *userRepo) FindByID(ctx context.Context, id int64) (*biz.User, error) {
	var m models.UserRecord
	if err := r.data.db.WithContext(ctx).Preload("File").First(&m, id).Error; err != nil {
		return nil, err
	}
	return r.toBizUser(ctx, &m)
}

func (r *userRepo) Create(ctx context.Context, user *biz.User) (*biz.User, error) {
	m := &models.UserRecord{
		Email:        user.Email,
		Password:     user.Password,
		Nickname:     user.Nickname,
		AvatarFileID: user.AvatarFileID,
		Balance:      decimal.Zero,
		Status:       1,
		UserType:     1,
	}
	if user.Phone != "" {
		m.Phone = &user.Phone
	}
	if err := r.data.db.WithContext(ctx).Create(m).Error; err != nil {
		return nil, err
	}
	return r.toBizUser(ctx, m)
}

func (r *userRepo) toBizUser(ctx context.Context, m *models.UserRecord) (*biz.User, error) {
	var avatar, phone string
	if m.File != nil && m.File.FilePath != "" {
		signedURL, err := r.signer.SignImageURL(ctx, m.File.FilePath)
		if err != nil {
			return nil, err
		}
		avatar = signedURL
	}
	if m.Phone != nil {
		phone = *m.Phone
	}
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
		APIKey:              r.data.DecryptField(m.APIKey),
	}, nil
}

func (r *userRepo) UpdatePassword(ctx context.Context, id int64, hashedPassword string) error {
	return r.data.db.WithContext(ctx).Model(&models.UserRecord{}).Where("id = ?", id).Update("password", hashedPassword).Error
}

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

func (r *userRepo) UpdatePhone(ctx context.Context, id int64, phone string) error {
	return r.data.db.WithContext(ctx).Model(&models.UserRecord{}).Where("id = ?", id).Update("phone", phone).Error
}

func (r *userRepo) UpdateEmail(ctx context.Context, id int64, email string) error {
	return r.data.db.WithContext(ctx).Model(&models.UserRecord{}).Where("id = ?", id).Update("email", email).Error
}

func (r *userRepo) UpdateLoginMeta(ctx context.Context, id int64, loginAt time.Time, loginIP string) error {
	return r.data.db.WithContext(ctx).Model(&models.UserRecord{}).Where("id = ?", id).Updates(map[string]interface{}{
		"last_login_at": loginAt,
		"last_login_ip": loginIP,
	}).Error
}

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

func (r *userRepo) AddBalance(ctx context.Context, id int64, delta decimal.Decimal) error {
	return r.data.DB(ctx).Model(&models.UserRecord{}).
		Where("id = ?", id).
		Update("balance", gorm.Expr("balance + ?", delta)).Error
}

func (r *userRepo) UpdateAPIKey(ctx context.Context, id int64, apiKey string) error {
	encryptedKey, err := r.data.EncryptField(apiKey)
	if err != nil {
		return fmt.Errorf("encrypt api_key: %w", err)
	}
	return r.data.db.WithContext(ctx).Model(&models.UserRecord{}).Where("id = ?", id).Update("api_key", encryptedKey).Error
}

func (r *userRepo) DeductBalanceOnly(ctx context.Context, id int64, cost decimal.Decimal) error {
	result := r.data.DB(ctx).Model(&models.UserRecord{}).
		Where("id = ? AND balance >= ?", id, cost).
		Update("balance", gorm.Expr("balance - ?", cost))
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return fmt.Errorf("余额不足或用户不存在")
	}
	return nil
}

func (r *userRepo) IncrTotalSpentAndCallCount(ctx context.Context, id int64, amount decimal.Decimal, callCountDelta uint32) error {
	return r.data.DB(ctx).Model(&models.UserRecord{}).Where("id = ?", id).
		Updates(map[string]interface{}{
			"total_spent":      gorm.Expr("total_spent + ?", amount),
			"model_call_count": gorm.Expr("model_call_count + ?", callCountDelta),
		}).Error
}

func (r *userRepo) DeductBalanceAndStats(ctx context.Context, id int64, cost decimal.Decimal, callCountDelta uint32) error {
	result := r.data.DB(ctx).Model(&models.UserRecord{}).
		Where("id = ? AND balance >= ?", id, cost).
		Updates(map[string]interface{}{
			"balance":          gorm.Expr("balance - ?", cost),
			"total_spent":      gorm.Expr("total_spent + ?", cost),
			"model_call_count": gorm.Expr("model_call_count + ?", callCountDelta),
		})
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected == 0 {
		return fmt.Errorf("余额不足或用户不存在")
	}
	return nil
}
