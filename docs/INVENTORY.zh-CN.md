# M0 原版功能盘点与家庭观测版去向

基线为 `b128cd8dc6aab20aa50fb98965334ab30e543b8e`。开始时工作区干净，目标仓库和参考上游的远端 main 均与该提交一致。本文基于源代码静态核对，描述可达入口、依赖与差异，不代表实机验收结果。

原版由 [main.go](../agent/main.go) 启动，通过 [agent.go](../agent/agent.go) 构造完整服务，注册 [routes.go](../agent/routes.go) 中的接口。家庭观测版选用独立的 [homelab-observe](../agent/cmd/homelab-observe/main.go) 入口，复用鉴权库、站点类型和网页资源。原版控制进程与守护服务保留供旧站点运行。两种程序不能互换安装。

| 分类 | 在表中表示的含义 |
| --- | --- |
| 保留 | 可复用原能力，家庭版收紧来源与身份校验 |
| 配置 | 由受限站点配置或本地偏好提供 |
| 改造 | 原调用路径已隔离，按表中范围另行实现 |
| 外接 | 已提供读取契约，动态值需接入相应的受限数据源 |
| 待授权 | 观测版不执行，须重新评估明确的访问或控制授权及恢复条件 |
| 不适用 | 原有硬件、软件或业务假设不成立，改由原管理面处理或保留缺口 |

## 旧版页面和交互

以 [useRouter.ts](../src/hooks/useRouter.ts) 的 `VALID_TABS` 和 [App.tsx](../src/App.tsx) 的模块分发为准，覆盖 12 个模块的 36 个合法页签。左列为模块与页签标识。家庭版入口使用 [render.tsx](../src/features/household/render.tsx) 定义的页面锚点，不使用旧版页面地址。点击节点可查看可用的详情、关联、事件与设备预览。

| 原模块与页签 | 去向 | 条件与差异 |
| --- | --- | --- |
| overview / dashboard | 改造 #overview | 网关上行、下行与分时累计独立于代理视角。路由侧看不到所有二层交换 |
| topology / flow | 改造 #topology | 按实测和声明分别绘制宿主、桥、无线与服务，未知连接不补线 |
| topology / floorplan | 外接 #rooms、#wifi | 房间使用抽象布局，未经批准不使用原户型或走测坐标 |
| clients / list | 改造 #devices | 地址和身份需要 Homeport。详情的 overview、timeline、events、live 对应详情、事件与 #flows，旧日志不导入 |
| clients / bluetooth | 外接 #ble | 需要 HA 蓝牙快照。未关联的蓝牙设备保持独立 |
| hardware / ports | 外接 #hosts、#overview | 物理端口和虚拟接口分开，原机箱、风扇转速及拆解图不套用 |
| hardware / radio | 外接 #wifi | AP 归属可来自地址图，信号、信道和带宽需完整无线快照 |
| timeline / main | 改造 #timeline | 按本项目采样记录 WAN、接入、地址、信号和服务变化 |
| proxy / overview | 改造 #proxy | 当前组、连接、内核累计与可归属速率。地区和域名排行未接入 |
| proxy / policy | 改造 #groups | 运行时组序与选择链。地区、规则维护转原控制器 |
| proxy / flows | 改造 #flows | 仅显示当前连接的有限字段，不返回原始目标，不能清连接 |
| policy / zones | 待授权 #devices、#access | 隔离、角色仅预览，需核同网段可见性和独立恢复 |
| policy / unified | 待授权 #access | 保护清单与关闭原因，未读取原网关全部策略 |
| policy / device | 待授权 #devices | 可看执行点和拒绝原因。限速、排期、配额、暂停均不下发 |
| console / main | 改造 #sources | 手机底栏切换模块，获准原生入口统一列出 |
| speed / wan | 待授权 #speed | 网关至指定服务。需核目标、成本与资源回收 |
| speed / lan | 待授权 #speed | 浏览器至控制台。需单独核实反代吞吐约束 |
| speed / proxy | 待授权 #speed | 指定代理路径，禁止借用全局切换测试 |
| docker / main | 外接 #services、#containers | 区分服务和容器，日志、执行、启停与镜像管理留给原平台 |
| drive / usage | 外接 #storage | 按宿主、池和卷分开展示，禁止跨层合计 |
| drive / files | 待授权 #storage | 默认空根列表，家庭文件内容不开放 |
| drive / wake | 不适用 #storage | 物理唤醒历史由 DSM 负责 |
| drive / smart | 不适用 #storage | 控制台不唤醒磁盘 |
| drive / samba | 不适用 #storage | 共享目录与会话交宿主管理 |
| settings / main | 改造 #sources、#access、#privacy | 检查来源状态、权限和保存期，可暂停、导出或按类清除 |
| settings / firewall | 待授权 #access | 仅说明隔离约束，不替换 fw4 |
| settings / wan | 改造 #overview | 读取动态设备名与拨号状态，拨号交原网关 |
| settings / lan | 外接 #devices | 展示地址证据，不写 DHCP |
| settings / dns | 待授权 #devices | 重写仅预览，不能访问 DNS 明细 |
| settings / portforward | 待授权 #devices | 不改变现有映射，不据配置推断外网可达 |
| settings / ddns | 待授权 #sources | 对外暴露和通知沿用原平台 |
| settings / vpn | 待授权 #access | 不接受整段 VPN 网段作为管理身份 |
| settings / sqm | 待授权 #access | 需先核 tc、现有队列、卸载和冲突 |
| settings / crontab | 待授权 #access | 不维护第二份系统计划任务 |
| settings / ai | 待授权 #access | 不创建机器令牌，不开放 MCP |
| settings / system | 配置 #privacy | 保留主题与语言，系统升级、重启和备份交原平台 |
| 独立测速域名 SpeedHostApp | 不适用 | 不开第二入口，不解除其他站点限额 |
| 登录、退出、会话失效 | 保留 登录页、#privacy | 必须验证来源、反代、Host 与 Cookie，密钥不进浏览器 |
| 全局搜索、状态条和网关快捷面板 | 改造 各列表、#sources | 使用列表筛选、错误状态与原生入口，不恢复旧站点的全局操作 |
| 设备别名、策略编辑、服务维护和删除弹层 | 待授权 详情、#access | 仅读源别名和关系，不写回来源，不执行危险按钮 |

