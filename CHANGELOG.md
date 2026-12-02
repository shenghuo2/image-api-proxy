# 版本记录

## v0.1.6-relay-compat-test-3

本版为测试发布版本，修复 **Plana 中转站** 下游 `/user/subscription` 未按 Opus 会员（`active: true, tier: 3`）下发的问题。

- 修复绑定了过期官方备用账号（或上游返回 `tier: 0`/`active: false`）的 **Plana 中转站** 密钥（及包含 Plana 的账号池）在 `GET /user/subscription` 响应中被误覆盖为 `active: false, tier: 0, usage.isNegative: true` 导致客户端按纯点数划销算价的问题。
- 当 Plana 密钥拥有可用 Opus 免费张数（`allow_opus: true` 且剩余张数不为 `0`）时，`/user/subscription` 稳定下发 `active: true, isGracePeriod: false, tier: 3` 与合成 `usage`（`isNegative: false`，剩余张数 `> 0` 时百分比不低于 `5%`，兼容 `Plana-App` 与 `plana-agent` 免费尺寸判定）；关闭或耗尽时下发 `tier: 0, usage: null`。
- 默认测试版镜像更新为 `shenghuo2/novelai-api-proxy:v0.1.6-relay-compat-test-3`，支持 `linux/amd64` 和 `linux/arm64`，无新增数据库结构变更（保持结构版本 4）。

## v0.1.6-relay-compat-test-2

本版为测试发布版本，新增 **Plana 上游点数波动统计、生图后防抖自动采样与请求日志账务记录**，便于核对与跟踪 Plana 后端每次生成或后台周期引发的点数增减。

- **Plana 上游点数变化流水与汇总统计**：以追加式 `.plana-points.jsonl` 持久化记录每次权威 `/user/subscription` 点数与钱包变化（不改动 SQLite 结构版本 4，最多保留最近 5000 条），自动关联期间代理生成次数、图片张数、Opus、本地预算及最近关联请求元数据。
- **生图后 2 秒防抖后台采样**：Plana 账号每次 2xx 生成/超分/Vibe 响应后在后台 2 秒防抖窗口自动拉取最新 `/user/subscription`，即使无人打开管理面板也能逐次/逐批记录点数增长、减少与无生图期间的空闲涨幅。
- **管理接口与面板展示**：新增 `GET /admin/plana/points` 与 `DELETE /admin/plana/points`；在“用量统计”页新增 **Plana 上游点数波动统计** 卡片与变化明细表，支持按账号/变化方向筛选、10 秒自动刷新、JSON/CSV 导出及清空。
- **请求日志 Plana 上游账务**：`requestLog` 新增可选字段 `plana_points_before`、`plana_header_points`、`plana_wallet_yuan`、`plana_price_yuan` 并展示于“请求日志 → 详情”（上游 `X-Plana-*` 头仍会在返回下游客户端前剥离）。
- 默认测试版镜像更新为 `shenghuo2/novelai-api-proxy:v0.1.6-relay-compat-test-2`，支持 `linux/amd64` 和 `linux/arm64`，无新增数据库结构变更（保持结构版本 4）。

## v0.1.6-relay-compat-test-1

本版为测试发布版本，新增 **Plana / New API 中转站多并发调度** 与逐密钥并发上限控制，并补齐队列调度、日志展示与计费边界修复。

- **中转站账号与密钥多并发调度**：新增账号级 `max_concurrency`（Plana 默认 `4`、New API 默认 `1`，可在 `1–64` 间配置；NovelAI 官方账号与回退官方备用请求固定 `1`）及逐密钥 `concurrency_limit`（`-1` 不限或 `1–64`）；`/admin/queue` 新增 `max_concurrency`、`active_list` 与 `account_id`/`account_name` 并兼容保留 `active` 字段，管理面板支持配置并发并在密钥与队列页展示多活跃并发状态。
- **并发调度与边界加固**：动态读取等待中请求的最新密钥并发上限，取消排队中的全局屏障时立即唤醒后续就绪请求，解除 `/admin/quota` 与 `/user/subscription` 对生成队列的不必要阻塞，`finishLog()` 先于槽位释放提交日志，并修复图片归档目录测试中的并发读写竞态。
- **前端校验与日志展示**：密钥表单拦截并发数 `0` 并提示有效范围；请求日志列表页直接显示 `+ X 次 Opus` 预留数量。
- **官方额度与 Enhance Max 边界修复**：`parseUpstreamUsage` 兼容官方偶发 `>100`（如 `100.4`）和负值百分比的边界钳位，避免误丢弃导致 402；`upscaled_enhance: true`（Enhance Max）不再计入 `OpusEligible` 免费配额。
- 默认测试版镜像为 `shenghuo2/novelai-api-proxy:v0.1.6-relay-compat-test-1`，支持 `linux/amd64` 和 `linux/arm64`，无新增数据库结构变更（保持结构版本 4）。

