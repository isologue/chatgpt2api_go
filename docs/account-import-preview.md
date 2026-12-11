# JSON 账号导入：预览与线路选择

入口：账号池 → 导入账号。选择 JSON 文件或粘贴内容后，使用后端正式导入解析器只读统计，不在浏览器整体读取大 JSON 文件。

## 默认线路与手动覆盖

- 文件可识别为 CPA / Codex JSON、Sub2API 或普通账号 JSON；支持数组、单账号、accounts / data 包装。
- 按现有规则读取每条账号的 route、type、client_id 等信息；均为 Codex 时选择框默认显示 Codex，均为 Web 时显示 Web，混合时显示“自动识别（保留各账号线路）”。没有线路标识时，普通 Token 导入仍默认 Web。
- 选择“Web”或“Codex”会统一覆盖本次新导入账号的线路标记；选择“自动识别”保留各账号识别结果。
- 手动覆盖不兑换凭据，不更改 AT/RT、Client ID 或套餐。原始数据仍按原规则保留。用不匹配线路的凭据调用上游可能失败。
- 现有重复身份仍遵循已有去重、关联记录保留规则，不静默覆盖号池中已有主账号的凭据或线路；需要改现有账号请在号池明确修改。

## 预览接口

`POST /admin/accounts/import/preview`

管理员会话或管理员 Bearer 验证。请求体直接提交待导入的原始 JSON，与正式导入一致，不添加包装。

```json
{
  "total": 3,
  "valid": 2,
  "invalid": 1,
  "routes": { "web": 1, "codex": 1 },
  "formats": { "Sub2API": 2 },
  "suggested_route": "auto",
  "errors": [{ "index": 3, "message": "缺少 access_token；当前导入不接受仅含 RT 的账号" }]
}
```

- 数量为文件内记录数量，不是最终新增数量；预览不查号池重复数据，也不远程检验令牌。
- 格式统计、线路统计仅计算可解析的账号；错误明细最多 20 条，index 从 1 开始。
- 整体 JSON 语法、包装不合法返回 400。超过 CORE_IMPORT_MAX_MIB 返回 413。
- 全部无效时不可开始导入；部分无效时允许继续，正式后台任务沿用逐条失败记录和有效账号导入行为。
- 文件经私有临时文件逐条解析，预览结束即删除，不写账号、任务或日志凭据，不占用正式导入任务的互斥标记。

## 正式提交

`POST /admin/accounts/import?group_id=ungrouped&route=web`

请求体仍为原始 JSON。

- `route=web` 或 `route=codex`：覆盖本批新账号线路。
- 不传 `route`，或 `route=auto`：沿用逐条自动识别。
- 其他 `route` 值返回 400，创建任务前拒绝。
- 此覆盖仅应用于管理员导入；不改变推送接口、OAuth 授权导入、CLI 的默认行为。

账密导入也有只读预览，见 [账号密码导入说明](account-password-login.md)。