## 后台工作和进程边界

位置以 `agent/` 为根，原版主任务集中在 `agent.go:331–392`。表中将同一任务的并发子步骤按其实际动作分开。调度间隔指原版正常运行时的触发条件，网络失败或休眠可能改变实际采样间距。

| 原任务与位置 | 原版机制及影响 | 家庭观测版 |
| --- | --- | --- |
| main.go、router_budget.go | 参数分发、已安装路由判断、资源限制 | 改造，独立二进制验证专用挂载、cgroup 与凭据后才监听回环 |
| main.go 的 guardian、wan-worker、proxy-worker | 回滚、服务重载或主动测速的独立进程 | 待授权，独立观测程序不分发这些命令 |
| main.go 的 init-auth、session-token | 生成管理凭据或本地会话 | 配置，密钥只在可信环境初始化，不开网页令牌管理 |
| agent.go 的 loadAliases、restoreRates、数据库水合 | 读取旧别名、型号、历史缓存与持久状态 | 改造，使用独立状态目录与数据库，不导入旧策略或认证白名单 |
| agent.go 的 startAuditWorker、internal/ops/audit_log.go | 审计队列和落盘 | 改造，只记录项目允许的事件和流量，不存完整目的访问史 |
| agent.go 的 RestorePersisted、recoverPendingNikkiRollback | 可恢复风扇状态或回写代理配置 | 不适用，不恢复旧硬件或代理配置，发现遗留恢复标记阻止启动 |
| internal/policy/ctl_state.go 的 Restore | 已安装时恢复限制并同步内核 | 待授权，不创建控制执行器 |
| agent.go 的 migrateLegacyToSQLite | 首次迁移旧配置和指标 | 改造，隔离历史库，不擅自迁移外部数据库 |
| internal/store/store.go 的 RunMaintenanceLoop | SQLite 定期维护，约 30 分钟 | 改造，按本项目存储状态、保留期维护 |
| internal/bridge/sync.go 的 RefreshClientSparklinesLoop | 约 45 秒刷新设备小图 | 改造，按新采样窗算设备实时速率，旧小图历史未导入 |
| internal/ops/notify.go 的 Run | 发送通知和重试 | 待授权，不配置通知目标 |
| ops_bridge.go 的 listenForRestores | 监听守护恢复消息 | 待授权，无观测版网络变更。旧事务应先在旧环境完成恢复 |
| internal/policy/zbf_apply.go 的 RunReconciler | 启动即核对规则，约每 30 秒刷新设备，角色变化可增删 nft 表 | 待授权，家庭版不启动 reconciler，不以清空角色代替关闭执行器 |
| collect_ports.go 的 wanStatusWorker | netifd 接口刷新 | 改造，按 wan 来源间隔读取当前接口，不假设固定网卡 |
| telemetry.go 的 portSampler、live_rates.go | 约 2 秒端口采样及 WAN 分时写入 | 改造，物理口和逻辑接口各自建立基线，WAN 只累计一次 |
| telemetry.go 的 backgroundProber | 启动即取异步指标，有活动时约 10 秒，无活动时约 30 秒 | 改造，按来源独立调度，单次快照读取不串行触发远端登录 |
| refreshAsyncMetrics 的 host | 读取 VPN、服务、队列、磁盘与休眠状态 | 外接，宿主与磁盘只取受限投影 |
| refreshAsyncMetrics 的 docker、routes_tools.go 的 toolsTick | 容器统计、磁盘唤醒采样、事务和容器健康审计 | 外接，只读 NAS 与服务投影，未连接 Socket |
| refreshAsyncMetrics 的 ap、collect_wireless.go | SSH 读取终端和射频 | 外接，读 Homeport 与 AC 投影，不启动 SSH |
| collect_deco.go 的 decoPoller | 独立会话登录和退避 | 不适用，不用 Deco 登录独立 AC |
| refreshAsyncMetrics 的 mihomo | 获取规则提供者、内核和运营商信息 | 改造，仅允许固定四个回环读取端点，不查外部运营商 |
| telemetry.go 的 wanProber、wan_probe.go | 约 15 秒进行链路探测，可外发请求 | 待授权，无主动 ping 和预热 |
| telemetry.go 的 fanGuardWorker | 约 15 秒执行热保护，可能触及寄存器 | 不适用，虚机不接管散热 |
| internal/gateway/wan_addresses.go 的 watchWANAddresses | 约 30 秒检查 WAN 地址和拨号变化 | 改造，仅记录状态和接口变更，不导出敏感地址 |
| internal/traffic 的 watchCountryDB | 监听本地地区数据库 | 不适用，当前家庭视图不做目的地解析 |
| internal/traffic/traffic_analytics.go 的 Run | 约 2 秒轮询连接并归因 | 改造，独立读取 Mihomo、nlbwmon 和 conntrack，来源不全时保留缺测 |
| internal/traffic/traffic_storage.go 的 FlushLoop | 异步归档和轮转 | 改造，本地保存分时摘要，存储失败停止采集写入 |
| internal/traffic/ip_vendor.go 的 Run | 初始扫描与约 10 分钟周期探测 | 待授权，不启动目的端扫描 |
| internal/autopilot/cycle.go 的 Run | 约 15 秒检查策略、预热或调整出口 | 不适用，配置和守护交原控制器 |
| telemetry.go 的 telemetryPublisher | 界面活动刷新、空闲设备采样、守护心跳 | 改造，用后台快照与只读流，新程序不发旧 guardian 心跳 |
| routes_observe.go 的 healthSampler | 定时采集链路健康指标 | 改造，显示各源采样时间和错误状态，未测延迟留空 |
| routes_observe.go 的 recoverDNS | 路由安装时可重建 DNS 规则并重载 | 待授权，不创建旧 DNS store |
| internal/hardware/bluetooth.go 的 Loop | 查询触发蓝牙后台读取与本地 HA 关联 | 外接，仅读远端投影 |
| main.go、internal/policy/rescue.go | 另起 LAN TLS 监听，GET /、POST /clear、POST /undo 可查看或解除限制和回退 | 待授权，不监听救援端口，不能依赖普通反代作为独立救援 |
| internal/guardian/guardian.go 的 runLoop、Thermal | 独立恢复、探测、心跳与热保护，可重载网络服务 | 待授权，不安装该守护。若已有旧服务或事务，保留旧恢复链并停止新部署 |
| routes_proxy.go、proxy_delay.go | 请求派生的规则更新、节点探测和并发延迟查询 | 待授权，只展示已有延迟样本 |
| routes_streams.go、internal/gateway/proxy_speed.go | 测速心跳、并行负载、改组和恢复 | 待授权，不接旧测速流 |
| internal/ops/config_change.go、routes_system.go | 请求派生的配置验证、延迟重启和服务操作 | 待授权，变更只能查看预览 |
| main.go 的 shutdownAgent | 最终发布、保存速率和端口历史，关闭归档与数据库 | 改造，停止调度、取消请求并按专用卷健康状态关闭历史库 |
| src/main.tsx、engine/pageUpdate、前端轮询 | 页面更新、可见性刷新、资源缓存与旧数据请求 | 改造，家庭页面仅读聚合结果，敏感响应使用 no-store |
| deploy/deploy-from-mac.sh、原 init 脚本 | 系统升级保留项、内核参数、旧服务和救援健康检查 | 不适用，家庭版使用独立生命周期工具，禁止混用初始化 |

