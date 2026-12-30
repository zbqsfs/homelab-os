# 六路投影及 Mihomo 只读接入

两个命令都由[家庭观测版套件](SUITE.zh-CN.md)构建、配对并管理。首次安装时，`hl-inputs` 的三组外部来源全部关闭。`hl-mihomo-read` 缺少配置时等待，不调用 UCI 或连接控制器。它们都不提供监听端口，不执行部署、切换策略、测速或设备扫描。

## 单独构建与离线自检

在仓库根目录进入 `agent`，按 `go.mod` 选用 Go 版本。下面的构建只使用已准备好的依赖缓存，二进制输出至新的临时目录。发布或升级请走套件流程，手动覆盖程序会破坏套件的完整性检查。

```sh
cd agent
umask 077
out="$(mktemp -d)" || exit 1
export GOPROXY=off
go test ./cmd/hl-inputs/... ./cmd/hl-mihomo-read
go vet ./cmd/hl-inputs/... ./cmd/hl-mihomo-read
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$out/" ./cmd/hl-inputs ./cmd/hl-mihomo-read
```

可移植测试用合成样本、内存管道和临时生成的证书验证 HTTPS、字段过滤、撤回和越权拒绝。Linux 文件权限测试仅在隔离的 Linux 环境以 root 运行时完整执行，使用临时目录，不需要实际控制器或采集目标。

## 目录、身份和命令

- Linux 目标机使用独立 ext4 专盘 `/mnt/hl-data` 和 tmpfs `/tmp`。需要 DMI 产品 UUID、`openat2`、`renameat2` 和 root 运行环境。以下目录与文件均属 `root:root`。程序和扩展目录权限为 `0700`，配置、票据、证书、种子和发布文件为 `0600`，普通文件只允许单个硬链接。禁止软链接和嵌套挂载。
- 两个程序分别位于 `/mnt/hl-data/hl-inputs/` 和 `/mnt/hl-data/hl-mihomo-read/`。各目录独立保存配置与本地生成的 `<来源>.seed`。每份种子是 32 字节二进制私密材料。套件维护 `/mnt/hl-data/hl-collector/sources.json`，绑定本机身份和每路唯一的 Ed25519 公钥。无需手工初始化或编辑公钥清单。
- 只有经过字段筛选、验证和签名的结果进入 `/tmp/hl-collector/<来源>.view`。视图仍可包含设备名称、地址、流量和出口名称，按敏感数据保护。原始响应、凭据和配置不应提交到仓库或粘贴进日志。

| 操作 | 六路读取器 | 本机读取器 |
| --- | --- | --- |
| 本地预检，不调用采集目标 | `hl-inputs check` 打印 `disabled` 或 `enabled N` | `hl-mihomo-read check` 成功打印 `OK` |
| 单次读取并保留有效结果 | `hl-inputs once` | `hl-mihomo-read once` |
| 常驻，由套件的 `homelab-collect` 管理 | `hl-inputs run` | `hl-mihomo-read run` |
| 取公钥 | `hl-inputs public ID` | `hl-mihomo-read public` |
| 仅初始化不存在的种子 | `hl-inputs init ID` | `hl-mihomo-read init` |
| 仅撤回自己签名的结果 | `hl-inputs withdraw ID` | `hl-mihomo-read withdraw` |

`ID` 限于 `ips`、`ac`、`nav`、`status`、`pve`、`nas`。`N` 表示启用的 HTTP 路径数，全部启用是 5，生成 6 路投影。全关时六路读取器拒绝 `once` 和 `run`。常驻进程与单次采集、初始化、撤回互斥。预检成功只代表本地条件满足，不能用来确认对端在线或业务数据正确。

## 外部六路

`hl-inputs/endpoint.json` 的[初始模板](../agent/cmd/hl-inputs/endpoint.example.json)如下。上限 1024 字节，必须保留这五个字段。`interval` 是每轮结束后的等待秒数，允许 15 至 60 的整数。

```json
{"version":1,"interval":30,"home":"off","pve":"off","nas":"off"}
```

单独启用一组时，将该组的 `"off"` 替换为包含以下四个字段的对象。禁止重复键、未知字段和 URL。

| 字段 | 值 |
| --- | --- |
| `trust` | `private` 使用同一目录的 `<组名>.pem`。只有 `home` 可选 `system` 使用系统信任根。 |
| `address` | 运营方事先核准的固定 RFC 1918 私网 IPv4 字符串。直接拨号，不查 DNS。 |
| `host` | 证书覆盖的小写 ASCII 主机名，或与 `address` 完全相同的 IP 字符串。用于证书校验和 HTTP Host。 |
| `port` | 1 至 65535 的整数。不同组不能复用相同的地址和端口组合。 |

`private` 要求一个有效期内、自签名、可签发证书的根 CA，单个 PEM 文件不超过 16 KiB。连接使用 HTTPS，最低 TLS 1.2，拒绝代理、跳转、Cookie、压缩和非 JSON 响应。每次读取上限 4 MiB，超时 9 秒。

