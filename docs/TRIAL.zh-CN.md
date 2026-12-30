# 家庭观测版实机试用与独立管理工具

本版本交付 Linux amd64 程序、可撤销的手动试用流程和隔离证据。设备、家庭数据源与实机启动条件尚待核对。审核者可在不知道家庭地址或密钥的情况下复现下文的隔离测试。

## 先看程序的权限边界

| 程序 | 何时使用 | 能力和限制 |
| --- | --- | --- |
| `bundle/homelab-observe` | 网关手动试用 | 仅通过既有 HTTPS 反代供管理员查看。默认观测。独立授权的测速模式另有配置 |
| `hlctl` | 管理员在镜像或获准的目标机执行 | 只读预检、离线生命周期、带变更摘要的手动安装和撤回。不会自动启动服务 |
| `hlops` | 本机操作员 | 获取被动资源基线、单目标计划和经确认的执行、撤销与审计。网络计划仅供隔离演练 |
| `hl-rescue` | 独立受信任的管理环境 | 限时、一次性、双向 TLS 执行已审阅的单目标撤销。不能新建计划或解除网关防火墙 |
| `hl-probe-endpoint` | 另获授权的自管测速主机 | 仅为指定来源提供固定体积的测量目标。严禁直接公开为公共测速服务 |
| `hl-container-bridge` | 独立测试容器所在主机 | 只处理预先选定并标记的非关键容器。不会把 Docker Socket 暴露给路由器 |
| `hl-share` | 预先挂载专用测试盘的管理环境 | 测试共享内的列举、上传、下载、重命名、移入回收区及恢复。没有家庭文件浏览权限 |
| `hl-brief` | 本地 MCP 宿主 | 只处理明确传入的一份脱敏导出，无法访问网络或执行动作 |

只有第一行进入发行目录 `bundle`。其余程序按域独立分发。主路由不需要安装整套管理工具。初次试用不建立自动启动项，生产不得使用演练文件绕过实机验证。

## 首次接入的执行次序

1. **核对操作链路**。使用现有可信管理会话。确认 PVE 独立控制台不依赖试用服务，确认应急联系人在场、异机备份可读且与最新磁盘和直通配置相符。记录关键配置原值与摘要、业务健康和独立登录路径。既有待恢复事务须先由其原管理机制处理。
2. **第一轮只读核对**。可在已获准的 OpenWrt x86_64 管理会话中从标准输入运行 [observe-readiness.sh](../scripts/observe-readiness.sh)。脚本只输出检查项，不发送数据，不解析真实服务域名，不枚举个人终端。退出 0 只代表初筛满足，1 表示存在阻塞，2 表示目标平台不符。若没有专用盘或 cgroup 委派，预期会被阻塞。脚本不能核实备份、入口与平台授权。
3. **准备变更清单**。实际新增盘、格式化、挂载、控制器委派、凭据、DNS、nginx 和配置文件变更各自列明当前值、目标值、依赖、验证与撤销方式，只按已明确批准的变更实施。建议从 8 GiB 独立 ext4 盘开始，按核实的 UUID 挂载到 `/mnt/hl-data`，不复用系统盘或 NAS 共享。仅在启动前已有 cpu、memory、pids 委派且不影响其他服务时继续。专用组必须空闲、没有子组，且未冻结、没有待生效的冻结请求。禁止盲改根控制器和系统启动文件。
4. **正式预检**。核对包清单后按[生命周期说明](LIFECYCLE.zh-CN.md)运行 `hlctl preflight -root / -device "$device"`。使用[配置指南](OBSERVE.zh-CN.md)中的私有副本和独立密码。核对网关、客户端、证书 SAN、SNI、反代密钥与服务端允许清单。家庭站点只读接入路径见[数据契约](../agent/internal/projection/README.md)。若采集方未提供受限接口，删除相应源。无权假设存在新接口或登录 AC 等系统。
5. **基线和启动**。在保护目录外将日志重定向至专用私密审计位置。下例中 `$audit` 应指向已核准的专盘私有空目录，每轮只使用全新文件名。基线只采样系统 CPU、可用内存、卷空间，不发起测速。最后两行仅在 `live-plan` 审查、授权安装、`live-verify` 通过且入口准备完毕后执行。首次手动试用使用 `observe`。进程不获取反代站点写权限。示例为前台命令。先在隔离环境验证目标机的一次性会话、输出文件独占创建、PID 核对和退出码留存，确保不依赖管理机持续在线。不设置自启或自动重启。

```bash
umask 077
hlops baseline -duration 30m -dir /mnt/hl-data > "$audit/baseline.ndjson"
app=/mnt/hl-data/apps/hl-home
"$app/homelab-observe" -data "$app" -static "$app/dist" -trial 24h > "$audit/trial.ndjson"
```