新程序的 [engine.go](../agent/internal/observe/engine.go) 局部调度器按源控制并发、超时、退避和过期。外部快照、Mihomo 与本机采集是独立来源。实际允许的跨机字段见 [数据契约](../agent/internal/projection/README.md)。无主动出站授权时不能把遥测接口设置为任意 URL 或把测速当作被动采集。

## 家庭接口白名单

[server.go](../agent/internal/observe/server.go) 是独立的 HTTP 入口，未调用旧版 `registerRoutes`。下表为家庭程序中对浏览器提供的路径，原版 URL 不自动转发。静态文件和登录前请求也要验证反代及来源。

| 方法与路径 | 用途与权限 |
| --- | --- |
| GET、HEAD / 及允许的静态文件 | 入口和本地资源 |
| GET /api/v1/auth/status | 查询会话状态 |
| POST /api/v1/auth/login | 密码登录 |
| POST /api/v1/auth/logout | 注销会话 |
| GET /api/v1/health | 登录后查询模式、存储和采样推进 |
| GET /api/v1/household | 登录后读取当前投影及本项目历史 |
| GET /api/v1/household/stream | 短时 SSE 新鲜度提示，不触发采集 |
| GET /api/v1/household/export | 仅来源状态、小时汇总和数量 |
| POST /api/v1/household/preferences | 暂停、恢复、按类确认清除项目历史 |
| POST /api/v1/household/preview | 仅说明执行点和拒绝理由，无执行操作 |

