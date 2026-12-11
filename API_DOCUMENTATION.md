# API 接口文档

## 项目概览

本项目是基于 Go + Gin + GORM + PostgreSQL + Redis 的多租户管理系统后端 API。

**技术栈：**
- `Golang` - 后端编程语言
- `Gin` - Web 框架
- `GORM` - ORM 框架
- `PostgreSQL` - 主数据库
- `Redis` - 缓存和会话存储
- `JWT` - 身份认证
- `Zap` - 日志记录

**服务地址：** `http://localhost:{port}`

**API 版本：** `v1`

**基础路径：** `/api/v1`（公共接口分组 `/open`，业务接口统一在 `/private/admin` 之下）

## 通用说明

### 后台补传实名认证照片

- `POST /private/admin/platform/customer/verification/material` 沿用后台客户管理的管理员权限，使用 `multipart/form-data`，字段为 `id`（客户ID）、`kind`（`front` / `back` / `face`）、`file`。后台不再展示授权勾选，也不要求 `consent` 字段；移动端本人正脸采集的授权确认规则不变。
- 身份证仅接受真实可解码的JPEG/PNG，单张不超过8MB、最长边12000像素、总像素2400万；正脸沿用不超过2MB、单边160～4096像素且总像素1200万的限制，重编码为JPEG，不代表活体或人证比对。
- 成功返回更新后的客户对象及认证照片预览，不返回私有磁盘路径。每次上传独立保存，将 `verified` 重置为2，清空审核备注及旧核验编号；正脸另记录接收时间。失败不替换已有引用，新文件记录保存失败时清理新文件。旧文件不随替换即时删除，以免破坏并发读取；认证目录须统一备份、受控维护，不能静态公开。
- `PUT /private/admin/platform/customer/verification/review` 新增可选布尔字段 `require_materials`。新窗口提交 `{id, verified:1, remark, require_materials:true}` 时，服务端必须验证三张文件可用及正脸有效，原子写入时核对材料引用，变更或缺失返回前置条件错误。不传此字段的原有单个/批量人工审核规则不变。
- 前端在三张齐全且本次至少上传成功一张后显示“提交并通过审核”，不会因上传成功而自动审核。无新增数据库字段。

### 移动端盘前收盘参考

北京时间09:15前，移动端证券详情、`/open/mobile/trade/positions` 和
`/open/mobile/trade/position-valuations` 的只读估值可返回
`close_reference_date`（格式 `YYYY-MM-DD`），表示使用上一交易日的收盘参考。
该字段位于证券详情或估值对象中；`last_price` / `current_price` 为参考价，
`quote_at` 保留数据源原始时间，不伪造为今日成交时间。
仅有昨收字段时，详情的 `snapshot_validated` 仍为 `false`，不能作为完整今日快照。

前端须标明日期及“非实时”，不拼接今日开高低、涨幅和分时图，不将参考价用于成交。
09:15起停止专用兜底；港股及成交、保证金风控接口不使用此兜底。
上一交易日复用现有A股交收日历（当前维护2026年）；未知日期或缺少有效收盘数据时仍明确报错，
不任意沿用更早价格。来源、代码、价格有效性及原始日期须校验。

### A股集合竞价展示参考

工作日北京时间09:15–09:30，证券详情可返回 `auction_reference=true` 和
`snapshot_validated=false`。此时 `last_price` 为腾讯当日竞价参考价，
`prev_close`、`change_rate` 及 `quote_at` 来自同一条经代码、时效及数值一致性检查的报价；
`open`、`high`、`low`、`volume`、`amount` 为0，表示尚未形成正式成交数据。

前端需标明“集合竞价参考（非正式成交）”，开高低显示 `--`，不拼接旧分时或独立价格，
不以参考价开启成交；历史日周月K线可独立查看。09:30后不再使用此参考规则，
正常完整快照返回后恢复原展示。港股及成交、风控接口不使用此展示分支，无需数据库迁移。

### 后台持仓与资金联动

后台新增A股持仓（包括合并到已有持仓）按填写的每股成本和股数计算完整成交额，
固定5倍融资，本次本金＝完整成交额÷5。保存时从人民币可用余额扣除本次本金及
与手机端相同配置的买入费用，自动生成一笔买入成交记录和一笔含本金、费用的资金流水。
买入成交时间采用填写的买入时间；实际余额扣款和资金流水生成发生在本次保存时。
新生成的买入成交备注和资金流水类型统一为“买入成交”，客户可见内容不标记后台来源，
也不伪称移动端下单；操作来源和管理员ID仅写入服务端内部日志。已有历史记录不自动改写。
余额不足、费用配置读取失败或任一写入失败，全部回滚，不留下单边账务。

后台手动强平保留现有交收检查及撤销待成交卖单逻辑，返还持仓担保金并结算实际盈亏，
扣除正常卖出费用，原子保存卖出成交、已实现净盈亏及资金流水；重复强平不重复入账。
新生成的卖出成交备注和资金流水类型统一为“卖出成交”，客户可见备注使用“卖出”而非后台强平来源说明。
港股手动强平仅联动港币余额，自动风险任务不变。

普通编辑仍不自动扣退款，不生成客户成交或流水、不改写既有成交备注；调整来源仅保留在服务端日志，
交收核对审计仍独立保存。已有历史手工持仓不自动补扣、也不补生成历史成交。
历史本金未扣的账户须单独核账，避免后续平仓额外返还本金。无需数据库迁移，
需更新后端和后台页面，不能只部署移动端。

### 已删除账号与恢复

客户管理权限下新增以下接口：

- `GET /api/v1/private/admin/platform/customer/deleted`：仅返回已软删除账号，
  支持 `phone`、`name` 模糊筛选及 `page`、`pageSize` 分页，每页1至100条。
  返回用户ID、姓名、手机号、分组、各币种可用和冻结余额、策略金及秒级 `deleted_at`；
  不返回密码、银行卡及认证材料。
