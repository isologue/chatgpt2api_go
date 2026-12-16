package core

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"strings"
	"time"
)

// 提前五分钟续期不等于 AT 已过期。只有明确的 exp 已到期才在无 RT 时本地停用；
// 不透明令牌、缺少 exp 或无法解析的令牌交由上游判断，避免把解析失败当成失效。
func tokenExpired(token string) bool {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	var claims map[string]any
	if json.Unmarshal(raw, &claims) != nil {
		return false
	}
	exp, ok := claims["exp"].(float64)
	return ok && exp <= float64(time.Now().Unix())
}

func (n *Native) ensureAccessToken(ctx context.Context, account Account) (Account, error) {
	if !tokenExpiring(account.AccessToken) {
		return account, nil
	}
	if strings.TrimSpace(account.RefreshToken) != "" {
		return n.refreshAccessToken(ctx, account)
	}
	if tokenExpired(account.AccessToken) {
		ae := RetryError("account_token_expired", "账号 AT 已过期且没有 RT，无法续期，请重新登录或更新凭据")
		ae.Invalidate = true
		return account, ae
	}
	return account, nil
}

// 明确的 AT 拒绝不能被 refresh_token_missing 覆盖；保留原错误码、原始响应与停用标记。
// 若其他在途流程已经更新 AT，直接重试新凭据，不重复续期或停用刚恢复的账号。
func (n *Native) recoverRejectedAccessToken(ctx context.Context, account Account, rejected error) (Account, error) {
	if current, ok := n.pool.Get(account.ID); ok {
		if current.AccessToken != account.AccessToken {
			return current, nil
		}
		account = current
	}
	noRefreshToken := func() (Account, error) {
		original := AsError(rejected)
		ae := *original
		ae.Invalidate = true
		const reason = "；该账号没有 RT，无法续期，请重新登录或更新凭据"
		if !strings.HasSuffix(ae.Message, reason) {
			ae.Message += reason
		}
		return account, &ae
	}
	if strings.TrimSpace(account.RefreshToken) == "" {
		return noRefreshToken()
	}
	refreshed, err := n.refreshAccessToken(ctx, account)
	if err != nil {
		if AsError(err).Code == "refresh_token_missing" {
			return noRefreshToken()
		}
		return account, err
	}
	if refreshed.AccessToken == account.AccessToken {
		return account, rejected
	}
	return refreshed, nil
}