## 原版 HTTP 注册清单

从基线非测试 Go 文件提取 `mux.HandleFunc` 和 `registerGet`，沿注册函数追踪到处理器。共 129 个有字面路径的注册点，合并同路径的分方法注册后为 121 项，含静态兜底、MCP 和 Docker 动态前缀。单独救援监听见上表。位置相对于基线 `agent/`。方法列列出实际使用的动词，省略 GET 自动支持的 HEAD。原版 health、telemetry、静态兜底在注册处没有严格限定方法。Docker 前缀后为容器 ID 和动作，GET 读取 logs，POST 可执行 start、stop 或 restart。家庭版全部拒绝这些 Docker 动作。

| 原路径 | 原方法 | 基线注册处 | 分类 | 家庭版用途、边界或阻塞 |
| --- | --- | --- | --- | --- |
| `/` | GET/HEAD | `routes_static.go:16` | 改造 | 静态资源使用白名单，首页注入家庭模式标记 |
| `/mcp` | POST | `routes_mcp.go:12` | 待授权 | 拒绝全部工具与协议协商 |
| `/api/v1/ai/devices` | GET | `routes_services.go:28` | 待授权 | 不向机器客户端提供终端身份 |
| `/api/v1/ai/overview` | GET | `routes_services.go:27` | 待授权 | 不向机器客户端发送摘要 |
| `/api/v1/analytics/traffic` | GET | `routes_reports.go:18` | 改造 | #overview，保留本地分时统计 |
| `/api/v1/audit` | GET | `routes_audit.go:19` | 改造 | #timeline，仅采集指定事件，非系统审计 |
| `/api/v1/auth/login` | POST | `internal/auth/session.go:408` | 保留 | 密码会话，禁止白名单替代 |
| `/api/v1/auth/logout` | POST | `internal/auth/session.go:411` | 保留 | 注销控制台会话 |
| `/api/v1/auth/password` | POST | `internal/auth/session.go:414` | 待授权 | 网页改密关闭，独立初始化与反代密钥轮换需同步 |
| `/api/v1/auth/status` | GET | `internal/auth/session.go:405` | 保留 | 登录态，需可信反代 |
| `/api/v1/autopilot/lane-lock` | POST | `routes_monitoring.go:85` | 不适用 | 不锁定分组 |
| `/api/v1/autopilot/mode` | POST | `routes_monitoring.go:48` | 不适用 | 不切自动出口 |
| `/api/v1/autopilot/probe` | POST | `routes_monitoring.go:76` | 不适用 | 不预热代理 |
| `/api/v1/autopilot/status` | GET | `routes_monitoring.go:40` | 不适用 | #groups，控制归 PCC |
| `/api/v1/bluetooth/alias` | POST | `internal/hardware/bluetooth.go:471` | 待授权 | 不修改蓝牙别名或注册表 |
| `/api/v1/bluetooth/devices` | GET | `internal/hardware/bluetooth.go:457` | 外接 | #ble，需获准 HA 蓝牙快照 |
| `/api/v1/clients/alias` | POST | `routes_devices.go:22` | 待授权 | 保留来源别名，不改外部地址簿 |
| `/api/v1/clients/audit` | GET | `routes_reports.go:76` | 改造 | #timeline，仅显示本项目采集的事件 |
| `/api/v1/clients/throughput` | GET | `internal/bridge/sync.go:356` | 改造 | #devices，按完整身份和同窗差值显示 |
| `/api/v1/clients/wol` | POST | `routes_policy6.go:282` | 待授权 | 禁发唤醒包 |
| `/api/v1/control/clear` | POST | `routes_control.go:139` | 待授权 | 不清除现有设备限制 |
| `/api/v1/control/device` | POST | `routes_control.go:137` | 待授权 | 暂停和解除需 nft 与独立恢复 |
| `/api/v1/control/diagnose` | GET | `routes_control.go:145` | 待授权 | 主动诊断需要目标许可 |
| `/api/v1/control/emergency` | POST | `routes_control.go:138` | 待授权 | 紧急解除需独立救援鉴权 |
| `/api/v1/control/prepare` | POST | `routes_control.go:136` | 待授权 | #devices 仅预览，不发控制票据 |
| `/api/v1/control/role` | POST | `routes_control.go:141` | 待授权 | 角色不能根据设备分组自动赋值 |
| `/api/v1/control/status` | GET | `routes_control.go:133` | 改造 | #access，显示保护范围，不宣称内核生效 |
| `/api/v1/control/trust` | POST | `routes_control.go:142` | 待授权 | 不登记新设备信任 |
| `/api/v1/control/upnp` | GET | `routes_control.go:152` | 待授权 | UPnP 租约交网关检查 |
| `/api/v1/control/upnp/revoke` | POST | `routes_control.go:153` | 待授权 | 不撤销映射 |
| `/api/v1/control/wol` | POST | `routes_control.go:140` | 待授权 | 禁发唤醒包 |
| `/api/v1/dhcp/ledger` | GET | `routes_observe.go:93` | 外接 | #devices，依赖 Homeport 身份与租约字段 |
| `/api/v1/dhcp/static` | POST | `routes_devices.go:59` | 待授权 | #devices 预览，网关 DHCP 保留 |
| `/api/v1/dns/lookup` | GET | `routes_lookup.go:17` | 待授权 | 会触发 DNS 查询 |
| `/api/v1/docker/` | GET/POST | `routes_docker.go:21` | 不适用 | 禁接 Socket，详情改用 #containers |
| `/api/v1/files/batch-rename` | POST | `routes_filewrites.go:97` | 待授权 | 禁止重命名 |
| `/api/v1/files/delete` | POST | `routes_filewrites.go:98` | 待授权 | 禁止删除 |
| `/api/v1/files/list` | GET | `routes_files.go:33` | 待授权 | 文件名隐私，需单独测试共享 |
| `/api/v1/files/mkdir` | POST | `routes_filewrites.go:99` | 待授权 | 禁止创建目录 |
| `/api/v1/files/move` | POST | `routes_filewrites.go:100` | 待授权 | 禁止移动 |
| `/api/v1/files/raw` | GET/HEAD | `routes_files.go:34` | 待授权 | 禁止下载文件内容 |
| `/api/v1/files/roots` | GET | `routes_files.go:32` | 不适用 | 默认无文件根，#storage 只显示卷摘要 |
| `/api/v1/files/upload` | POST | `routes_filewrites.go:101` | 待授权 | 禁止上传 |
| `/api/v1/floorplan/config` | GET | `routes_floorplan.go:93` | 不适用 | 不导入旧底图，#rooms 抽象布局 |
| `/api/v1/floorplan/pins` | GET/POST | `routes_status.go:16` | 不适用 | 不复用旧点位和坐标 |
| `/api/v1/floorplan/presence` | GET | `routes_floorplan.go:96` | 外接 | #rooms，依赖远端 HA 区域投影 |
| `/api/v1/floorplan/surveys` | GET/DELETE | `routes_floorplan.go:95` | 待授权 | 不读取或删除旧走测数据 |
| `/api/v1/floorplan/surveys/capture` | POST | `routes_floorplan.go:94` | 待授权 | 走测要求可信信号和获准点位 |
| `/api/v1/floorplan/surveys/mark-moved` | POST | `routes_floorplan.go:97` | 待授权 | 不修改既有记录 |
| `/api/v1/gateway/exposure` | GET | `routes_observe.go:92` | 待授权 | 监听与防火墙仅限受控预检 |
| `/api/v1/gateway/wan-events` | GET | `routes_observe.go:94` | 改造 | #timeline，记录状态变化，不公开地址详情 |
| `/api/v1/health` | GET | `routes_status.go:15` | 改造 | 仅登录后 GET，读本地存储和采样状态 |
| `/api/v1/ip-vendors` | GET | `routes_monitoring.go:15` | 不适用 | 不输出原始目的 IP 及厂商列表 |
| `/api/v1/ip-vendors/scan` | POST | `routes_monitoring.go:30` | 待授权 | 不探测目的端 |
| `/api/v1/lan-speed/down` | GET | `routes_speed.go:20` | 待授权 | 禁止消耗下载流量 |
| `/api/v1/lan-speed/ping` | GET/HEAD | `routes_speed.go:19` | 待授权 | #speed，内网目标需单独授权 |
| `/api/v1/lan-speed/up` | POST | `routes_speed.go:21` | 待授权 | 禁止消耗上传流量 |
| `/api/v1/mcp/config` | GET/POST | `internal/auth/token_routes.go:28` | 待授权 | 不读写机器接口开关 |
| `/api/v1/mihomo/connections/close` | POST | `routes_proxy.go:20` | 待授权 | #flows 不删除连接 |
| `/api/v1/mihomo/delay` | POST | `routes_proxy.go:19` | 待授权 | #groups 取现有结果，不批量探测 |
| `/api/v1/mihomo/mode` | POST | `routes_proxy.go:18` | 待授权 | #proxy 仅读模式，不切换 |
| `/api/v1/mihomo/rules/update` | POST | `routes_proxy.go:21` | 待授权 | 规则由原控制器发布 |
| `/api/v1/mihomo/select` | POST | `routes_proxy.go:17` | 待授权 | 选择器由 OpenClash 管理 |
| `/api/v1/nikki/action` | POST | `routes_nikki.go:34` | 不适用 | OpenClash 自管，不启停 Nikki |
| `/api/v1/nikki/dns-rewrites` | POST | `routes_observe.go:103` | 不适用 | 不同步 Nikki 混入配置 |
| `/api/v1/nikki/rules` | GET/POST | `routes_nikki.go:35` | 不适用 | 不读取或重写 Nikki 模板 |
| `/api/v1/notify` | GET/POST | `internal/ops/notify.go:536,543` | 待授权 | 不保存或向外发送通知 |
| `/api/v1/notify/test` | POST | `internal/ops/notify.go:575` | 待授权 | 禁止测试通知 |
| `/api/v1/observe/dns/queries` | GET | `routes_observe.go:97` | 待授权 | 保护历史访问隐私 |
| `/api/v1/observe/health` | GET | `routes_observe.go:95` | 改造 | #sources，检查采样新鲜度，不主动探测 |
| `/api/v1/observe/overview` | GET | `routes_observe.go:96` | 改造 | #overview，分源聚合快照 |
| `/api/v1/observe/topology/events` | GET | `routes_observe.go:98` | 改造 | #timeline，按身份关联变化 |
| `/api/v1/ping` | POST | `routes_history.go:20` | 待授权 | 目标审批前关闭 |
| `/api/v1/policy/device-control` | GET/POST/DELETE | `routes_policy6.go:284` | 待授权 | #devices 预览，限速、排期和配额需独立恢复 |
| `/api/v1/policy/zones` | GET/POST | `routes_policy6.go:286` | 待授权 | #devices 预览，避免混淆同网段和路由隔离 |
| `/api/v1/ports/history` | GET | `routes_status.go:17` | 改造 | #overview 记录 WAN 速率，其他端口历史待接 |
| `/api/v1/proxy-speedtest` | POST | `routes_speed.go:23` | 待授权 | 禁止代理测速与改路 |
| `/api/v1/proxy-speedtest/stream` | GET | `routes_streams.go:42` | 待授权 | GET 可能临时切换测速组 |
| `/api/v1/radios` | GET | `routes_status.go:18` | 外接 | #wifi，需快照提供射频字段 |
| `/api/v1/recovery` | GET/POST | `internal/ops/config_change.go:220,223` | 待授权 | 禁用旧网络事务入口，待恢复时阻止新服务启动 |
| `/api/v1/security/radar` | GET | `routes_reports.go:42` | 待授权 | 不读取完整连接轨迹或域名 |
| `/api/v1/service` | POST | `routes_system.go:31` | 待授权 | 不启停系统服务 |
| `/api/v1/services` | GET/POST | `routes_services.go:24` | 外接 | #services 读可见目录，不写注册表 |
| `/api/v1/services/bind` | POST | `routes_services.go:25` | 待授权 | 关联取声明 ID，不修改原记录 |
| `/api/v1/services/delete` | POST | `routes_services.go:26` | 待授权 | 不删除登记 |
| `/api/v1/speed-history` | GET/POST/DELETE | `routes_history.go:18` | 待授权 | 不保留、导入或删除旧测速记录 |
| `/api/v1/speedtest` | GET/POST | `routes_speed.go:22` | 待授权 | 禁止网关外网测试 |
| `/api/v1/speedtest/stream` | GET | `routes_streams.go:41` | 待授权 | GET 也能触发实际外网测速 |
| `/api/v1/system/backup` | GET | `routes_system.go:35` | 待授权 | 生成或下载系统备份涉及凭据 |
| `/api/v1/system/config-restore` | POST | `routes_tools.go:32` | 待授权 | 不覆盖系统配置 |
| `/api/v1/system/cpufreq` | GET/POST | `routes_gateway_ops.go:106,107` | 不适用 | 虚拟机不调宿主 CPU |
| `/api/v1/system/crontab` | GET/POST | `routes_gateway_ops.go:112,113` | 待授权 | 不读写系统计划任务 |
| `/api/v1/system/db-stats` | GET | `internal/bridge/sync.go:359` | 改造 | #sources，仅反馈本项目存储异常 |
| `/api/v1/system/dns-rewrites` | GET/POST | `routes_observe.go:101` | 待授权 | #devices 预览，DNS 写入交网关 |
| `/api/v1/system/fan` | GET/POST | `routes_system.go:33` | 不适用 | 无物理风扇控制 |
| `/api/v1/system/hd-idle` | GET/POST | `routes_gateway_ops.go:108,109` | 不适用 | 磁盘休眠策略交 DSM |
| `/api/v1/system/ota` | GET/POST | `routes_gateway_ops.go:114,115` | 待授权 | 不查公网版本或安装固件 |
| `/api/v1/system/port-forwards` | GET/POST | `routes_gateway_ops.go:104,105` | 待授权 | #devices 仅预览，防火墙交网关 |
| `/api/v1/system/reboot` | POST | `routes_system.go:36` | 待授权 | 不重启 |
| `/api/v1/system/samba-shares` | GET/POST | `routes_gateway_ops.go:110,111` | 不适用 | 不新增 Samba |
| `/api/v1/system/sqm` | GET/POST | `routes_system.go:32` | 待授权 | 不覆盖队列 |
| `/api/v1/system/sqm-mode` | GET/POST | `routes_control.go:150` | 待授权 | 交网关，防队列冲突 |
| `/api/v1/system/wan-reconnect` | POST | `routes_system.go:34` | 待授权 | 不重拨 |
| `/api/v1/telemetry` | GET/HEAD | `routes_status.go:20` | 改造 | #overview，改用 household 快照，不给旧任务续期 |
| `/api/v1/timeline` | GET | `routes_timeline.go:66` | 改造 | #timeline，设备和服务变化按来源记录 |
| `/api/v1/tokens` | GET/POST | `internal/auth/token_routes.go:15` | 待授权 | 机器令牌列表与签发关闭 |
| `/api/v1/tokens/revoke` | POST | `internal/auth/token_routes.go:25` | 待授权 | 机器令牌撤销关闭，旧站点按原流程处置 |
| `/api/v1/tools/caddy/routes` | GET | `routes_tools.go:26` | 不适用 | 入口沿用既有反代 |
| `/api/v1/tools/capture` | GET/POST | `routes_tools.go:34` | 待授权 | 不抓包、不提供抓包下载 |
| `/api/v1/tools/confirm` | POST | `routes_tools.go:22` | 待授权 | 无可执行变更，不签发危险操作确认 |
| `/api/v1/tools/conntrack` | GET | `routes_tools.go:33` | 改造 | #devices 只取连接汇总 |
| `/api/v1/tools/docker/history` | GET | `routes_tools.go:24` | 外接 | #containers 仅看当前快照 |
| `/api/v1/tools/docker/inspect` | GET | `routes_tools.go:25` | 不适用 | #containers 仅展示字段白名单 |
| `/api/v1/tools/docker/logs/stream` | GET | `routes_tools.go:23` | 待授权 | 禁止查看日志全文 |
| `/api/v1/tools/mdns` | GET | `routes_tools.go:36` | 待授权 | 关闭主动发现 |
| `/api/v1/tools/snapshots` | GET/POST | `routes_tools.go:31` | 待授权 | 不操作原网关快照 |
| `/api/v1/tools/storage/samba` | GET | `routes_tools.go:30` | 待授权 | 不展示共享会话 |
| `/api/v1/tools/storage/smart` | GET | `routes_tools.go:29` | 不适用 | 不为 SMART 唤醒休眠盘 |
| `/api/v1/tools/storage/usage` | GET/POST | `routes_tools.go:27` | 外接 | #storage 只显示卷摘要，不扫描目录 |
| `/api/v1/tools/storage/wake` | GET | `routes_tools.go:28` | 不适用 | 磁盘唤醒历史交 DSM |
| `/api/v1/tools/traceroute/stream` | GET | `routes_tools.go:35` | 待授权 | GET 会主动发包 |