## v0.1.6-relay-compat-6

本版修复 **Plana 中转站** 生图后上游点数异常变为负数以及面板不能自动刷新的问题。

- 修复 Plana 中转站生图响应头中负值（或与 `/user/subscription` 冲突的）`X-Plana-Points` 覆写上游点数导致面板显示负数的问题，同时保留 `X-Plana-Balance` 钱包余额与 `X-Plana-Price` 消费单价实时同步。
- 修复生图响应头重置 `Refreshed` 时间戳导致管理面板在 5 分钟 TTL 内不自动刷新 `/user/subscription` 的问题：改为在 2xx 生图/超分/Vibe 响应后标记 `PlanaStale`，在 10 秒防抖窗口后由页面轮询自动拉取最新 `/user/subscription` 点数，并在冷却期内保留旧快照避免误报 `account_errors`。
- 默认镜像更新为 `shenghuo2/novelai-api-proxy:v0.1.6-relay-compat-6`，支持 `linux/amd64` 和 `linux/arm64`，无新增数据库结构变更（保持结构版本 4）。

## v0.1.6-relay-compat-5

本版将 **Plana 中转站** 的本地配额拆分为 **Opus 免费配额（张数）** 与 **对标官方点数预算**，使免费尺寸生成与官方需付费项目独立计量。

- 拆分 **Plana 中转站** 的本地配额为两套独立预算：**Opus 免费配额（张数）**（`allow_opus` + `opus_limit_images`，按次数模式，符合官方免费尺寸、≤28 steps、单张时扣 1 张且基础图 0 点，未开启或用完返回 402）与 **对标官方点数预算**（仅扣减官方需付点数的附加项、大图、>28 步、多图、V5 超分与 Vibe 编码）；`New API 中转站` 保持纯公式点数计费不变。
- 绑定 Plana 账号的密钥无需配置备用官方账号即可开启按张数 Opus 配额（不支持 `percent` 比例模式）；修改 Plana 备用官方账号不再被纯张数 Opus 权限阻断。
- `/quota` 与 `/user/subscription` 新增 `X-Proxy-Opus-Allocated-Images`、`X-Proxy-Opus-Remaining-Images` 响应头，Plana 密钥在无官方备用账号时 `/user/subscription` 也会按剩余张数返回兼容 `usage`；管理面板概览、账号卡片及密钥弹窗同步展示 Plana 的 Opus 分配张数与对标点数分配。
- 接入 `git-conventions` 仓库级提交规范与本地 `.githooks/` 强校验钩子。
- 默认镜像更新为 `shenghuo2/novelai-api-proxy:v0.1.6-relay-compat-5`，支持 `linux/amd64` 和 `linux/arm64`，无新增数据库结构变更（保持结构版本 4）。**升级注意**：已绑定到 Plana 账号的既有密钥须开启“Opus 免费配额（张数）”后方可进行免费尺寸生图。

## v0.1.6-relay-compat-4

本版包含管理面板 UI/UX 改版与 Plana 中转站余额同步修复。

- 管理面板 UI/UX 改版：重构概览、账号管理卡片视图、密钥管理、任务队列、请求日志、图库归档与热力图的视觉与交互布局。
- 改进 Plana 中转站余额同步与展示：定时或手动刷新 `/user/subscription` 时保留生图响应头已捕获的钱包余额与上次消费单价，不再被纯点数刷新覆盖；放宽 `X-Plana-Points` / `X-Plana-Balance` / `X-Plana-Price` 响应头解析（兼容货币符号、正负号、千分位逗号及单位后缀），无法解析时记录告警日志。
- `/admin/quota` 新增 `plana_wallet_known_account_count`，总览页在尚未捕获 `X-Plana-Balance` 响应头前显示 `—` 而非 `¥0.00`。
- 默认镜像更新为 `shenghuo2/novelai-api-proxy:v0.1.6-relay-compat-4`，支持 `linux/amd64` 和 `linux/arm64`。从 `v0.1.6-relay-compat-3` 升级无新增数据库结构变更（保持结构版本 4）。

## v0.1.6-relay-compat-3

