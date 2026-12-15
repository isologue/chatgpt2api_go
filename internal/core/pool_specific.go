package core

import (
	"strings"
	"time"
)

// 指定账号为 O(1) 查找，不扫描或重排整个号池；槽位与正常请求共享。
func (p *Pool) acquireSpecific(exclude map[string]bool, selector AccountSelector, image, paid bool) (Account, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if exclude[selector.AccountID] || p.specificAccountErrorLocked(selector, image) != nil {
		return Account{}, false
	}
	e := p.all[selector.AccountID]
	if paid && !e.paid {
		return Account{}, false
	}
	p.detach(e)
	if image && e.a.Quota != nil && *e.a.Quota <= 0 && !e.a.QuotaResetAt.After(time.Now()) {
		e.a.Quota = nil
	}
	e.used++
	p.used++
	e.a.LastUsedAt = time.Now()
	if image {
		p.setHot(e, true, e.a.LastUsedAt)
	}
	e.a.Revision = max(e.a.Revision+1, time.Now().UnixNano())
	account := p.accountGroupSnapshot(e.a)
	p.enqueue(e)
	return account, true
}

func (p *Pool) specificAccountError(selector AccountSelector, image bool) *APIError {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.specificAccountErrorLocked(selector, image)
}

func (p *Pool) specificAcquireError(selector AccountSelector, image bool) *APIError {
	if ae := p.specificAccountError(selector, image); ae != nil {
		return ae
	}
	// 选号失败后、读取错误原因前可能恰好释放了槽位，仍必须返回一次明确失败。
	return Err(409, "account_state_changed", "该账号状态刚发生变化，请重新测试")
}

func (p *Pool) specificAccountErrorLocked(selector AccountSelector, image bool) *APIError {
	e := p.all[selector.AccountID]
	if e == nil || e.deleted {
		return Err(404, "account_not_found", "指定账号不存在或已删除")
	}
	if !e.a.Enabled {
		return Err(409, "account_disabled", "该账号已停用，请先启用后再测试")
	}
	if !selector.allows(e.a) {
		return Err(409, "account_route_mismatch", "该账号当前线路或分组不支持此测试")
	}
	if image && e.a.Quota != nil && *e.a.Quota <= 0 && (e.a.QuotaResetAt.IsZero() || e.a.QuotaResetAt.After(time.Now())) {
		return Err(409, "account_quota_exhausted", "该账号图片额度已耗尽，请等待恢复或刷新额度后再测试")
	}
	available := textAvailable(e.a)
	if image {
		available = imageAvailable(e.a)
	}
	if available.After(time.Now()) {
		return Err(409, "account_cooling", "该账号正在冷却、限流或刷新退避中，可重试时间："+available.Format(time.RFC3339))
	}
	if e.used >= p.slots {
		return Err(429, "account_slots_full", "该账号的调用槽位已占满，请稍后再测试")
	}
	if strings.TrimSpace(e.a.AccessToken) == "" && strings.TrimSpace(e.a.RefreshToken) == "" {
		return Err(409, "account_credentials_missing", "该账号尚无可用凭据，请先完成登录或刷新 AT")
	}
	return nil
}
