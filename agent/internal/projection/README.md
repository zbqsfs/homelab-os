# 家庭观测数据契约

`projection` 只做解析和关联，采样调度、过期判断和接收时间由 [observe](../observe) 负责。每个源独立停用。删除对应的 `observe.json.sources` 项并校验配置后重启即可停止该源采集。完整合成输入见 [inputs.json](testdata/inputs.json)，输出字段和可空值见 [model.go](model.go)。

## 接入前提

下表列出控制台对每个源所需的最大读取范围。新增的四个 `/v1/` 路径属于本项目定义的兼容接口。需先单独授权原采集器提供兼容快照，再启用相应数据源。当前没有改动任何外部项目，也没有验证实机协议。不要把设备管理口直接填到这些快照地址。

| 源 | 仅允许读取 | 凭据和边界 |
| --- | --- | --- |
| ips | Homeport `GET /api/ips`，取地址、设备和接入证据 | 核实来源 ACL、证书和 vhost。不能伪造代理头 |
| nav、status | Homeport `GET /api/nav`、`GET /api/status`，按服务 ID 关联 | 不查询管理清单，不访问健康检查目标，不触发自愈 |
| ac | `GET /v1/ac`，单控制器的 AP 清单、射频与终端关联 | 复用已有采集会话，仅传显示字段。禁止传入 AC 密码、会话、无线密钥 |
| pve | `GET /v1/pve`，宿主、虚拟机、接口和卷摘要 | 不需 PVE 用户、票据、启停权限或直通配置 |
| nas | `GET /v1/nas`，存储、VMM 和容器摘要 | 不需 Docker Socket、日志、inspect、环境、挂载路径或文件清单 |
| ha | `GET /v1/ha`，按允许清单投影区域传感器与蓝牙设备 | 不需 HA 长效令牌、数据库、注册表原件、MQTT 权限或服务调用 |
| version、configs、proxies、connections | Mihomo 回环地址的 `GET /version`、`/configs`、`/proxies`、`/connections` | 环境注入 `MIHOMO_SECRET`。此凭据可能拥有控制权，须由网关保护，接口调用限定为读取 |

跨机使用固定内网地址与验证证书的 HTTPS 域名。按源限定路径和访问范围，可单独注入 `HL_<大写源名>_TOKEN`，如 `HL_AC_TOKEN`，服务端以 Bearer 发送。只配置变量名。原始响应不应包含凭据，未经投影的字段不会转发给浏览器。响应应为 HTTP 200 及 4 MiB 以内 JSON。拒绝访问应返回 401 或 403，待凭据纠正并重启后再试。禁止把服务入口当作抓取目标。

## 通用字段

- `ips/ac/pve/nas/ha` 提供源采样时间 `updated`。支持 Unix 秒、毫秒或带时区的 RFC 3339。可设置 `stale:true` 使整个来源立即失效。`nav/status` 可选源时间，缺失时用接收时间计算新鲜度。服务巡检时间另看 `last_check_ts`。所有输出时间均为 Unix 毫秒。
- 四个新增投影源使用 `version:1`。ID 由字母、数字、下划线、点、冒号和短横线构成，最多 128 字节，建议短且无敏感信息。集合没有成员时传空数组，必需数组缺失、ID 重复或关联关系不完整会拒收对应快照。
- 数值单位为字节、秒、百分数、Mbps、MHz、dBm 或 lux。缺测时省略。未知状态不等于离线。显示名按不可信文本处理，不能包含 URL 或控制字符。

## 设备与无线

