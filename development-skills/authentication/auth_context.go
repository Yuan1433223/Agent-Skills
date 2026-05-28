package pkg

import (
	"context"

	kratosJwt "github.com/go-kratos/kratos/v2/middleware/auth/jwt"
)

func UserIDFromContext(ctx context.Context) (int64, bool) {
	claims, ok := kratosJwt.FromContext(ctx)
	if !ok {
		return 0, false
	}
	customClaims, ok := claims.(*Claims)
	if !ok {
		return 0, false
	}
	return customClaims.UserID, true
}