6. **验证**。在两小时值守窗口逐项检查允许与拒绝入口、密码登录、退出、事件流和采样时间推进。将 WAN、nlbw、活动连接、Homeport、无线和服务状态的时间戳放在同一窗口比较。分别测空闲、页面活跃、自然负载、写盘阶段。WAN 延迟与丢包、DNS、代理及 HA 可靠性需用既有独立监控对照。严禁在主路由故障注入。运行 24 小时且达标后可以另开最长 72 小时的观察，不自动续期。
7. **退出和撤回**。前台进程支持 SIGTERM 与中断退出。确认 PID、监听、数据库日志、专用资源组及待恢复状态，先撤入口再按手动停用和保留卸载流程处理。仅撤本次专有对象，核查外部令牌、独立管理通道与原业务。保留私有备份与账本。禁止删除虚拟盘或覆盖后来发生的合法变更。

### 试用停止条件

基线和试用都在起点、每 30 秒及到期时采样。同一时点只采一次。资源读取或单条报告写入阻塞达到两秒、读写失败、计数器缺失或回退、采样严重延迟都会中止。取消和信号中断返回失败。停止接收请求和收尾操作分开处理，监听关闭不等于数据库已经关闭。

试用期间逐次读回专用 cgroup 限额和进程归属。CPU 按该组耗用的单核百分比计算。持续 5 分钟超过 15%、进程 RSS 连续一分钟超过 300 MiB、卷可用比例低于 20%、新增 OOM、限额变化、主数据库丢失或无法安全读取时停止。挂载或恢复条件失效时取消在途请求并退出。日志中的数据库、WAL、SHM 文件大小合计不能代替设备写入量。

cgroup 上限为 1.5 核、384 MiB high、512 MiB max 和 512 个 PID。计时器默认 24 小时，超过 72 小时拒绝。异常公网请求、系统写入、监控失效、代理或 DNS 等业务变差须由值守管理员立即停服，优先使用独立管理入口。

### 汇总试用结果

用独立的管理机离线运行 [试用日志核验脚本](../scripts/observe-trial-report.py)。保留原始权限，使用相同轮次的一对日志，每个文件只接收一个进程的标准输出。错误信息留在标准错误。无需在主路由安装 Python。先核对管理员记录的退出状态及停服原因。

```bash
python3 scripts/observe-trial-report.py --self-test
python3 scripts/observe-trial-report.py "$audit/baseline.ndjson" "$audit/trial.ndjson" --hours 24
```

新版样本的 `elapsedNanos` 从零开始，按单调时间重算超限时长。30 分钟、24 小时、72 小时分别应有 61、2881、8641 个样本，另有一行结束记录。两段结果均须检查 `timing=monotonic-ns` 和 `endSample=true`。旧日志可兼容读取，按整秒保守判断，标记为 `legacy-whole-seconds`，不可补作新一轮到期证据。结束记录只代表采样完成。必须另外核对两进程退出码均为零、监听与资源组已释放、数据库收尾及业务复核结果。

较长一轮使用新的基线和 `--hours 72`。脚本核查 30 分钟基线、试用期、采样间隔、结束记录和可重算的指标。退出 0 表示日志满足该项检查，1 表示文件不可读、采样不足、出现异常或停止，2 表示调用错误。脚本无法证明日志来源及完整性，也无法代替原始数据对照、独立网络健康记录和实际卸载检查。

## 管理工具怎样工作

所有示例仅在操作者两次核实目标、依赖与权限后使用。命令中的变量表示私有值，禁止放入 Git、终端历史记录、截图或支持日志。测试目标应可独立失效和恢复，排除路由、现役 HA、宿主、管理 VM、备份、既有回退栈、供电与安防。管理程序不接入原有自动化。

**受限动作**　将[禁用示例](../deploy/observe/operations.example.json)复制到专用目录 `$ops/operations.json`。目录由当前操作者拥有，权限 0700，文件 0600。示例已过期且禁用。实际授权使用短期 RFC 3339 时间，最长剩余 24 小时，显式开启 enabled，只保留已审查的目标，按域配置 protected ID，PVE 和 HA 必须有保护清单。填写[四种适配器](../agent/internal/managed/README.zh-CN.md)要求的目标标识与环境变量名。令牌只能在相应进程的可信环境注入。操作前确认没有其他操作者或自动化同时修改目标。

```bash
hlops check -dir "$ops"
hlops read -dir "$ops" -target lamp
hlops plan -dir "$ops" -target lamp -value on
```

