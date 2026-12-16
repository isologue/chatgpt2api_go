# 账号密码导入与后台登录

## 使用方法

管理页：**账号池 → 导入账号 → 账号密码导入**。支持单个账号表单和批量 JSON / TXT 文件或粘贴文本，选好 **Web / Codex 授权线路**及目标分组后提交。批量数据示例：

```json
[
  {
    "email": "you@example.com",
    "password": "your-account-password",
    "totp_secret": "JBSWY3DPEHPK3PXP",
    "route": "codex"
  }
]
```

TXT 支持卡密导出格式（UTF-8，可带 BOM，支持 Windows 换行）：

```text
卡密导出
账号----密码----AT
you@example.com----your-password----JBSWY3DPEHPK3PXP----附加值
other@example.com----another-password
```

前两行可省略。实际账号行按 `----` 分隔：邮箱、密码、可选的 2FA 长期密钥、其他附加列；这个导出文件的表头虽然写 AT，第三列实际按 2FA 长期密钥读取，不能把真正的 AT 当成 2FA 传入。密码原样保留，字段本身不能包含分隔符 `----`。未识别的账号行不会被静默跳过：任何行格式错误会返回行号和原因，整批不会开始登录。

TXT 每条记录的原始行、源文件名（上传文件时）、行号及第四列起的附加内容保存到 `source_record`，先随待登录凭据持久化，获取 AT/RT 后随账号完整保存；更新已有 Codex 账号时也会保留这些数据。附加列不猜测含义，不参与登录请求。管理列表不展示这些包含凭据的原始行。

`totp_secret` 可省略，支持 Base32 长期密钥或 `otpauth://totp/...` URI，仅支持 SHA1、6 位、30 秒的 TOTP。它不是当前的 6 位验证码。密码按原样使用，不去除两端空格。邮箱按小写归一化，同批不允许重复提交相同邮箱与线路；TXT 使用统一线路，因此不允许重复邮箱。

自动登录支持 Web 与 Codex 两条线路；不自动注册、重设密码或开通 MFA。需要额外邮箱验证码、手机号验证、补全资料、选择多个工作区等人工交互时，会停止并保留待验证记录。可补充正确的密码/2FA 后重新提交，或使用「授权添加账号」在浏览器中完成验证。

## 导入前解析预览

选择 JSON / TXT 文件或粘贴内容后，界面先调用只读预览接口，显示识别数量、有效/无效数量和按所选授权线路统计的账号数量。单账号表单也会先校验邮箱、密码和 2FA 格式。账密存在解析错误或无效账号时，不允许点击“后台登录并入池”。预览只校验格式，不代表上游密码正确或账号可用。

`POST /admin/accounts/password-login/preview` 使用与正式提交相同的 `accounts` / `accounts_text`、`route` 等 JSON 格式，返回统计，不创建账号、待登录记录或后台任务，不登录上游，也不占用登录任务通道。此接口仅允许管理员使用，不支持 `ids` 重试。TXT 格式错误按实际行号报告，JSON 数组的记录错误按第几条报告；错误明细最多 20 条，响应不含密码、TOTP、AT、RT 或原始行。

```json
{
  "total": 2,
  "valid": 2,
  "invalid": 0,
  "routes": { "web": 2, "codex": 0 },
  "formats": { "账号密码 JSON / TXT": 2 },
  "suggested_route": "web",
  "errors": []
}
```

切换文件、编辑内容或切换授权线路后会重新预览，旧请求返回的结果不会覆盖新内容。确认提交仍须通过服务端正式校验；关闭预览不影响号池数据。

## 等待额外验证的行为

遇到邮箱验证码、手机号验证等额外验证时，状态为 `waiting_verification`（等待额外验证）。本次自动登录立即结束，释放工作协程的并发名额及代理会话，不保持浏览器、验证码监听或长期登录连接，也不会自动循环重试；服务重启后也不自动重新登录。这些记录可以一直保留，只有少量数据库存储占用，不妨碍继续处理其他账号。

用户点击“重试”才重新尝试自动登录；点击“浏览器授权”并生成授权链接后才开始一轮新的浏览器授权，需要用户在自己的浏览器完成验证，并不是接着一个后台常驻浏览器继续。浏览器授权会话有独立的短期有效期，和长期保留的等待记录分开。

新账号尚未获取凭据时只存在登录记录里，还没有加入可用号池；已在号池的账号重新登录遇到验证，不会因此自动删除原账号。删除登录记录与删除号池账号是两个操作。

## 管理接口

所有下述接口均需要管理员会话或管理员 Bearer 密钥，普通调用密钥不可使用；仅支持 PostgreSQL 和真实上游模式。

### 创建后台登录任务

`POST /admin/accounts/password-login`

