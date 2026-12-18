package core

import "context"

// 保存状态不等于有效性或可解密性；与账号列表的密码 / 2FA 两列共用判定。
const accountHasPasswordSQL = `COALESCE(
 (jsonb_typeof(data->'password')='string' AND btrim(data->>'password',E' \t\r\n')<>'') OR
 (jsonb_typeof(data->'extra'->'password')='string' AND btrim(data->'extra'->>'password',E' \t\r\n')<>'') OR
 (jsonb_typeof(data->'password_enc')='string' AND btrim(data->>'password_enc',E' \t\r\n')<>''),false)`
const accountHasTOTPSQL = `COALESCE(
 (jsonb_typeof(data->'totp_secret')='string' AND btrim(data->>'totp_secret',E' \t\r\n')<>'') OR
 (jsonb_typeof(data->'extra'->'totp_secret')='string' AND btrim(data->'extra'->>'totp_secret',E' \t\r\n')<>'') OR
 (jsonb_typeof(data->'totp_secret_enc')='string' AND btrim(data->>'totp_secret_enc',E' \t\r\n')<>''),false)`
const accountCompleteCredentialsSQL = `(COALESCE(
 jsonb_typeof(data->'email')='string' AND btrim(data->>'email',E' \t\r\n')<>'',false)
 AND ` + accountHasPasswordSQL + ` AND ` + accountHasTOTPSQL + `)`

// 只投影布尔值，不读取完整密码或密钥，不从原始导入/关联记录推断凭据。
const consoleAccountCredentialsSQL = `jsonb_build_object('has_password',` + accountHasPasswordSQL + `,'has_totp',` + accountHasTOTPSQL + `)`

type accountCredentialFilter struct {
	CredentialsComplete string `json:"credentials_complete"`
}

func (f accountCredentialFilter) validate() error {
	switch f.CredentialsComplete {
	case "", "true", "false":
		return nil
	default:
		return Err(400, "invalid_credentials_filter", "账密与 2FA 完整性筛选仅支持 true 或 false，留空表示全部")
	}
}

type accountCredentialFilterKey struct{}

func withAccountCredentials(ctx context.Context, value string) context.Context {
	return context.WithValue(ctx, accountCredentialFilterKey{}, value)
}

func selectedAccountCredentials(ctx context.Context) string {
	value, _ := ctx.Value(accountCredentialFilterKey{}).(string)
	return value
}

func accountCredentialsSQL(value string) string {
	switch value {
	case "":
		return ""
	case "true", "false":
		return " AND " + accountCompleteCredentialsSQL + "=" + value
	default:
		// 接口已校验；内部调用若传入无效条件，也不能降级为操作全部账号。
		return " AND false"
	}
}
