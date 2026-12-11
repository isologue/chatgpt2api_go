# 账号批量管理

账号池勾选本页或跨页账号，也可点击「选择全部筛选结果」，再选择：

- **修改线路/套餐**：两项分别可选「保持不变」，至少修改一项。线路为 Web / Codex；套餐为 free / plus / pro / team / enterprise。
- **启用所选 / 停用所选**：弹窗确认后提交后台任务。

三种操作均保留账号凭据、扩展字段、分组、调用记录等其他数据；修改线路不会转换 Token，修改套餐只是管理标签，不会改变上游真实订阅。

停用后不再分配新请求，不强制中断已持有该账号槽位的请求。管理停用标记持久化，旧请求完成或额度刷新不能重新启用；手动启用会清除该停用标记，但不会清除真实冷却、限流、零额度等限制，之后的真实上游失效仍可停用账号。

## 性能与后台任务

- 全部筛选支持搜索、状态、分组、线路、套餐、导入时间范围。
- 一次数据库查询固定待操作账号 ID，暂存私有临时文件；再每 200 个批量更新，避免自身修改筛选字段导致遗漏或重复处理。
- 显式 ID 最多 10000 个；更大范围使用全部筛选结果，无此数量限制。
- 不会逐账号调用远程接口，更新数据库后同步内存调度索引。
- 返回 `202` 后关闭弹窗不影响任务；通知中心和任务详情显示处理总数、成功数、失败数及最多 100 条失败详情。
- 重复 ID 去重；执行时已不存在的账号计为失败。同类启停任务并行提交返回 `429`。
- 失败或服务重启不回滚已完成批次；任务标记失败，可检查结果后重新提交。临时选择文件在正常完成或退出时清理；强制杀死进程无法保证清理系统临时文件。

## 管理 API

以下接口需要管理员认证，与单账号管理相同，不接受普通调用密钥。

### 批量修改线路 / 套餐

`POST /admin/accounts/routing`

```json
{"ids":["account-a","account-b"],"target_route":"web","target_plan":"plus"}
```

`target_route`、`target_plan` 可以只传一项；省略的一项保持不变。

### 批量启用 / 停用

`POST /admin/accounts/enabled`

```json
{"ids":["account-a","account-b"],"enabled":false}
```

全部筛选结果示例：

```json
{
  "all_matching": true,
  "q": "example.com",
  "status": "disabled",
  "group_id": "ungrouped",
  "route": "codex",
  "plan": "free",
  "imported_from": "2026-12-01",
  "imported_to": "2026-12-08",
  "enabled": true
}
```

`ids` 和 `all_matching` 二选一；`enabled` 必须是 JSON 布尔值。
筛选字段是原账号条件，不能当作目标字段。导入日期按北京时间自然日、包含结束日期。

### 任务查询

`GET /admin/jobs/{job_id}` 查询任务；`GET /admin/jobs?scope=accounts` 返回近期账号管理任务。
任务类型分别是 `routing`、`enable`、`disable`，复用现有 `total`、`processed`、`succeeded`、`failed`、`errors`、`message` 字段。