```json
{
  "accounts": [
    {"email":"you@example.com","password":"your-password","totp_secret":"JBSWY3DPEHPK3PXP"}
  ],
  "group_id": "ungrouped",
  "route": "web",
  "concurrency": 5,
  "timeout_seconds": 180
}
```

也可以用 `accounts_text` 提交整份 TXT 或 JSON 文本；与 `accounts`、`ids` 三选一，由后端统一解析。JSON 文本支持数组、`{"accounts":[...]}` 包装和单个账号对象。

```json
{
  "accounts_text": "卡密导出\n账号----密码----AT\nyou@example.com----your-password----JBSWY3DPEHPK3PXP----附加值",
  "source_filename": "export.txt",
  "group_id": "ungrouped",
  "route": "web",
  "concurrency": 5,
  "timeout_seconds": 180
}
```

### 授权线路与凭据

顶层 `route` 可选 `web` / `codex`，填写后统一覆盖本批 JSON / TXT 账号的线路；不填写则采用每项 `route`，每项也没有时仍默认 `codex`，保持之前请求的行为。管理页的线路选择会作为顶层 `route` 提交。

| 线路 | 授权入口 | 换取凭据 | Client ID | 回调地址 |
| --- | --- | --- | --- | --- |
| Web | `/api/accounts/authorize` | `/api/accounts/oauth/token`，JSON | `app_2SKx67EdpoN0G6j64rFvigXD` | `https://platform.openai.com/auth/callback` |
| Codex | `/oauth/authorize` | `/oauth/token`，Form URL Encoded | `app_EMoamEEZ73f0CkXaXp7hrann` | `http://localhost:1455/auth/callback` |

端点均使用 `https://auth.openai.com`。同一个账号的 AT、RT、ID Token 必须由本次所选线路同一次兑换取得；不先取网页 AT 再补一个 Codex RT。取得的真实 Client ID 随账号保存，后续 RT 刷新复用该 Client ID。缺少 AT/RT 或返回令牌的客户端标识不匹配时，不作为成功入池；不会访问回调地址，而是在本服务校验回调中的 code/state 并兑换。

同一身份已在号池、线路相同时替换凭据并保留分组、启停状态和统计；线路不同时返回 `login_route_conflict`，不静默覆盖另一条线路，已取得的凭据仍保留待处理。明确调整原账号线路后可重试保存。此功能不改变原有“一份身份主记录”的去重规则。

登录记录展示 Web / Codex 线路。使用 `ids` 重试固定保留记录原线路，不接受同时传 `route`；切换授权线路应重新提交账号密码。上游需要邮箱验证码、手机号或其他人工验证时，两条线路都记录为“等待额外验证”，不会自动尝试其他线路。

`group_id` 指定时统一覆盖本批账号的目标分组；未指定时读取每项的 `group_id`，缺省为未分组。分组必须存在且正常。已有同线路账号更新凭据时保留原分组及启用/停用状态。

`concurrency` 是本批同时登录的账号数，默认采用 `CORE_VERIFY_CONCURRENCY`，最多只创建账号数量所需的工作协程，没有额外写死的业务并发上限。同一时间只执行一个密码登录批次，与刷新额度、刷新 AT 的批次分开。较高并发会同时启动更多 SDK 子进程，消耗 CPU、内存和代理连接；它不改变图片生成并发。

`timeout_seconds` 是单个账号开始处理后的登录预算，默认 180 秒，不包含在本批队列中的等待。取得凭据后的持久化另有短保存预算，避免断开页面或登录超时导致已经取得的 RT 被丢弃。请求大小沿用 `CORE_IMPORT_MAX_MIB`。请求只接收一个 JSON 对象。

成功接纳返回 HTTP **202**：

```json
{
  "id": "job_example",
  "kind": "password_login",
  "status": "running",
  "total": 1,
  "processed": 0,
  "succeeded": 0,
  "failed": 0,
  "errors": []
}
```

示例省略了通用任务字段，如时间、导入计数等；实际沿用账号管理任务结构。响应不会包含密码、TOTP 或 Token。

关闭弹窗、刷新页面不会取消后台任务。通过现有 `GET /admin/jobs?scope=accounts` 或 `GET /admin/jobs/{id}` 查看进度；结果字段 `succeeded` 为登录入池成功数，`waiting` 为需要额外验证数（为零时可省略），`failed` 为失败数，`processed` 为已处理数。`completed` 表示本批处理完毕，仍需检查上述成功/等待/失败计数。错误明细最多 100 条。

### 通知置顶与进度

账号密码登录整批任务为 `running` 时，在通知中心置顶，并显示实时成功、等待验证和失败数量。后端在截取最近 20 条通知之前优先保留进行中的登录任务，因此大量账号推送不会将其挤出列表；刷新页面后仍生效，已读状态不影响置顶。