- `POST /api/v1/private/admin/platform/customer/restore`：请求 `{"id":123}`，
  仅恢复已删除账号，保留原状态、认证、资金、持仓及关联记录，不自动启用被禁用账号。
- `DELETE /api/v1/private/admin/platform/customer/purge`：
  请求 `{"id":123,"confirm_phone":"账号手机号"}`，仅对已软删除账号执行不可恢复的主资料物理删除，
  必须核对手机号。不再检查可用余额、冻结资金、策略金、欠款、持仓或待处理业务，
  确认后直接移除账号主资料；不会自动平仓、撤单、退款或结算。

原删除接口仍为软删除，记录保留并移入“用户管理 → 已删除账号”独立页面。
删除和恢复均递增登录会话版本，恢复后旧登录凭证不会重新生效，客户须重新登录。
删除、恢复、彻底删除都在客户行锁及同一事务下保存 `customer_account_actions` 操作审计；
审计失败则操作回滚。正常账号不能直接彻底删除。

彻底删除不级联清理资金流水、交易、交收/余额修正审计及其他关联业务记录，
也不删除外部存储的认证照片、视频或备份；移除账号主资料后，不再能通过账号详情访问这些资料。
历史记录保留原客户ID，姓名或手机号关联展示可能为空；手机号可用于创建新的不同ID账号，
不会继承旧账。不将旧记录的 `customer_id` 清空、改为0或转移给新账号；
待处理业务仍保留原状态，失去账号资料关联后须人工核对处理。
客户资料及关联文件的保留/清理应另行按备份与合规流程处理。

部署需同时更新后端、后台，运行现有迁移创建审计表并同步“已删除账号”菜单；
已有软删除账号会自动出现在列表中，无需批量处理数据。不修改移动端，无自动彻底删除任务。

### 后台余额修正（无客户流水）

`POST /api/v1/private/admin/platform/customer/balance-correction` 沿用客户管理的后台超级管理员权限。
请求包含 `id`（客户ID）、`request_id`（非空唯一请求编号，最长64字节）、
`currency`（`CNY` 或 `HKD`）、`amount`（带正负号的非零金额，最多两位小数）、
`reason`（必填修正原因，最多500字）。

正数增加、负数减少指定币种的当前可用余额，返回后台审计记录中的
`balance_before`、`balance_after`、`amount` 等字段。资金账户锁定、余额不足或精度异常会明确拒绝。
客户行锁保证与买卖等余额变动串行；相同请求编号、管理员及内容重试返回原结果，
不能用同一编号提交不同修正。客户端重试须保留原编号，不得自动生成新编号再次扣款。

余额与 `customer_balance_corrections` 后台专用审计同事务保存，不生成
`customer_fund_records`、成交记录或客户通知，也不调整冻结资金、持仓、累计盈利及亏损。
此审计未注册到客户侧接口；余额及总资产数值仍会在客户正常刷新后变化，不代表余额对客户不可见。
原“手动入账”仍生成客户资金流水，不受影响。部署需运行现有迁移创建审计表，并更新后端与后台。

### 后台冻结金额修复（无客户流水）

`POST /api/v1/private/admin/platform/customer/frozen-balance-repair` 沿用客户管理的后台超级管理员权限。
请求包含 `id`（客户ID）、`request_id`（非空唯一编号，最长64字节）、
`currency`（`CNY` 或 `HKD`）、`reason`（必填核账原因，最多500字），不接受客户端指定释放金额。

按币种检查该客户是否存在待成交挂单（包括买入和卖出）、待审核提现或未释放卖出交收冻结；
软删除的待处理记录也参与检查，币种不明的待审核提现会阻止两个币种的修复。
任一条件不满足即明确拒绝，不部分解冻，不自动撤单或审核提现。
已成交/撤销挂单、已处理提现及正常持仓不阻止修复；另一币种的明确归属业务不阻止本币种修复。

仅在没有上述待处理业务且冻结金额大于零时，将该币种全部冻结金额加入可用余额并将冻结金额置零，
该币种可用与冻结合计、总资产及另一币种资金保持不变。
资金账户锁定、精度或数值异常、释放后余额为负或超出精确计算范围时拒绝。
返回 `amount`、`balance_before`、`balance_after`、`frozen_before`、`frozen_after` 及后台审计ID。
相同编号、管理员及请求内容重试返回原结果，不重复释放；冲突内容拒绝。

客户行锁覆盖实时检查与资金更新，挂单、手机及后台提现创建使用同一客户锁串行；
资金转移与 `customer_frozen_balance_repairs` 私有审计同事务保存，任意失败全部回滚。
不生成客户资金流水、成交或通知，不改变持仓、订单、提现状态或累计盈亏。
客户列表/详情新增返回 `hkd_frozen_balance`，后台“用户列表 → 更多 → 修复冻结金额”支持选择币种、
查看当前及预计金额、填写原因及二次确认，最终以提交时实时检查为准。
部署需同时更新后端与后台，并执行现有数据库迁移创建审计表；不会自动批量修复历史账号。

### 提现申请及卖出交收冻结

手机提现及后台新建提现在客户行锁及同一事务内，将申请金额从对应币种可用转入冻结，
并保存提现单 `frozen_amount`。审核通过只扣冻结，失败原额退回可用；任意写入失败整体回滚。
旧提现单该字段为零时保留原审核逻辑，不自动补冻历史申请。

