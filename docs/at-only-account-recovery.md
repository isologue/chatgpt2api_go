# 纯 AT 账号失效与续期规则

## 规则

| 情况 | 行为 |
| --- | --- |
| JWT `exp` 明确已到期、且无 RT | `account_token_expired`，系统停用账号 |
| 账号信息接口或生图链路明确拒绝 AT、且无 RT | 保留 `account_token_invalid`、原始响应和停用标记，追加无 RT 无法续期的说明 |
| AT 距到期不足 5 分钟、但仍未到期，且无 RT | 继续用当前 AT 请求上游，不因无法提前续期而停用 |
| 令牌不透明、缺少 `exp` 或本地无法解析，且无 RT | 不将解析失败视为确定过期，由上游判断 AT 是否可用 |
| 有 RT | 保留现有提前续期、单飞合并、凭据轮换与有限重试逻辑 |
| 手动「刷新 AT」但没有 RT | 管理任务提示 `refresh_token_missing`；该错误不重试、不扣分、不加冷却、不停用，也不证明 AT 无效 |
| 网络错误、403 拒绝访问、429 限流或上游 5xx | 保留现有对应错误分类与退避，不因没有 RT 额外判为凭据失效 |

Web 与 Codex 生图共用上述 AT 检查及明确拒绝后的处理。其他在途流程已更新 AT 时，旧 AT 的拒绝会改用最新凭据重试，不无谓地重复续期。

## 状态与日志

- 后台校验确认失效时由账号刷新流程记录并持久化停用状态；生成过程中确认失效时由现有账号释放流程记录、持久化并按配置有限切号。
- 停用后不再进入正常图片、文本/语音选号或热池、冷池、热池补充维护。重启加载后仍为停用，不会在冷却到期后自动假恢复。
- 上游原始错误响应继续按既有大小限制保存在调用尝试日志中；不再被本地「缺少 RT」错误覆盖。
- 手动停用的账号不自动启用。重新登录获取凭据仍需现有手动入口，本次未增加账密/2FA 自动恢复。
- 不批量改写升级前的账号状态；此前反复冷却的纯 AT 账号，会在后续实际校验或调用确认失效后按新规则处理。

## 验证

```powershell
go test ./internal/core -run 'TestATOnly|TestTokenExpired|TestManualRefreshMissingRT|TestRejectedATRecovery' -count=3
```

设置独立测试数据库的 `CORE_TEST_DATABASE_URL` 后执行 `TestPostgresATOnlyDisabledPersistenceAndManualRefreshIsolation`，验证真实调用入口、原始错误 JSONB 日志、停用持久化、重启加载和手动刷新 AT 的状态隔离。所有测试使用模拟上游，不调用真实账号。