## T06 主动测速的隔离验证

[probe_lab_test.go](../agent/internal/observe/probe_lab_test.go) 只在 Go 测试二进制内运行。在 `agent/` 执行 `go test -count=1 -v -run '^TestT06' ./internal/observe` 可重现。客户端只允许拨入当前测试进程创建的回环端口，不跟随重定向。两条路径分别直连合成测量端和经过固定的本地中继，均使用原网关库的 `NewProxyBenchClient` 和 `TrafficMeter`，不启动外网测速 worker。

| 路径 | 上传正文 | 下载正文 | 客户端 HTTP 发送 / 接收 | 中继收到请求 |
| --- | ---: | ---: | ---: | ---: |
| 直连回环 | 131072 B | 393216 B | 131249 / 393419 B | 0 |
| 经固定回环中继 | 131072 B | 393216 B | 131293 / 393506 B | 2 |

上表为一次隔离采样读数。HTTP 计量包含请求和响应头，端口或库版本变化可能影响开销。正文大小由发送和接收端交叉核对。单位换算另用固定一秒窗口验证 WAN 和代理采样器。挂起任务期间，第二个任务被实验并发限制拒绝。取消后，客户端和测量端均观察到取消，随后复用同一任务槽完成下载。上述用例连续十轮通过。

结论为**隔离通过**。范围限于回环收发、选定中继、计量和测试任务的取消。未验证真实浏览器吞吐、nginx 大流量缓冲、外部测速服务器、Mihomo 实际节点或生产作业的 cgroup 回收。家庭版运行时没有开启测速接口。