系统设置 `recharge.saleFundsReleaseMode` 必须为 `anytime`（随时、卖出净回款立即可用）、
`weekdays`（下一周一至周五00:00、不排除节假日）或 `calendar`（下一市场交易日00:00、跳过对应市场休市日），均按北京时间。
非随时模式将A股/港股卖出正净回款（释放担保金＋净盈亏）计入对应币种冻结。港股半日市算交易日。
仅控制卖出资金，不改变提现申请时段、日期限制或股数可卖规则。非法枚举、空值及非字符串设置在保存前拒绝。
覆盖市价、限价成交及后台/风控强平；管理费强平先付本次欠费。冻结期间不可买入、提现或兑换。
服务启动及定时任务补处理到期记录，资金摘要和资金使用操作也会在客户锁内补处理。
新字段缺失时按旧 `sameDaySellWithdraw` 兼容；旧开关关闭不提前释放已有冻结。
显式切换新方式会按成交时间重算尚未释放的卖出款；随时模式由下一次资金操作/定时检查释放，不触碰提现及挂单冻结，不重新冻结已经释放的资金。
需迁移 `customer_sale_freezes` 新增 `sold_at`，旧记录优先使用有效创建时间，不能使用时按原到期日期兼容推算。
A股日历沿用2026年范围，港股维护2026/2027年；未维护年份明确报错，不按工作日猜测放行。

### 访问与异常监控

行为扩展：`POST /open/monitor/events` 另支持 `kind=behavior`，必填固定白名单 `action`、毫秒时间 `occurred_at_ms`（其整除1000须等于 `occurred_at`），不允许附带HTTP码、业务码或耗时。例如 `page.market`、`page.trade`、`trade.buy`、`trade.submit`、`service.open`、`withdraw.submit`；任意文本或未知行为代码返回400。路径继续脱敏，不接收/记录输入值或操作金额。提交行为仅是意图，不能据此认定业务成功。

请求列表新增 `category=behavior`、`action` 精确筛选；行为分类按发生秒、毫秒、ID倒序。记录增加 `action`、派生 `action_label`、`occurred_at_ms`、`last_before_offline`、`offline_session_id`。会话列表增加可空 `last_behavior` 对象（同一请求记录结构），当前在线为最近行为、不高亮，已离线为该在线时段最后已收到的行为。高亮不受分页/筛选影响，按会话与验证身份、在线时段发生时间计算；首次渲染可早于心跳最多3秒，不能占用前一时段事件。缓存补报后可能更新，设备时钟偏差/身份失效/丢失事件会影响还原，不宣称最后真实操作。

部署行为扩展前须运行现有 `--migrate`，新增 `monitor_requests.action`、`occurred_at_ms` 及组合索引，再同步后端和前后台；以下旧正常请求格式仍兼容。

请求记录现包含正常访问及耗时：`kind=success` 表示无业务错误且耗时<3000ms的正常请求，`slow` 表示≥3000ms成功请求，错误优先归入对应异常类型。客户端 `success` 上报须HTTP 2xx、业务码为0或200且耗时<3000ms。`duration_ms` 在 `server` 来源为服务端处理时间，`client` 为客户端等待时间（显式fetch计至响应头），单位均为毫秒。监控接口自身排除。

请求列表支持可选 `category=success|slow|error|lifecycle`，分别筛选正常、慢请求、全部异常（HTTP/业务/超时/网络/格式）及生命周期事件；不传表示全部，非法分类返回参数错误。分类与原 `kind`、`source`、用户、IP等条件取交集。沿用现有表结构，无需为本次扩展增加字段；30天保留与有界缓冲不变，全量采集会增加写入量。

- `POST /api/v1/open/monitor/events`：公开但限流，最大16KB，每批1至10条。请求体 `{"events":[...]}`；每条含UUID v4格式的 `event_id`、`session_id`，客户端秒时间戳 `occurred_at`，`kind`（`success`、`http`、`business`、`timeout`、`network`、`protocol`、`slow`、`foreground`、`background`、`network_online`、`network_offline`），以及 `path`、`page`、`method`、`http_status`、`business_code`、`duration_ms`、`trace_id`、`cf_ray`、可选 `customer_id`。只接受有界合法字段，忽略额外字段；路径再次脱敏，不保存原始业务消息或正文。事件ID去重。`customer_id` 仅在与当前有效会员令牌一致时关联，否则记为未验证。
- `POST /api/v1/open/monitor/heartbeat`：请求体 `{"session_id":"UUID v4","foreground":true}`；登录令牌可选，服务端验证后关联会员。返回 `server_time`；30秒心跳、90秒无心跳推定离线，切后台发送一次状态后暂停周期心跳。相同随机会话并发上报序列化，超时重连建立新在线时段。
- `GET /api/v1/private/admin/platform/monitor/requests`、`GET /api/v1/private/admin/platform/monitor/sessions`：仅平台超级管理员可读，返回 `{"list":[],"total":0,"server_time":0}`。通用参数 `start`/`end`（秒时间戳，最多最近30天，默认最近24小时）、`page`（默认1）、`page_size`（默认20，最多100）、`ip`、`session_id`、`customer_id`；请求列表另支持 `source`、`kind`、`trace_id`，会话列表另支持 `state=online|background|offline`。
- 请求列表含接收/发生时间、来源、类型、IP及直接连接IP、IP来源、设备、接口模板、HTTP/业务码、耗时、请求ID和CF-Ray；会话列表含上线、最后心跳、推定离线及最近切后台/回前台时间。来源为 `client` 的字段是诊断上报，不是可信交易审计；机型仅由User-Agent尽力识别。IP代理信任须显式配置 `MONITOR_TRUSTED_PROXIES`，否则只记录直接连接IP。
- 业务错误沿用现有响应封装；监控数据库失败返回HTTP 503并记录日志，不冒充上报成功。服务端异步记录API正常请求、异常及≥3000ms慢请求，队列满/写入失败会告警并可能丢失记录，不影响原请求结果。前端有界缓存诊断，恢复后补报；不能保证完全失联时即时可见，也不替代边缘代理日志。数据30天自动清理，需先迁移并同步更新前后端。

### 请求格式
- Content-Type: `application/json`
- 字符编码: `UTF-8`

### 响应格式

所有 API 接口返回统一的 JSON 格式：