`check` 本地核验，`read` 与 `plan` 按清单从指定目标读取。`plan` 将原值与期望值、策略版本和最长 120 秒有效的随机确认值保存到私有账本。全目录同时只保留一个当前计划。审核差异后，操作者可使用 `apply -dir "$ops" -target lamp -value on -confirm "$token"`。应用前重读目标与授权，先将待处理状态持久化，再进行一次变更并回读。过期、撤权、计划不符或值变化均应停止。计划的确认值在命令行可见，因此只适合专有管理机和独立 OS 账户。

用 `hlops audit -dir "$ops"` 查看最近 100 条本地记录。`hlops undo-plan -dir "$ops" -target lamp -confirm "$original"` 只为该目标上一次已经验证的直接变更创建反向计划。再次应用须使用新的确认值和原来的状态。目标若已变化，回到原管理面核对，不覆盖。启停操作不能还原内存和已中断的业务。

写入结果不明时保留 pending、拒绝继续，不重发。先独立核对原管理面的状态和异步任务，确认没有后续动作再使用 `hlops acknowledge -dir "$ops" -target lamp -confirm "$token" -value reviewed-in-native-console` 记录人工复核。该操作不会将未知结果标记成成功。

**一次性独立撤销**　`hl-rescue` 只接受事先生成的 `undo-plan`。它不与控制台共享口令，不启动旧版 LAN 救援。管理员在专用目录放置独立的 `server.crt`、`server.key`、`client.crt`，单个文件均为 0600。服务端证书须覆盖监听 IPv4，客户端叶证书须具备客户端认证用途。妥善核对双方信任链和指纹，另设防火墙只允许选定管理端。仅在独立授权后使用 `hl-rescue -dir "$ops" -bind "$privateIP" -from "$operatorIP" -arm "$undoToken"`。服务直连绑定该私网 IPv4 的 4443，最长至授权到期。指定客户端以 TLS 1.3 双向认证直接 POST `/undo`，Host 为监听地址与端口，空请求体，单个 `X-HL-Undo` 头与计划一致。一次请求后退出。失败或断连核账本，不能推断已恢复。网关 UCI、nft 和调度规则的独立恢复仍须专门验证，不得以此工具代替。

**其他独立能力**　参阅[内网、外网和代理测速](PROBES.zh-CN.md)、[容器桥](../agent/internal/containerbridge/README.zh-CN.md)、[专用测试共享](TEST-SHARE.zh-CN.md)及[本地 MCP 摘要](../agent/internal/brief/README.zh-CN.md)。未提供通用 Docker 日志、任意 exec、PVE 宿主重启、HA 自动化编辑、Samba 服务控制、AI 写入、订阅刷新或自动切组。

## 网络控制验证

`hlops network-plan` 从标准输入读取单个 JSON 对象，限定文档保留网段、本地管理 MAC、固定试验接口和指定对端。它只生成供检查的结果，不向主机安装规则。用 [网络演练脚本](../scripts/observe-network-test.py) 在 Linux 上创建三个独立网络命名空间和两对 veth。脚本要求 unshare、nsenter、ip、nft 以及可用的非特权用户命名空间。测试只在空白命名空间启用转发，不连接任何外部网卡。运行前确认工具链来源可信。

脚本核对双栈 UDP 回包、非目标地址、内核丢包计数、超时解禁与逐表撤回。暂停、当日配额、每周排期、指定路由对端隔离、双向超限丢弃均有实测路径。只测了单一对端；未证明代理、同网段二层、VPN 或 flow offload 覆盖。上下行限流使用 nft 丢包，不能代替 HTB 平滑整形。角色、DHCP 保留、DNS、端口映射另提供差异预览，真实 UCI 和服务重载未验证。原有执行器与恢复场景见[控制演练说明](CONTROL-LAB.zh-CN.md)。

## 复现

先在源码目录执行锁文件安装、前端构建及 [Go 和浏览器回归](OBSERVE.zh-CN.md)。下面的 `out` 为仓库外的新私有目录，依赖已缓存，目标为 Linux amd64。

```bash
set -eu
umask 077
out=$(mktemp -d)
mkdir "$out/bundle"
cp -R dist "$out/bundle/"
(
  cd agent
  export GOOS=linux GOARCH=amd64 CGO_ENABLED=0 GOPROXY=off
  go build -trimpath -buildvcs=false -o "$out/bundle/homelab-observe" ./cmd/homelab-observe
  for name in hlctl hlops hl-brief hl-share hl-container-bridge hl-rescue hl-probe-endpoint; do
    go build -trimpath -buildvcs=false -o "$out/$name" "./cmd/$name"
  done
)
"$out/hlctl" digest -bundle "$out/bundle"
python3 scripts/observe-image-test.py "$out/hlctl" "$out/bundle"
python3 scripts/observe-actions-test.py "$out"
python3 scripts/observe-network-test.py "$out/hlops"
python3 scripts/observe-probe-test.py "$out/screens"
```