| 组 | 固定 GET 路径 | 对端契约 | 结果过期时间 |
| --- | --- | --- | --- |
| `home` | `/api/ips` | `rows` 地址与设备列表。`observers`、控制器、在线 AP、关联终端与匹配数一致时额外生成 `ac`。无线证据不足时保留有效 `ips`，撤回 `ac`。 | 两路各 150 秒 |
| `home` | `/api/nav` | `groups` 与 `services` 列表，去除服务 URL 和其他未授权字段。 | 300 秒 |
| `home` | `/api/status` | `services` 列表，包含状态与检查时间。 | 180 秒 |
| `pve` | `/v1/pve` | 版本 1，`hosts`、`vms`、`interfaces`、`volumes` 非空列表。 | 180 秒 |
| `nas` | `/v1/nas` | 版本 1，`hosts` 和 `volumes` 非空列表。 | 300 秒 |

对端需提供符合上述契约的受限只读投影。原生虚拟化或存储管理 API 不能直接使用。每个响应必须有真实的 `updated`，可用 Unix 秒、毫秒或 RFC 3339 时间。原时间戳保留，过期、未来时间、`stale` 非假值以及带 `auth` 字段的响应被拒绝。最小合成响应参见[测试中的 sample 函数](../agent/cmd/hl-inputs/inputs_test.go)。

`home` 不发送身份票据，应在服务侧限制可读客户端与路径。`pve` 和 `nas` 各使用独立 `<组名>.ticket`，由对应受限接口的管理员通过可信通道配置。格式为 `hli1_` 加 32 个随机字节的无填充 Base64url 编码，共 48 个 ASCII 字节，无换行。票据仅通过 `X-HomeLab-Read` 请求头发送给本组，禁止共用、替换为管理令牌或作为命令行参数。认证拒绝或 TLS 身份校验失败时，受影响的读取任务停止。排障后由管理员重新启动采集服务。

## 本机 Mihomo

适用于已运行 OpenClash 的 Linux amd64 主机。程序不会安装或启动核心。只有确认本机已有可授权的控制器、受信任的核心与 UCI 程序时，才在 `hl-mihomo-read/` 新建 `endpoint.json`。文件上限 1024 字节，只允许下列四个字段。

| 字段 | 取值依据 |
| --- | --- |
| `version` | 整数 1 |
| `port` | 已有控制器端口，1 至 65535 的整数，必须与 `openclash.config.cn_port` 一致。 |
| `coreSha256` | 经独立核验的 `/etc/openclash/core/clash_meta` 二进制的 SHA-256，小写 64 位十六进制字符串。 |
| `uciSha256` | 经独立核验的 `/sbin/uci` 二进制的 SHA-256，同样格式，两者不能相同或全零。 |

两个程序要求 `root:root 0755`，`/etc/config/openclash` 要求 `root:root 0600`。已有文件不符合条件时保持缺测，避免为适配采集而修改生产服务。不要把控制器口令写进读取器配置。只通过固定 UCI 查询读取端口和 `openclash.config.dashboard_password`。程序核对核心文件、唯一进程、监听套接字及建立连接后的服务端套接字归属，仅经 IPv4 回环访问控制器，不接受外部地址。

每 2 秒一轮，总超时 1.8 秒。按顺序只读 `/version`、`/configs`、`/proxies`、`/connections`，只保留版本、模式、代理与分组、最近一次已有延迟、连接计数所需的流量与来源字段。连接 ID 仅保留摘要，丢弃目标、域名和凭据。四项共用一份签名，按轮次开始时间计算，8 秒过期。任何一项缺失均撤回整组，常驻时等待下一轮。已有核心或 UCI 升级后需重新核准对应摘要。

## 变更和恢复

1. 在授权维护窗口执行，先留存私有配置的受保护副本。切勿在套件安装、升级或卸载事务期间编辑配置。修改前停止 `/etc/init.d/homelab-collect` 管理的采集服务，确认读端均已退出。此操作会短暂影响其他采集来源。
2. 在各自目录写入经过核验的参数，避免额外备份文件和临时文件留在扩展目录。保持原有种子和配对清单。执行两个 `check` 命令。失败时恢复先前配置后复核，不放宽权限或证书验证。
3. 启动 `homelab-collect`，运行套件 `verify`，再单独核查页面来源、采样时间与实际数据。正常停止时各进程撤回自己的投影。签名或权限异常的文件拒绝自动覆盖和删除，需先调查归属。
4. 撤销时恢复相应组的 `"off"`，或将本机 Mihomo 的可选配置收回到安全位置。复核后再启动。停用读取器不会自动撤销对端授权或销毁私有资料。套件卸载与保留数据的处理见[套件指南](SUITE.zh-CN.md)。