```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": {},
  "timestamp": 1640995200,
  "total": 100
}
```

**响应字段说明：**
- `code` - 业务状态码（HTTP 始终为 200）
- `status` - 字符串状态标识
- `message` - 响应消息
- `data` - 响应数据
- `timestamp` - 响应时间戳（秒）
- `total` - 数据总数（仅分页接口返回）

### 通用状态码

| 状态码 | 状态标识 | 说明 |
|--------|----------|------|
| 200 | OK | 请求成功 |
| 400 | INVALID_ARGUMENT | 请求参数错误 |
| 400 | FAILED_PRECONDITION | 无法执行客户端请求 |
| 400 | OUT_OF_RANGE | 客户端越限访问 |
| 401 | UNAUTHENTICATED | 身份验证失败 |
| 403 | PERMISSION_DENIED | 客户端权限不足 |
| 404 | NOT_FOUND | 资源不存在 |
| 409 | ABORTED | 数据处理冲突 |
| 409 | ALREADY_EXISTS | 资源已存在 |
| 429 | RESOURCE_EXHAUSTED | 资源配额不足或达不到速率限制 |
| 499 | CANCELLED | 请求被客户端取消 |
| 500 | DATA_LOSS | 处理数据发生错误 |
| 500 | UNKNOWN | 服务器未知错误 |
| 500 | INTERNAL | 服务器内部错误 |
| 501 | NOT_IMPLEMENTED | API不存在 |
| 503 | UNAVAILABLE | 服务不可用 |
| 504 | DEALINE_EXCEED | 请求超时 |

### 认证机制

除登录和验证码接口外，所有接口都需要在 Header 中携带 JWT Token：

```
Authorization: Bearer {your_jwt_token}
```

### 分页参数

支持分页的接口通用参数：
- `page` - 页码，从1开始，默认1
- `pageSize` - 每页数量，默认20

### 多租户支持

系统支持多租户架构，需要在登录时提供 `tenant_code` 租户编码。

### 健康检查

平台提供统一的健康检查接口供负载均衡或监控调用：

- **请求方式：** `GET`
- **请求路径：** `/api/v1/open/health`
- **说明：** 返回服务当前运行状态、就绪情况以及运行时长，无需鉴权。

---

## 系统管理接口

### 1. 用户认证

#### 1.1 获取登录验证码

**接口描述：** 获取图片验证码

**请求方式：** `GET`

**请求路径：** `/api/v1/private/admin/system/user/login/captcha`

**请求参数：**
- `width` (必填) - 图片宽度
- `height` (必填) - 图片高度

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": {
    "id": "Nz0z0L7c5t9GxOXLiVWV",
    "image": "data:image/png;base64,iVBORw0KGgoAAAANSU..."
  },
  "timestamp": 1640995200
}
```

#### 1.2 用户登录

**接口描述：** 用户登录认证

**请求方式：** `POST`

**请求路径：** `/api/v1/private/admin/system/user/login`

**请求参数：**
```json
{
  "tenant_code": "platform",
  "account": "admin",
  "password": "123456",
  "captcha": "1234",
  "captcha_id": "Nz0z0L7c5t9GxOXLiVWV"
}
```

**参数说明：**
- `tenant_code` **(必填)** - 租户编码
- `account` **(必填)** - 登录账号
- `password` **(必填)** - 登录密码
- `captcha` **(必填)** - 验证码
- `captcha_id` **(必填)** - 验证码ID

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": {
    "access_token": "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9...",
    "tenant_info": {
      "tenant_id": 1,
      "tenant_code": "platform",
      "tenant_name": "平台管理"
    },
    "user_info": {
      "user_id": 1,
      "name": "超级管理员",
      "username": "admin",
      "account": "admin"
    }
  },
  "timestamp": 1640995200
}
```

#### 1.3 租户编码模糊查询

**接口描述：** 登录页用，根据用户输入模糊查询租户编码，返回最多 10 条。

**请求方式：** `GET`

**请求路径：** `/api/v1/private/admin/system/user/login/tenant`

**请求参数：**
- `code` (必填) - 用户输入的租户编码片段，长度必须大于或等于系统配置的最小长度（默认 3）。

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": [
    { "id": 1, "code": "platform", "name": "平台管理" }
  ],
  "timestamp": 1640995200
}
```

### 2. 用户管理

#### 2.1 获取用户信息

**接口描述：** 获取当前登录用户信息

**请求方式：** `GET`

**请求路径：** `/api/v1/private/admin/system/user/info`

**请求头：** `Authorization: Bearer {token}`

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "data": {
    "id": 1,
    "tenant_id": 1,
    "department_id": 1,
    "role_id": 1,
    "name": "超级管理员",
    "username": "admin",
    "account": "admin",
    "phone": "13800138000",
    "gender": 1,
    "status": 1,
    "created_at": 1640995200,
    "updated_at": 1640995200
  },
  "timestamp": 1640995200
}
```

#### 2.2 更新用户信息

**接口描述：** 更新当前登录用户信息

**请求方式：** `PUT`

**请求路径：** `/api/v1/private/admin/system/user/info`

**请求头：** `Authorization: Bearer {token}`

**请求参数：**
```json
{
  "username": "新昵称",
  "phone": "13900139000",
  "gender": 1,
  "password": "可选，若传则更新"
}
```

