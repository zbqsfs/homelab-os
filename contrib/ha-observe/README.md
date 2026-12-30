# 可选的 Home Assistant 最小只读组件

默认关闭。该目录不含安装脚本、签发好的证书、实际实体或凭据。请先阅读[读取器说明](../../docs/HA-READER.zh-CN.md)。只有在 HA 管理员明确授权、配置已有备份并具备恢复途径时，才手动安装和启用。

## 配置

1. 将 `custom_components/homelab_observe` 放入 HA 配置目录下对应的 `custom_components` 子目录。独立的 `homelab_observe` 数据目录位于 HA 配置目录下，和 `custom_components` 同级。在其中用 [policy.example.json](policy.example.json) 初始化 `policy.json`。不添加 HA 配置项或保持 `enabled` 为 `false` 时不会开启端口。
2. 若准备启用，在该数据目录放置独立私有根 `ca.pem`、含 DNS SAN 的服务器证书链 `chain.pem`、与其匹配的服务器密钥 `key.pem`。目录为 `0700`，文件为 `0600`，仅 HA 进程用户可读。密钥只留在 HA。组件启动时通过内存握手检查证书链、有效期、名称和密钥。
3. 用以下字段建立完整的 `policy.json`。请自行核实注册表绑定，不能凭显示名称推断。合成的 [sample.json](sample.json) 只用来说明两个列表的结构，无法直接启用。
4. 在 HA 的 `configuration.yaml` 中显式加入 `homelab_observe:`，使用 HA 自身的配置检查并按维护计划重启。仅在授权主机上开放选定的独立 TCP 端口。不要做公网转发。现有 HA 主 HTTP 接口无需改动，组件不在其上注册路由。

| 字段 | 含义 |
| --- | --- |
| `enabled` | 显式设置布尔值 `true` |
| `host` | 与读取端一致的小写证书 DNS 名 |
| `bind`、`client`、`port` | 分别为 HA 的单个私网 IPv4、唯一获准的直连读取端私网 IPv4、专用整数端口。禁止通配地址和代理转发 |
| `expires` | 整数 Unix 秒，限定此次授权的截止时间 |
| `ticketSHA256` | 读取端 `ticket-digest` 生成的摘要，不使用 HA 管理令牌 |
| `rooms`、`bluetooth` | 逐项授权的房间和 BTHome 列表，每个最多 64 项，房间不能为空 |

房间 `id`、标签 `id` 及 `name` 是允许展示的别名。房间的 `area_id`、标签的 `device_id` 仅供 HA 在本机核对归属。标签 `roomId` 指向房间别名。每个指标都要指定实际 `entity_id`、实体注册表条目的 `registry_id` 和集成 `platform`。禁用、隐藏、迁移、重名复用或归属不符时拒绝输出。组件只查配置中指定的条目。

- 房间至少有 `presence` 或 `lux`。只接受占用型二值传感器和单位为 lx 的照度传感器。
- 标签的 `battery` 必须来自同一 BTHome 设备，以百分数表示。可选 `freshness` 绑定同一设备的温度实体，结构与 `battery` 相同。只检查时间及类型，不读取温度值。它可证明最近 150 秒内设备仍有上报，允许使用该设备最近记录的电量。需要严格电量上报时效时省略此项。
- 无上报、不可用、恢复缓存及过期数据不补值。正式授权前应通过测试实例核对选定实体及权限边界。

## 关闭与测试

将 `policy.json` 原子替换为禁用示例即可撤销授权。组件每次读取时验证文件状态，另有定时检查，发现更改或授权过期会关闭监听。不会自动重新启用。完整卸载时移除 YAML 项，按维护计划重启，复核专用端口不再监听后移走组件目录，另行保管受保护的数据目录与备份。

在本目录执行 `python3 -B test_policy.py` 可离线验证合成数据、直连来源、权限、过期和归属。此检查不安装或启动 HA，不能代替在目标 HA 版本上的兼容性验收。