- `ips.rows[]` 使用 `ip / plan / label / fixed / mismatch / devices[]`。设备需完整单播 MAC，归一化后形成 `device:<mac>`。私有 MAC 不按厂商、名称或 IP 合并。缺少有效 MAC 的地址行不进入设备列表，也不会创建可管控身份。别名 `alias` 优先，`groups` 和来源 `sources` 分开。记录仅有 `history` 时保留历史归属，不占当前地址。
- `since` 表示当前使用者持有该地址的开始时间，`expires` 表示租期结束时间。无可靠开始时间时不把旧连接关联到设备。仅租约、`STALE` 邻居、`ha.available/total`、运行但网络未连接的容器均不证明在线。正向证据包括 `REACHABLE`、30 秒内的 `bridge_age`、`running && network_connected` 或有效无线关联。地址复用冲突保留候选方且暂停计量归属。
- `wifi.ap` 和 `wifi_absent` 表示当前关联名及缺报。`managed_ap` 可为 true 或带 `id/name/online` 的对象。Homeport 单源只能显示可确认的 AP 归属和状态，相同 AP 名无法唯一定位时不画连接。报告方应对不完整的采样标旧。无线缺报不表示有线。若使用静态 AP 布局，`site.apNodes[].id` 应与快照 AP ID 相同。
- 标准 AC 投影提供 `controller`、`summary`、`aps[]`、`clients[]`。逐台 AP 使用稳定 `id`、`name`、`status` 和可选的 `mac/model/ip/radios`。终端至少给出完整 `mac`、`apId`。汇总数必须与 AP 总数、在线 AP 数、唯一关联数一致，不能归属离线 AP。射频和关联字段可见样例。RSSI 表示 AP 收到的信号，缺失时不推测。
- 同一个接口也可提供 [SLP 受限表分页样例](testdata/slp.json) 的 `pages`，与标准清单二选一。只接受固定六个模块与表组合、`method=get`、从 0 连续的 `offset` 和一致 `total`。每行允许一层动态键，百分号编码仅解码一次。按 `entry_id` 匹配配置与实际 AP 表。数字状态 2 和 0 分别按在线和离线处理，其余编码拒收。实际固件字段和状态码均待核实。客户端 `ap_id` 优先，只有同一采样内 AP 名唯一时才用 `ap_name` 解析。多条 `rf_entry` 需要明确唯一的 `active=1`，否则不显示信号。`connect_time` 需由采集方确认为秒。快照关联变化仅说明两次采样之间出现变化，无法证明无缝漫游。
- 只提供快照读取，不向 AC 发起 SLP 登录、重试或直接控制。若现有采集器不能增加字段，保留 Homeport 能提供的内容并标记缺失。会话失效由采集端处理。

## 宿主、服务与自动化

- `pve/nas.hosts[]` 作为根，`vms[].hostId` 指向同一来源中的宿主。接口可用 `vmId` 和 `bridgeId` 双重表达承载与二层连接。`speedMbps` 只填实测协商值。卷摘要按 `kind` 区分物理盘、池、卷和虚拟盘，分别展示，不跨层加总。
- NAS 容器通过 `id/hostId/project/service` 明确归属，回退项显式设置 `standby`。仅 `network=macvlan` 可带独立 LAN 地址。额外给出完整 MAC、运行态与 `networkConnected:true` 才可作为独立在线端点。端口字段只接受已发布的端口数字及可选的 `/tcp` 或 `/udp`。
- `nav.services[].id` 只与 `status.services[].id` 关联。`hostId` 为带命名空间的宿主或 VM ID，`containerIds` 对应 NAS 侧声明，缺少关联时不按服务名或 URL 推断。`visible:false` 或已停用项跳过。目录或巡检项声明 `display_only` 时只显示状态。可点入口要求显式可见、HTTPS、`serviceHosts` 精确批准域名和端口、无用户信息、查询参数或片段，路径只允许首页、`/ui`、`/ui/`、`/nav`。
- Homeport 兼容字段按非空顺序选取。服务分组用 `group` 或 `category` 匹配 `groups[].id`，标题用 `name` 或 `title`。入口用 `url` 或 `url_lan`。先选字段再校验入口，显式填写的不合规 URL 不能借备用字段放行。采集器不会访问这些链接。
- `ha.rooms[].id` 对应 HA 的稳定 `area_id`。上游只投影获准的实体，按稳定实体 ID 和区域 ID 产生 `presence/lux/status/updatedAt`，缺数据时使用 `unknown/unavailable/no_update`。仅 `available` 时展示读数，实测 false 和零保留。`bluetooth[].id` 使用注册表设备 ID，`source` 表示上报方，`roomId` 指向区域。站点 `roomPresence` 仅按区域 ID 完整匹配，映射冲突保留源 ID。不会从房间或蓝牙生成 LAN 客户端。
- 静态图由 `topology.nodes/edges`、`switches` 和 `apNodes` 构成。动态节点命名空间有 `pve:`、`vm:`、`nas:`、`vmm:`、`ac:`、`ap:`、`container:`、`service:`、`device:`。同 ID 以实测优先，手填只作为声明。交换与管理共用一台控制器时在交换机条目使用相同的 `ac:<id>`。每个节点只声明一次。静态自环、缺失父节点及重复 ID 均被拒绝。

## 代理

运行时 `GLOBAL.all` 控制组序，未指定顺序的组按名称补在后面。沿当前 `now` 选择解析，遇到循环、缺失或 32 跳上限终止。实际出口读取连接自己的 `chains[0]`，未识别、拒绝、明确直连和可归属代理分开。无数据时不替换为全部代理或 WAN 差额。连接只保留来源、协议、实际链及字节数，不返还目标地址、域名、请求内容或原始连接 ID。

## 离线验证

从 `agent` 目录执行 `go test -count=1 -cover ./internal/projection`。两个 JSON 文件均为固定时钟下的合成样本，绝不能当作生产数据源。上线前需逐源核对实际字段、时间、分页、身份、权限、同窗读数和缺报行为。
