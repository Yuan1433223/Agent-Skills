package pkg

import (
	"crypto/rand"
	"encoding/hex"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

const (
	AccessTokenExpiry  = 7 * 24 * time.Hour  // Access Token 有效期 7 天
	RefreshTokenExpiry = 14 * 24 * time.Hour // Refresh Token 有效期 14 天
)

var JwtSecret = []byte("ai-apply-portal-secret-key") // 仅作为兜底默认值

// InitJwtSecret 用配置文件中的密钥覆盖默认值
func InitJwtSecret(secret string) {
	if secret != "" {
		JwtSecret = []byte(secret)
	}
}

type Claims struct {
	UserID int64 `json:"user_id"`
	jwt.RegisteredClaims
}

// GenerateAccessToken 生成 JWT 访问令牌，返回 token 字符串和过期时间戳
func GenerateAccessToken(userID int64) (string, int64, error) {
	expiresAt := time.Now().Add(AccessTokenExpiry)
	claims := Claims{
		UserID: userID,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(expiresAt),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	tokenStr, err := token.SignedString(JwtSecret)
	return tokenStr, expiresAt.Unix(), err
}

// GenerateRefreshToken 生成随机 refresh token（非 JWT，存数据库）
func GenerateRefreshToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}