- `username` - 用户昵称，支持修改
- `phone` - 手机号
- `gender` - 性别 (1 男 / 2 女)
- `password` - 可选，提供则更新密码

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": "更新用户成功",
  "timestamp": 1640995200
}
```

#### 2.3 获取用户列表

**接口描述：** 分页查询用户列表

**请求方式：** `GET`

**请求路径：** `/api/v1/private/admin/system/user`

**请求头：** `Authorization: Bearer {token}`

**请求参数：**
- `username` - 用户名（可选）
- `name` - 姓名（可选）
- `phone` - 手机号（可选）
- `department_id` - 部门ID（可选）
- `role_id` - 角色ID（可选）
- `page` - 页码
- `pageSize` - 每页数量

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "data": [
    {
      "id": 1,
      "tenant_id": 1,
      "department_id": 1,
      "department_name": "管理中心",
      "role_id": 1,
      "role_name": "超级管理员",
      "role_desc": "拥有所有权限",
      "username": "admin",
      "name": "超级管理员",
      "account": "admin",
      "phone": "13800138000",
      "gender": 1,
      "status": 1,
      "created_at": 1640995200,
      "updated_at": 1640995200
    }
  ],
  "total": 1,
  "timestamp": 1640995200
}
```

**字段说明：**
- `role_name` / `role_desc` - 用户所属角色名称与描述。
- `department_name` - 用户所属部门名称。
- `created_at` / `updated_at` - 记录创建与更新时间，Unix 时间戳（秒）。
- 其余字段保持与用户实体一致，不包含密码信息。

#### 2.4 获取用户缓存列表

**接口描述：** 从缓存获取用户列表（性能更优）

**请求方式：** `GET`

**请求路径：** `/api/v1/private/admin/system/user/cache`

**请求头：** `Authorization: Bearer {token}`

**请求参数：**
- `username` - 用户名（可选）
- `name` - 姓名（可选）
- `id` - 用户ID（获取单个用户信息）
- `page` - 页码
- `pageSize` - 每页数量

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": [
    {
      "id": 1,
      "username": "admin",
      "name": "超级管理员",
      "role_id": 1,
      "role_name": "超级管理员"
    }
  ],
  "total": 1,
  "timestamp": 1640995200
}
```

> 提示：当携带 `id` 参数时，返回的 `data` 为单个用户对象且不包含 `total` 字段。

#### 2.5 新增用户

**接口描述：** 创建新用户

**请求方式：** `POST`

**请求路径：** `/api/v1/private/admin/system/user`

**请求头：** `Authorization: Bearer {token}`

**请求参数：**
```json
{
  "name": "新用户",
  "username": "newuser",
  "account": "newuser",
  "password": "123456",
  "phone": "13800138001",
  "gender": 1,
  "status": 1,
  "role_id": 2,
  "department_id": 1
}
```

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": null,
  "timestamp": 1640995200
}
```

> 说明：`role_id` 必须为当前租户已创建的角色。

#### 2.6 更新用户

**接口描述：** 更新用户信息

**请求方式：** `PUT`

**请求路径：** `/api/v1/private/admin/system/user`

**请求头：** `Authorization: Bearer {token}`

**请求参数：**
```json
{
  "id": 1,
  "name": "更新后姓名",
  "username": "admin",
  "account": "admin",
  "phone": "13800138000",
  "gender": 1,
  "status": 1,
  "role_id": 1,
  "department_id": 1,
  "password": "可选"
}
```

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": null,
  "timestamp": 1640995200
}
```



#### 2.7 删除用户

**接口描述：** 删除用户（软删除）

**请求方式：** `DELETE`

**请求路径：** `/api/v1/private/admin/system/user`

**请求头：** `Authorization: Bearer {token}`

**请求参数：**
```json
{
  "id": 1
}
```

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": null,
  "timestamp": 1640995200
}
```

### 3. 平台菜单管理（超级管理员）

**说明：** 平台侧维护“菜单定义”，并通过单独接口为租户配置“菜单范围/按钮范围”。

#### 3.1 获取平台菜单（定义）

- **请求方式：** `GET`
- **请求路径：** `/api/v1/private/admin/platform/menu`
- **请求头：** `Authorization: Bearer {token}`

返回全量菜单+权限（不含 hasPermission 标记），用于平台编辑菜单定义。

#### 3.2 新增平台菜单（定义）

- **请求方式：** `POST`
- **请求路径：** `/api/v1/private/admin/platform/menu`
- **请求参数：**

```json
{
  "path": "/platform/menu",
  "name": "PlatformMenu",
  "component": "/platform/menu/index",
  "title": "菜单管理",
  "status": 1,
  "parentId": 2,
  "sort": 3
}
```

#### 3.3 更新/删除平台菜单（定义）

- **请求方式：** `DELETE`
- **请求路径：** `/api/v1/private/admin/platform/menu`

#### 3.4 菜单权限定义管理（定义层）

- `GET /api/v1/private/admin/platform/menu/auth`
- `POST /api/v1/private/admin/platform/menu/auth`
- `PUT /api/v1/private/admin/platform/menu/auth`
- `DELETE /api/v1/private/admin/platform/menu/auth`

请求与响应结构与原有示例保持一致，仅路径前缀为 `/admin/platform`。

### 4. 租户菜单管理

**说明：** 租户管理员通过 `/api/v1/private/admin/system` 前缀调用，仅能操作平台授权范围内的数据。注意：租户端不提供菜单的增删改查与权限定义接口（菜单管理仅平台端可操作）。

#### 4.1 获取当前用户菜单