本版新增 **Plana 中转站** 独立上游类型、同步 Plana-App v1.2.5 的 NovelAI 协议升级，并向调用方透出本代理分配额度明细。

- 新增 **Plana 中转站** 上游类型（`provider: "plana"`），原生支持文生图、图生图、重绘、流式生成、V5 超分和 Vibe 编码；自动查询并缓存 `/user/subscription` 与 `X-Plana-*` 响应头中的上游点数与钱包余额，并在管理面板总览与账号页展示，但遵循本地预算模式（不因上游余额查询瞬时失败阻断分配或生成）。已有 `New API 中转站`（`new_api`）账号可在编辑页直接切换为 `Plana 中转站`。
- 向下级响应剥离 `X-Plana-*` 头部，保护中转站账务细节不泄露。
- 向下级透出本代理分配额度：`GET /user/subscription` 新增 `allocated_anlas` 与 `proxy_allocation` 字段，`/user/subscription` 与 `/quota` 均附带 `X-Proxy-Allocated-Anlas`、`X-Proxy-Remaining-Anlas` 响应头，`/quota` 同时返回 `account_name` 与 `account_provider`；有限中转预算不再被截断为 10000；管理面板密钥页新增“已分配 / 剩余”列。
- 同步 Plana-App v1.2.5 的 NovelAI 协议升级：V5（`nai-diffusion-5*`）支持最多 16 张 Director 精确参考图（V4.5 及更早保持 10 张）；V5 独立超分按源图尺寸分级计费（1–4 点，校验最大 1024×3072 像素）；支持官方 Opus `usage.purchasedPercent` 加购额度；重绘强度兼容 `strength`、`inpaintImg2ImgStrength` 与 `img2img.strength`；请求日志支持记录 `infill` 动作并脱敏 `pk-` 凭据。
- 默认镜像更新为 `shenghuo2/novelai-api-proxy:v0.1.6-relay-compat-3`，支持 `linux/amd64` 和 `linux/arm64`。从 `v0.1.6-relay-compat-2` 升级无新增数据库结构变更（保持结构版本 4）；从 `v0.1.5` 升级仍需按历史说明备份并迁移至结构版本 4。

## v0.1.6-relay-compat-2

本版增加中转站原生图生图与重绘兼容，可直接使用支持这些操作的中转站生成图片。2026-11-04 同名重新发布，补充已有 key 更换上游账号的功能；已拉取本标签的实例需重新拉取镜像并重建容器才能更新。

- 允许已产生用量的客户端 key 更换上游账号或切换账号池，保留密钥、累计预算用量与生成统计；只在有未完成请求或待核对预留时阻止切换。
- 切换时重新校验目标账号预算和 Opus 权限/份额；共用官方账号保留余额，离开的账号释放分配，避免新账号重复初始化 Opus 配额。
- 管理面板显示暂不可切换的具体原因，并在请求结束或额度核对后自动恢复选择。
- 新增账号配置 `relay_image_operations`，可在控制台开启 **图生图和重绘使用中转站**；默认关闭，已有账号继续使用官方备用路由。
- 兼容 `https://nai.sora214.top` 的 NovelAI 生成接口；已实测 Medium 文生图、普通/流式图生图、`nai-diffusion-5-full-inpainting` 流式重绘和 Medium 重绘。
- 原生图片请求沿用模型权限和本地点数预算，无需官方备用账号；Medium 仍共用 **5 Full** 权限，控制台保留原有四个模型开关。
- JSON、multipart、普通/流式、`/image` 别名、持久化任务和账号池采用同一路由规则。Enhance、Max 和独立图片工具继续使用官方备用账号。
- 29–50 步的官方补充仍需账号与 key 同时授权。上游失败不换账号重发，明确拒绝退还预算，不确定结果保留待核对量。
- 默认镜像更新为 `shenghuo2/novelai-api-proxy:v0.1.6-relay-compat-2`，支持 amd64 和 arm64。从 v0.1.6-relay-compat 升级无新增数据库结构变更；从 v0.1.5 升级仍需按下文备份并迁移至结构版本 4。

## v0.1.6-relay-compat

本版基于主线 v0.1.6，升级自 v0.1.5-relay-compat-3，保留 New API 中转账号、逐模型权限、官方备用账号和逐 key 高步数授权。

### Medium 中转兼容

