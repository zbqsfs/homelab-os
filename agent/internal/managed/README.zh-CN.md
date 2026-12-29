# 本机单目标执行适配器

仅供隔离的 `hlops` 操作流程调用。网页和观测进程没有这些控制入口。本包不读取站点清单，不自动发现对象，不监听请求，不排程，不安装服务。下列地址、名称和容器 ID 均为虚构示例。禁止将真实配置或令牌写入仓库。

## 目标与权限

以下是操作策略 `operations.json` 中 `targets` 的字段示例。各条目独立。正式策略还需要短期授权、已核对的受保护对象等上层字段。实际使用只保留本次批准的目标。请先在原控制台复核身份、依赖和恢复方式。排除管理链路、供电、安防、存储、网络、控制器自身和其他关键生产对象。

```json
{
  "lamp": {
    "kind": "ha", "id": "light.lab",
    "host": "ha.example", "address": "192.0.2.31", "port": 8123,
    "credential": "HL_MANAGED_HA_TOKEN"
  },
  "vm": {
    "kind": "pve", "node": "lab", "id": "907", "nonCritical": true,
    "host": "pve.example", "address": "192.0.2.32", "port": 8006,
    "credential": "HL_MANAGED_PVE_TOKEN"
  },
  "container": {
    "kind": "nas", "id": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
    "host": "lab.example", "address": "192.0.2.41", "port": 9443,
    "credential": "HL_MANAGED_NAS_TOKEN", "nonCritical": true
  },
  "test-route": {
    "kind": "mihomo", "id": "测试线路", "choices": ["测试节点 A", "测试节点 B"],
    "address": "127.0.0.1", "port": 9090, "credential": "HL_MANAGED_MIHOMO_TOKEN"
  }
}
```

| 来源 | 可选状态 | 固定行为和最小权限 |
| --- | --- | --- |
| HA | `on`、`off` | 仅 `light.*` 和 `switch.*`。GET `/api/states/{id}` 验证对象和可用值。拒绝 `.all`、带成员列表的组及恢复占位实体。POST `/api/services/{domain}/turn_on` 或 `turn_off`，只传单个 entity_id。使用专门的非管理员身份，只授权测试实体。须另行核查关联自动化及设备真实用途。 |
| PVE | `running`、`stopped` | 仅指定节点上的 QEMU 测试 VM。读取 `status/current`，核 VMID，拒绝模板、锁定和异常 QMP 状态。仅 POST `status/start` 或 `status/shutdown`，关机设置 `forceStop=0`、超时 30 秒。核对 UPID 中的节点、动作和 VMID，轮询该任务直到返回 OK，再核 VM 状态。拒绝 root 令牌。专用 API 身份仅在指定 VM 上授予 VM.Audit 和 VM.PowerMgmt，并能读取自己的任务。环境值采用 `用户@域!令牌名=密钥` 格式。 |
| NAS | `running`、`stopped` | 仅独立的[容器桥](../containerbridge/README.zh-CN.md)。使用 64 位小写十六进制容器 ID。GET 必须返回相同 ID、非关键声明及强 ETag。单次 POST 携带 If-Match，只能调用 start 或 stop。客户端不访问 Docker API 或套接字。 |
| Mihomo | `choices` 内的节点名 | 仅本机回环 HTTP。GET `/proxies/{group}` 核实同名手动 Selector，当前值和全部可选值必须可用。PUT 仅传单个 name。排除 GLOBAL 等保留组，不修改运行模式或配置，不中断旧连接。需专用隔离实例或同等授权控制，管理密钥本身可能具备更广权限。 |

`credential` 只填写上表样例中的固定环境变量名。HA、NAS、Mihomo 采用 Bearer。密钥通过操作进程私有环境注入，禁止混用观测凭据或在命令行中传入。HA、PVE 和 NAS 强制 HTTPS，直接连接固定 RFC1918 IPv4 或文档专用测试地址，使用 host 验证系统信任链和证书名称，最低 TLS 1.2。无 DNS 查找、环境代理、重定向或跳过证书检查。单请求上限 10 秒，返回正文上限 512 KiB。错误不带上游响应、凭据和地址。

## 调用和恢复

1. 仅在本机经授权后，用 `hlops check` 复核策略，`read` 核对单个别名，`plan` 指定目标值。计划只是预览。逐项确认当前值、目标值、别名及有效期后才可执行对应的 `apply`。
2. `Target.Validate` 核配置，`Allows` 核可逆值。每次 `Change(ctx, before, after)` 均重新读取，发现原值变化立即返回 `ErrConflict`。只写一次。再次读取并验证精确目标值才能成功。全程最长 60 秒，上层可提前取消。
3. `ErrInvalid` 表示目标或转换不合法，`ErrUnavailable` 表示无法取得可信状态。写入后的网络异常、任务超时、回读不符等返回 `ErrUncertain`。不得重试或自动反向操作。先查看 `audit`，再到原系统确认真实状态及残余任务，按上层流程处理待核记录。
4. 撤销成功记录需要 `undo-plan` 和独立确认。执行反向变更仍须核对当前值，保留他人的更改。撤销只恢复单个可观测状态，无法恢复已中断连接、内存或自动化的副作用。

**并发边界**　HA、PVE 和 Mihomo 原生接口没有原子条件写，最后读与写之间的外部操作无法全部识别。NAS 桥对桥内请求串行校验，不能使 Docker 控制台的独立操作原子化。操作窗口需确保单一操作者，存在其他控制者时保持锁定。测试未证明真实设备、代理分组或上游角色配置安全。

## 离线验收

在 `agent/` 下运行 `GOPROXY=off go test -race -count=1 ./internal/managed ./internal/containerbridge`。内存 HTTP 模拟检查四种来源的精确路径、方法、载荷、回退、旧值冲突、异常任务和未确认结果。额外的 `TestNASBridgeTLSAgreement` 使用临时证书与内存管道串联真实 TLS 客户端、HTTP 服务、容器桥及模拟 Docker 驱动，不绑定网络端口。