- **请求方式：** `GET`
- **请求路径：** `/api/v1/private/admin/system/user/menu`
- **请求头：** `Authorization: Bearer {token}`

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "data": [
    {
      "id": 5,
      "name": "系统管理",
      "path": "/system",
      "icon": "&#xe72b;",
      "children": [
        { "id": 6, "name": "角色管理", "path": "/system/role" },
        { "id": 7, "name": "部门管理", "path": "/system/department" },
        { "id": 8, "name": "用户管理", "path": "/system/user" }
      ]
    }
  ],
  "timestamp": 1640995200
}
```

> 说明（统一行为）：
> - 所有用户（包括超级管理员）在获取菜单时，返回结果均受当前租户的“菜单范围/按钮权限范围”限制；
> - 超级管理员通常会看到全部菜单，是因为平台为其所在租户默认配置了“全量范围”；
> - 若未为租户配置“按钮权限范围”，则所有按钮的 `hasPermission` 一律为未勾选（false）。

#### 4.2 获取角色菜单权限

- **请求方式：** `GET`
- **请求路径：** `/api/v1/private/admin/system/menu/role`
- **请求参数：** `role_id`（必填）

> 说明（统一行为）：
> - 无论是否超级管理员，返回的菜单树都会先按“该角色所属租户”的“菜单范围/按钮范围”进行收敛，再标记该角色的 `hasPermission`；
> - 超级管理员可以跨租户查看任意角色，但显示结果仍严格受目标租户范围约束，避免出现“可见但不可分配”的混淆。

#### 4.3 更新角色菜单权限

- **请求方式：** `PUT`
- **请求路径：** `/api/v1/private/admin/system/menu/role`
- **请求体：**

```json
{
  "role_id": 2,
  "menu_data": "[ { \"id\":6, \"hasPermission\":true } ]"
}
```

范围校验规则（统一生效，包含超级管理员）：
- 菜单范围：仅允许提交平台为“角色所属租户”配置的“菜单范围”内的菜单；超出将返回 `PERMISSION_DENIED`（消息：菜单超出可分配范围）。
- 按钮范围：仅允许提交该租户“按钮权限范围”内的按钮；若未配置按钮范围，则不允许提交任何按钮。超出将返回 `PERMISSION_DENIED`（消息：按钮权限超出可分配范围）。

权限说明：
- 超级管理员仍可跨租户更新任意角色，但所提交的菜单/按钮必须落在“目标角色所属租户”的范围内。
- 非超级管理员仅能更新本租户内角色，且同样受上述范围限制。

错误示例（菜单越权）
```json
{
  "code": 403,
  "status": "PERMISSION_DENIED",
  "message": "菜单超出可分配范围",
  "timestamp": 1640995200
}
```

错误示例（按钮越权或未配置按钮范围时提交了按钮）
```json
{
  "code": 403,
  "status": "PERMISSION_DENIED",
  "message": "按钮权限超出可分配范围",
  "timestamp": 1640995200
}
```

### 5. 部门管理

#### 5.1 获取部门列表

**接口描述：** 获取部门列表

**请求方式：** `GET`

**请求路径：** `/api/v1/private/admin/system/department`

**请求头：** `Authorization: Bearer {token}`

**请求参数：**
- `name` - 部门名称（可选）
- `status` - 状态（可选，1启用/2禁用）
- `page` - 页码
- `pageSize` - 每页数量

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "data": [
    {
      "id": 1,
      "name": "管理中心",
      "status": 1,
      "sort": 1,
      "created_at": 1640995200,
      "updated_at": 1640995200
    }
  ],
  "timestamp": 1640995200
}
```

#### 5.2 新增部门

**接口描述：** 创建新部门

**请求方式：** `POST`

**请求路径：** `/api/v1/private/admin/system/department`

**请求头：** `Authorization: Bearer {token}`

**请求参数：**
```json
{
  "name": "部门名称",
  "status": 1,
  "sort": 1
}
```

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": {
    "id": 6,
    "created_at": 1640995200,
    "updated_at": 1640995200,
    "name": "部门名称",
    "sort": 1,
    "status": 1
  },
  "timestamp": 1640995200
}
```

#### 5.3 更新部门

**接口描述：** 更新部门信息

**请求方式：** `PUT`

**请求路径：** `/api/v1/private/admin/system/department`

**请求头：** `Authorization: Bearer {token}`

**请求参数：**
```json
{
  "id": 6,
  "name": "部门名称",
  "status": 2,
  "sort": 10
}
```

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": {
    "id": 6,
    "created_at": 1640995200,
    "updated_at": 1641002400,
    "name": "部门名称",
    "sort": 10,
    "status": 2
  },
  "timestamp": 1641002400
}
```

#### 5.4 删除部门

**接口描述：** 删除部门

**请求方式：** `DELETE`

**请求路径：** `/api/v1/private/admin/system/department`

**请求头：** `Authorization: Bearer {token}`

**请求参数：**
```json
{
  "id": 1
}
```

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": {
    "id": 1,
    "created_at": 1640995200,
    "updated_at": 1640998800,
    "deleted_at": 1641002400,
    "name": "管理中心",
    "sort": 1,
    "status": 1
  },
  "timestamp": 1641002400
}
```

### 6. 角色管理

#### 6.1 平台角色管理（超级管理员）

- **获取角色列表：** `GET /api/v1/private/admin/platform/role`，需要查询参数 `tenant_id` 指定目标租户。
- **创建角色：** `POST /api/v1/private/admin/platform/role`，请求体需包含 `tenant_id`、`name`、`status`、`desc`。
- **更新角色：** `PUT /api/v1/private/admin/platform/role`，可调整角色名称、描述、状态以及归属租户。
- **删除角色：** `DELETE /api/v1/private/admin/platform/role`。

> 说明：平台管理员创建或修改的角色仅对指定租户生效，可用于初始化或协助运营处理。

**示例 - 获取角色列表：**
```json
{
  "code": 200,
  "status": "OK",
  "data": [
    {
      "id": 1,
      "tenant_id": 1,
      "name": "超级管理员",
      "desc": "拥有所有权限",
      "status": 1,
      "created_at": 1640995200
    }
  ],
  "total": 1,
  "timestamp": 1640995200
}
```

#### 6.2 租户角色管理

- **获取角色列表：** `GET /api/v1/private/admin/system/role`，自动限定为当前登录租户。
- **创建角色：** `POST /api/v1/private/admin/system/role`，租户自行创建，仅对本租户生效。
- **更新角色信息：** `PUT /api/v1/private/admin/system/role`。
- **删除角色：** `DELETE /api/v1/private/admin/system/role`。

**请求示例（创建角色）：**
```json
{
  "name": "业务管理员",
  "status": 1,
  "desc": "负责日常业务配置"
}
```

**响应示例（创建角色）：**
```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": {
    "id": 2,
    "tenant_id": 1,
    "name": "业务管理员",
    "desc": "负责日常业务配置",
    "status": 1
  },
  "timestamp": 1641002400
}
```

> 提示：用户管理中的角色选择列表仅包含本租户创建的角色。

### 7. 租户管理 **(超级管理员权限)**

> 注意：以下接口需要超级管理员权限

#### 7.1 获取租户列表

**接口描述：** 分页查询租户列表

**请求方式：** `GET`

**请求路径：** `/api/v1/private/admin/system/tenant`

**请求头：** `Authorization: Bearer {token}`

**请求参数：**
- `code` - 租户编码（可选）
- `name` - 租户名称（可选）
- `status` - 状态（可选）
- `page` - 页码
- `pageSize` - 每页数量

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "data": [
    {
      "id": 1,
      "code": "platform",
      "name": "平台管理",
      "contact": "",
      "phone": "",
      "email": "",
      "status": 1,
      "created_at": 1640995200,
      "updated_at": 1640995200
    }
  ],
  "total": 1,
  "timestamp": 1640995200
}
```