- Medium 作为 **5 Full** 的模型变体自动兼容，API 使用 `nai-diffusion-5-full-medium` 及 `-inpainting` 重绘型号，沿用原有 5 Full 模型权限。已有账号启用 5 Full 即可使用，控制台保留原有四个模型开关。
- 对齐 Plana-App 的 14 步参数和 Medium 点数系数，支持普通、流式、`/image` 别名、multipart 和持久化任务；请求与响应字节保持原样。
- 文生图走中转站；图生图与重绘走配置的备用官方账号，受原 key 的点数和 Opus 权限约束。14 步不触发高步数补充，未启用 5 Full 或没有所需备用账号时返回 503，不预留预算。
- 中转站按公式参考点数预留，官方备用账号保留保守预算。例如 1024×1536 为中转 26、官方 37；两者均为本地预算，不能视为实际扣费。

### 同步主线改进

- 包含下述 v0.1.6 的额度刷新、SQLite 增量写入、图库查询、旧数据兼容和管理面板改进。
- 额度刷新在生成 FIFO 之外请求上游，修复首次刷新重叠时的空缓存异常，保留中转站的未知余额状态；取消请求会释放队列并清理刷新状态。
- 控制台轮询只取 key 元数据，显式查看时读取单把密钥；旧 `GET /admin/keys` 仍保留明文兼容行为。
- 中转站地址必须显式填写，保留不可撤销计费确认、URL 导航与筛选、独立加载及错误状态、键盘热力图和对比度改进。

### 升级

- 默认镜像标签为 `shenghuo2/novelai-api-proxy:v0.1.6-relay-compat`。
- SQLite 结构版本从 3 升至 4，首次启动自动增加图库索引，保留已有账号、key、账本及归档记录。
- **升级前备份整个 `/data` 卷。** 运行中须用 SQLite 在线备份，或停机后复制完整数据；回退旧镜像时恢复升级前备份。

## v0.1.6

本版基于主线 v0.1.5，更新 Docker 版的性能、稳定性和管理面板。

### 模型兼容

- 支持 `nai-diffusion-5-full-medium` 与 `nai-diffusion-5-full-medium-inpainting`，覆盖同步、流式、`/image` 别名、multipart 和持久化任务。
- 对齐 [Plana-App 的 Medium 适配](https://github.com/shenghuo2/Plana-App/commit/defd400fd6ad1811101930e3f6e5aef008938157)：固定 14 步，使用 Medium 步数系数和 V5 乘数计算参考点数，保留本地保守预留及 Opus 权限、余额保护。客户端参数见 [接入指南](INTEGRATION.md#2-替换图片-api-基址)。

### 性能与稳定性

- 管理额度查询在生成 FIFO 之外请求上游，单次请求最多并发查询 4 个账号；慢查询不会占用生成队列等待网络。
- 丢弃刷新期间发生扣费、人工核对或账号变更的旧快照，避免覆盖本地预计余额。
- 修复多账号首次额度刷新重叠时的空缓存异常，并在请求取消或提前退出时释放队列、清理刷新状态。
- key 与 Opus 账本仅写入变更的记录，保持同一事务内提交或回滚。
- 图库增加筛选索引、复用聚合统计并批量查询分组图片数。
- 将旧 key、旧额度参数及旧 Opus 账本兼容逻辑集中到独立模块，保留旧数据和 API 行为。

### 管理面板

- 页面、密钥搜索、图库筛选及页码、已应用的日志筛选保存在 URL，支持刷新与前进、后退。
- 数据独立加载，区分加载失败和空数据；刷新失败时保留并标记上次成功的数据。
- 密钥轮询只读取元数据，点击查看时才获取单把密钥明文；复制失败时显示可操作的提示。
- 开启“待核对预留全部计费”前确认不可撤销的影响，取消确认不会修改设置。
- 请求日志默认显示全部请求，可按需筛选失败与未确认记录。
- 逐小时热力图提供可用键盘展开的数据表，改善文字对比度和弹窗关闭后的焦点恢复。

### API 兼容与升级

- 新增 `GET /admin/keys?include_secret=false` 和 `POST /admin/keys/{id}/reveal`；原 `GET /admin/keys` 继续为可解密的 key 返回明文，保持旧客户端兼容。
- SQLite 结构版本从 3 升至 4，首次启动自动添加图库组合索引，保留已有 key、用量、设置及归档记录。
- **升级前备份整个 `/data` 卷。** 运行中的实例须使用 SQLite 在线备份，或停机后复制；不能仅复制主 `.sqlite` 文件。
- v0.1.5 无法打开结构版本 4 的数据库。降级时须恢复升级前的完整数据备份。
- 默认镜像标签更新为 `shenghuo2/novelai-api-proxy:v0.1.6`。部署与升级步骤见 [使用指南](docs/USAGE.md)。