整批任务完成或中断后解除置顶，恢复按创建时间排序，可以被后续通知挤出最近 20 条。等待额外验证的单个账号已结束本次处理，不会导致整批已完成任务永久置顶。退出通知列表不删除任务；已打开的进度弹窗仍通过任务 ID 获取最终结果。

查询使用进行中登录的局部索引与普通时间索引，分别最多读取 20 条候选，仅对最多 40 条候选做最终排序，不对全部历史任务进行表达式排序。

### 查看登录记录

`GET /admin/accounts/password-login?before=<next_cursor>`

每页最多 50 条，按固定 ID 字典序游标分页；响应有 `items` 和 `next_cursor`。列表只返回邮箱、线路、分组、是否配置 2FA、阶段、状态、错误原因、关联账号及任务 ID、更新时间，**不返回密码、密钥或 Token**。

记录状态：

| 状态 | 含义 |
| --- | --- |
| pending | 等待工作协程处理 |
| running | 正在登录，stage 展示当前阶段 |
| credentials_ready | 已获取凭据，等待保存到号池 |
| succeeded | 凭据已入池 |
| waiting_verification | 需要额外人工验证或补充 TOTP |
| failed | 登录、SDK、网络或存储失败 |
| interrupted | 服务重启/停止中断，可重试 |

### 重试

同一 POST 接口改用已有记录 ID，与 `accounts`、`accounts_text` 互斥：

```json
{"ids":["login_00000000-0000-0000-0000-000000000001"],"concurrency":5,"timeout_seconds":180}
```

未取得 Token 时重新登录；已有凭据时直接重试入池，避免重复授权。对成功记录重试会返回 HTTP 409；需要重新登录已成功账号时，重新提交该账号的邮箱/密码。重新提交尚未完成入池的记录会保留已取得的凭据，优先完成保存。

### 删除记录

`DELETE /admin/accounts/password-login/{id}`

删除该登录记录及它的凭据恢复副本，**不会删除已经加入号池的账号**。密码登录批次执行期间暂不允许删除记录，避免与凭据保存冲突。

## 凭据保存及恢复

成功后保存 AT、RT、ID Token、OAuth client_id、邮箱、指纹、账号密码和可选 TOTP。新身份加入号池；同一身份已在 Codex 线路时更新主凭据，保留分组、手动启停、额度与统计；同一身份归属 Web 线路时明确拒绝覆盖。旧的在途额度查询和旧登录结果不会回写覆盖较新的 AT/RT。

输入和已取得的凭据存入 PostgreSQL 的独立待登录表。当前与项目原有凭据存储一致，**没有新增 AES 加密层**，不要将外部系统的 AES 密文当作真实登录密码或 TOTP 密钥提交。完整账号导出仍可能包含这些敏感字段。

先保存已取得的凭据，再执行入池。如果数据库暂时无法写入，尝试在图片持久卷的私有 `.login-recovery` 目录原子写入 0600 权限的恢复文件。下一次重试优先读取，不重复登录。成功入池或删除记录后删除该副本；该目录不会通过图片接口公开。数据库与恢复卷同时不可写时无法保证保存，任务会明确报错。恢复文件需和数据库一并纳入备份/访问控制。

重启后不自动重试密码登录：原执行中记录转为已中断，已有凭据的记录保留为待保存，可从登录记录手动重试。热池/冷池维护仍沿用原有 AT/RT 逻辑，不会自动使用密码登录，也不会改变生图热路径。

## 运行依赖与验证范围

发布镜像包含 Node.js 和 `third_party/login-sentinel/runner.cjs`。本地源码运行需可执行 `node`，可通过 `CORE_LOGIN_SENTINEL_RUNNER` 指定执行器路径。执行器为独立进程，使用参考项目的 AGPL-3.0 许可，源码、许可证和来源说明保留在该目录及镜像中。

SDK 从上游运行时获取，执行器只接收浏览器画像、设备 ID 和 Sentinel challenge，不接收邮箱密码、TOTP、OAuth code、AT/RT，也不继承管理员密钥和数据库密码等应用环境变量。SDK 子进程具有超时和输出大小限制。上游验证协议变动、验证码和登录风控仍可能导致需要浏览器授权。

登录链路沿用项目当前代理配置，一个登录过程固定同一代理会话；不会把密码提交给任意跳转地址，也不会访问 localhost OAuth 回调。回调校验 state 并用本次 PKCE verifier 兑换凭据。

仓库新增模拟上游协议测试及临时 PostgreSQL 持久化/恢复测试。没有真实账号凭据时，这些验证不能代替真实上游登录验收。