#### 7.2 新增租户

**接口描述：** 创建新租户

**请求方式：** `POST`

**请求路径：** `/api/v1/private/admin/system/tenant`

**请求头：** `Authorization: Bearer {token}`

**请求参数：**
```json
{
  "code": "tenant_code",
  "name": "租户名称",
  "contact": "联系人",
  "phone": "联系电话",
  "email": "邮箱",
  "status": 1
}
```

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": null,
  "timestamp": 1640995200
}
```

#### 7.3 更新租户

**接口描述：** 更新租户信息

**请求方式：** `PUT`

**请求路径：** `/api/v1/private/admin/system/tenant`

**请求头：** `Authorization: Bearer {token}`

**请求参数：**
```json
{
  "id": 1,
  "code": "tenant_code",
  "name": "租户名称更新",
  "contact": "联系人",
  "phone": "联系电话",
  "email": "邮箱",
  "status": 2
}
```

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": null,
  "timestamp": 1641002400
}
```

#### 7.4 删除租户

**接口描述：** 删除租户

**请求方式：** `DELETE`

**请求路径：** `/api/v1/private/admin/system/tenant`

**请求头：** `Authorization: Bearer {token}`

**请求参数：**
```json
{
  "id": 1
}
```

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "message": "请求成功",
  "data": null,
  "timestamp": 1641002400
}
```

### 8. 登录日志

#### 8.1 获取登录日志列表

**接口描述：** 查询用户登录日志

**请求方式：** `GET`

**请求路径：** `/api/v1/private/admin/system/login/log`

**请求头：** `Authorization: Bearer {token}`

**请求参数：**
- `ip` - IP地址（可选）
- `username` - 用户名（可选）
- `page` - 页码
- `pageSize` - 每页数量

**响应示例：**
```json
{
  "code": 200,
  "status": "OK",
  "data": [
    {
      "id": 1,
      "tenant_code": "platform",
      "user_name": "admin",
      "ip": "192.168.1.100",
      "login_status": "success",
      "created_at": 1640995200
    }
  ],
  "total": 1,
  "timestamp": 1640995200
}
```

---

## 错误处理

### 常见错误示例

#### 参数验证错误
```json
{
  "code": 400,
  "status": "INVALID_ARGUMENT",
  "message": "请求参数错误",
  "timestamp": 1640995200
}
```

#### 身份验证失败
```json
{
  "code": 401,
  "status": "UNAUTHENTICATED",
  "message": "身份验证失败",
  "timestamp": 1640995200
}
```

#### 权限不足
```json
{
  "code": 403,
  "status": "PERMISSION_DENIED",
  "message": "客户端权限不足",
  "timestamp": 1640995200
}
```

#### 资源不存在
```json
{
  "code": 404,
  "status": "NOT_FOUND",
  "message": "资源不存在",
  "timestamp": 1640995200
}
```

#### 服务器内部错误
```json
{
  "code": 500,
  "status": "DATA_LOSS",
  "message": "处理数据发生错误",
  "timestamp": 1640995200
}
```

---

## 中间件说明

### 1. 跨域处理中间件
- 自动处理 CORS 跨域请求
- 支持预检请求 OPTIONS

### 2. JWT 认证中间件
- 验证 Authorization Header
- 解析 JWT Token（HS256）
- 设置用户上下文信息（`tenant_id`、`user_id`、`account`）
- Token Claims 示例：
  ```json
  {
    "user_id": 1,
    "tenant_id": 1,
    "account": "admin",
    "exp": 1710000000,
    "iss": "server",
    "sub": "token",
    "aud": ["client"],
    "nbf": 1709000000,
    "iat": 1709000000,
    "jti": "<随机ID>"
  }
  ```

### 3. 超级管理员验证中间件
- 验证用户是否具有超级管理员权限
- 用于租户管理等高级功能

### 4. 限流中间件
- 登录接口限流保护（基于IP）
- 防止暴力破解攻击
- 默认值可通过 `config.yaml` 配置：
  - `rate_limit.login_rate_per_minute`（默认 5）
  - `rate_limit.login_burst_size`（默认 10）
  - `rate_limit.general_rate_per_sec`（默认 100）
  - `rate_limit.general_burst_size`（默认 200）

### 5. 分页中间件
- 统一处理分页参数
- 默认页码和页面大小设置

---

## 数据模型

### 用户模型 (SystemUser)
```go
type SystemUser struct {
    gorm.Model
    TenantID     uint   `json:"tenant_id"`
    DepartmentID uint   `json:"department_id"`
    RoleID       uint   `json:"role_id"`
    Name         string `json:"name"`
    Username     string `json:"username"`
    Account      string `json:"account"`
    Password     string `json:"-"`
    Phone        string `json:"phone"`
    Gender       uint   `json:"gender"`
    Status       uint   `json:"status"`
}
```

### 租户模型 (SystemTenant)
```go
type SystemTenant struct {
    gorm.Model
    Code      string     `json:"code"`
    Name      string     `json:"name"`
    Contact   string     `json:"contact"`
    Phone     string     `json:"phone"`
    Email     string     `json:"email"`
    Status    uint       `json:"status"`
}
```

### 角色模型 (SystemRole)
```go
type SystemRole struct {
    gorm.Model
    TenantID uint   `json:"tenant_id"`
    Name     string `json:"name"`
    Desc     string `json:"desc"`
    Status   uint   `json:"status"`
}
```

### 菜单模型 (SystemMenu)
```go
type SystemMenu struct {
    gorm.Model
    Path          string `json:"path"`
    Name          string `json:"name"`
    Component     string `json:"component"`
    Title         string `json:"title"`
    Icon          string `json:"icon"`
    ShowBadge     uint   `json:"show_badge"`
    ShowTextBadge string `json:"show_text_badge"`
    IsHide        uint   `json:"is_hide"`
    IsHideTab     uint   `json:"is_hide_tab"`
    Link          string `json:"link"`
    IsIframe      uint   `json:"is_iframe"`
    KeepAlive     uint   `json:"keep_alive"`
    IsFirstLevel  uint   `json:"is_in_main_container"`
    Status        uint   `json:"status"`
    Level         uint   `json:"level"`
    ParentID      uint   `json:"parent_id"`
    Sort          uint   `json:"sort"`
}
```

---

## 部署说明

### 环境要求
- Go 1.24.1+
- PostgreSQL 12+
- Redis 6+

### 配置文件
配置文件位置：`./config.yaml`

**主要配置项：**
- `server.port` - 服务端口（默认 8080）
- `jwt.key` - JWT 密钥（必须修改）
- `jwt.expiration` - Token 过期时间（如 `12h`）
- `redis.host` - Redis 地址
- `redis.password` - Redis 密码（生产必须设置）
- `postgres.*` - PostgreSQL 连接参数（host/user/password/dbname/port/sslmode/timezone）
- `admin.password` - 默认管理员密码（必须修改）
- `admin.salt` - 密码盐（必须修改）
- `rate_limit.login_rate_per_minute` - 登录每分钟限流
- `rate_limit.login_burst_size` - 登录突发请求数
- `rate_limit.general_rate_per_sec` - 通用接口每秒限流
- `rate_limit.general_burst_size` - 通用接口突发请求数

### 启动命令
```bash
# 开发环境
go run main.go --dev

# 数据库迁移
go run main.go --migrate

# 生产环境构建
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o server

# 生产环境启动
nohup ./server &
```

### Docker 部署
```bash
# 启动配套服务（PostgreSQL + Redis）
docker-compose -f docker/docker-compose.yml up -d
```

---

## 安全注意事项

1. **生产环境必须修改默认密码和密钥**
2. **启用 HTTPS 传输加密**
3. **配置防火墙和访问控制**
4. **定期更新依赖包**
5. **启用日志审计**
6. **配置 Redis 密码认证**
7. **使用强密码策略**

---

## 更新日志

### 当前版本特性
- ✅ 多租户架构支持
- ✅ JWT 身份认证
- ✅ RBAC 模型（菜单/按钮权限）
- ✅ 用户、角色、部门管理
- ✅ 菜单权限管理
- ✅ 登录日志记录
- ✅ Redis 缓存支持
- ✅ 请求限流保护
- ✅ 统一错误处理
- ✅ API 响应格式统一

### 近期行为调整（重要）
- GET 菜单类接口（用户菜单、角色菜单）统一按“租户菜单范围/按钮范围”过滤，包含超级管理员；
- 更新角色菜单权限时，提交的数据统一按“角色所属租户”的范围进行校验，包含超级管理员；
- 超级管理员仍可跨租户查看/更新角色，但选择与展示均受目标租户范围约束。

### 待开发功能
- ⏳ API 层权限管制完善
- ⏳ 单元测试覆盖
- ⏳ 持续的代码优化
- ⏳ 更多业务功能扩展

---

*文档最后更新时间：2025年*
#### 3.5 获取指定租户的菜单范围（带权限标记）

- **请求方式：** `GET`
- **请求路径：** `/api/v1/private/admin/platform/menu/tenant`
- **查询参数：** `tenant_id`（必填）
- **请求头：** `Authorization: Bearer {token}`

返回全量菜单与权限，并对属于该租户范围内的菜单设置 `hasPermission = true`。按钮权限的勾选状态根据“租户按钮权限范围”单独标记；若未配置按钮范围，则按钮均为未勾选。

#### 3.6 更新指定租户的菜单范围

- **请求方式：** `PUT`
- **请求路径：** `/api/v1/private/admin/platform/menu/tenant`
- **请求体：**

```json
{
  "tenant_id": 1,
  "menu_data": "[ { \"id\":6, \"hasPermission\":true, \"children\":[ ... ] } ]"
}
```

当 `menu_data` 中某节点 `hasPermission` 为 `true` 时，该菜单会被加入该租户的范围。同时会保存被勾选的按钮权限为“租户按钮权限范围”；未勾选的按钮不会被派生为选中，即使其所属菜单被选中。

> 同步清理规则：
> - 平台更新租户“菜单范围/按钮范围”成功后，系统会自动清理该租户下所有角色中超出新范围的关联：
>   - 角色-菜单：删除不在新“菜单范围”内的关联；
>   - 角色-按钮：删除不在新“按钮范围”内的关联；
>   - 保护性清理：若某些按钮所属菜单已不在“菜单范围”内，也会一并清理这些按钮关联。
> - 因此，当平台缩小范围后，租户角色不会再保留超出范围的历史授权；若后续再次扩大范围，相关授权需要由角色管理重新勾选。
