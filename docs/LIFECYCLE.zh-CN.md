# 观测版的预检、演练与撤销

`hlctl` 管理 Linux amd64 上的**离线目录镜像**。无前缀的安装、升级、回退和卸载都只操作这个独占测试目录。它不连接设备、不启停进程、不调用原版安装器。实机额外提供单独的 `live-*` 手动试用命令，写操作需要独立授权并确认每一步计划摘要。镜像里的 `installed` 表示版本文件和自启链接已核对。进程运行、采样推进、资源限额、系统重启、网络无副作用和公网隔离要分别验收。

## 可复现的隔离验收

在仓库根目录运行。构建机用锁文件指定的依赖，目标机无需安装编译工具。生成的测试目录放在仓库外。下面的命令要求 Bash、Go 1.26.12、Node 26、pnpm、Python 3 和 Linux amd64。

```bash
set -eu
umask 077
work=$(mktemp -d)
mkdir "$work/bundle"
pnpm install --frozen-lockfile
pnpm build
cp -R dist "$work/bundle/"
(
  cd agent
  go test -count=1 -v ./internal/lifecycle
  export GOOS=linux GOARCH=amd64 CGO_ENABLED=0
  go build -trimpath -buildvcs=false -o "$work/hlctl" ./cmd/hlctl
  go build -trimpath -buildvcs=false -o "$work/bundle/homelab-observe" ./cmd/homelab-observe
)
"$work/hlctl" digest -bundle "$work/bundle"
python3 scripts/observe-image-test.py "$work/hlctl" "$work/bundle"
```

测试脚本只运行本地可信构建的 `-init-auth` 和 `-check` 分支。随机口令从内存经标准输入传入，临时目录退出后清除。脚本先比较预检和错误摘要拒绝前后的目录指纹，再跑真实二进制和前端包的安装、更新、回退、停用、保留卸载、重装、清理和再次清理，检查自启脚本语法。使用追加 HTML 注释的第二版来验证页面跟随回退。Go 测试在独立临时目录补充断点恢复、文件被他人修改、数据库和故障注入。

`digest` 只接收 `homelab-observe` 和 `dist/`，要求二进制构建信息匹配专用主包与目标平台，限制文件类型、路径、总量 128 MiB 和文件数 1000。摘要为每个相对路径对应文件的 SHA-256 按键排序后编码为紧凑 JSON，再取 SHA-256。实用时从可信构建记录独立固定摘要，同时校验 `hlctl` 自身的来源。只在目标上现算现用不能证明发行人身份。工具拒绝已知的私有配置文件名，打包前仍需单独扫描包内容。

## 手动演练

仅使用上面构建的工具和虚构数据。固定测试布局见 [offline.example.json](../deploy/observe/offline.example.json)。该文件声明的是演练条件，不可据此判断实机状态。镜像必须为当前用户私有的绝对目录，无符号链接、额外挂载或正在运行的服务。不要把镜像绑定到其他系统。

```bash
ctl="$work/hlctl"
bundle="$work/bundle"
root="$work/image"
cfg="$work/private"
mkdir -m 700 "$root" "$cfg"
mkdir -p "$root/etc/init.d" "$root/etc/rc.d" "$root/lib/upgrade/keep.d" "$root/mnt/hl-data/apps"
install -m 600 deploy/observe/offline.example.json "$root/.hlctl-offline.json"
install -m 600 deploy/observe/site.example.json "$cfg/site.json"
install -m 600 deploy/observe/observe.example.json "$cfg/observe.json"
python3 -c 'import secrets;print(secrets.token_urlsafe())' | "$bundle/homelab-observe" -init-auth -out "$cfg/auth.json"
"$bundle/homelab-observe" -check -data "$cfg"
sha=$("$ctl" digest -bundle "$bundle")
"$ctl" preflight -root "$root" -bundle "$bundle" -sha256 "$sha" -config "$cfg"
"$ctl" install -root "$root" -bundle "$bundle" -sha256 "$sha" -config "$cfg"
"$ctl" verify -root "$root"
"$ctl" audit -root "$root"
```

每个操作单独返回 JSON。退出码 0 表示对应范围内成功，1 表示阻塞或失败，2 表示参数错误。`plan`、`preflight`、`audit`、`verify` 不写镜像。用 `plan -action 操作名` 查看变更清单，执行时仍须带下表要求的确认参数。以下各行均在 `"$ctl" 操作名 -root "$root"` 后附加参数。

| 操作名 | 额外参数 | 条件与结果 |
|---|---|---|
| `install` | `-bundle "$bundle" -sha256 "$sha"` | 仅首次另加 `-config "$cfg"`。有保留数据时校验并复用原配置 |
| `upgrade` | `-bundle "$next" -sha256 "$next_sha"` | 仅接受已安装状态，配置保留，预检当前数据库格式，阻止跨格式迁移 |
| `verify` | 无 | 核对已安装清单、散列、属主、权限、启动链接、配置和 SQLite 完整性 |
| `rollback` | 无 | 脱离原发行目录恢复上次升级前的程序、页面和启动文件。若数据库或配置已变化则停下人工比对。已登出的会话不会恢复 |
| `disable` | 无 | 去掉镜像自启链接。镜像操作要求进程已停止 |
| `uninstall` | `-keep-data` | 撤走程序、静态页面、启动与升级保留文件。保留配置、认证和本地历史 |
| `configure` | `-config "$cfg" -confirm-revision "$revision"` | 仅在保留卸载后按审计版本整体替换三个私有文件。更换密码时同步更换反代密钥。随后重装 |
| `purge` | `-confirm-purge "$revision"` | 先保留卸载，再用 `audit` 返回的 `revision` 单独确认。只清理清单内的活动私有文件与空目录，明确保留受限备份和审计记录 |
| `recover` | 无 | 有未完成事务时核对提交点。未提交则回到原状态，已提交则核对新状态。遇冲突保留现场 |
| `audit` | 无 | 显示阶段、版本摘要、残留、冲突和历史摘要。发现未知文件或缺失文件时不继续覆盖 |

首次生成或更新过的 `history.db` 需要在 `audit` 核验后追加 `-history-sha256 "$historyHash"`。要求离线、无 WAL、SHM 或事务日志，检查 SQLite 文件头、预期表字段及 `quick_check`。若有日志，先让原服务正常关闭并验证一致性，不能手工删日志。运行期允许登录系统增加 `sessionVersion`。其他认证变化须先明确来源，不自动覆盖。若计划轮换密钥，先保留卸载，再在私有工作副本生成新的 `auth.json`、复查权限后用 `configure` 受控替换。

### 文件归属与恢复

- 固定演练挂载为 `/mnt/hl-data`，应用目录为其下 `apps/hl-home`。目录内是专用二进制、`dist`、`site.json`、`observe.json`、`auth.json` 和运行时可能出现的 `history.db`。私有文件为 0600，程序和专有目录为 0700。不分区、格式化、开 Samba 或使用共享目录。
- 独占的系统对象为 `/etc/init.d/homelab-observe`、`/etc/rc.d/S95homelab-observe`、`/etc/rc.d/K10homelab-observe` 与 `/lib/upgrade/keep.d/homelab-observe`。安装前必须不存在。启动脚本见 [image_linux.go](../agent/internal/lifecycle/image_linux.go) 的 `initTemplate`。它先核挂载、事务标记和程序摘要，不自动重试，不加载外部 shell 配置。外部只读令牌需独立受控注入，示例不会自动提供凭据。
- `/mnt/hl-data/.homelab-lifecycle` 在应用目录之外。备份、清单和未完成记录均仅供当前用户。目录锁排斥并发事务，每次预先保存原值和变更前后路径、属主、组、模式、摘要及链接目标。同一摘要的文件只备份一次。写入前比较对象，写入后同步文件和目录，核查文件树后才提交状态。若预期版本、实际文件和目标版本无法对应，停止处理。独占镜像期间禁止其他写入者。工具不合并共享配置片段。
- **备份可含密钥和历史。** `purge` 会在 `retained` 中明确列出该目录。须在撤销外部凭据、建立独立恢复副本、核对备份保留期并获单独确认后再处置备份。中断期间若发现不明暂存文件，先核事务与备份并人工比对。不要递归清空挂载、共享目录或备份。
- 若遇到原版服务、`pending.json`、Nikki 恢复标记或遗留策略，先独立处理并回读状态。原有 guardian 负责原事务。观测版不安装第二个 guardian，不发布任何 nft、tc、UCI、代理或 DNS 业务更改，不触碰 `sysctl.conf`、`sysupgrade.conf`、`rc.local` 或原有服务。

## 手动试用版与撤销

`trial-*` 用另一个私有镜像演练手动试用。普通事务只写专盘应用和账本。单独确认的 register 与 unregister 还会按清单处理开机入口。前面的测试脚本也验证这个路径。**实机命令如下，仅供经独立授权的管理员在本机执行。请先核对[候选包使用手册](PACKAGE.zh-CN.md)。** `hlctl` 不自动创建挂载、分配磁盘、委派控制器、启动或停止进程、修改网络或安装 nginx 入口。不要对已经运行的控制台执行这些命令。

- 实机要求 Linux amd64、root、独立的本地 ext4 专用数据盘、`/dev/disk/by-uuid/<完整 UUID>`、已核准的 `/mnt/hl-data` 和预先存在的 `/mnt/hl-data/apps`。挂载点由 root 拥有，不能允许其他用户写入，apps 和输入的配置目录均须 root 专有 0700。配置须经 `observe.Load` 全量校验和认证校验。示例设备名不能通过实机校验。发行目录只放观察程序及 dist。仅允许从清单管理的应用目录启动 observe，另获授权的 probe 必须使用独立目录。
- 实机试用与完整离线安装使用各自的所有权标识，禁止相互接管。演练根目录用绝对私有路径替换 `/`，把命令前缀换成 `trial-`，设备名取镜像清单。每次均须先计划。审核对象包括当前文件、目标版本、权限、设备、动作和保留数据。摘要还绑定根目录身份，实机绑定本次开机标识。摘要用于防止计划与执行之间的漂移，不替代变更授权或签名验证。
- 只读计划示例中，`device`、`bundle`、`sha` 和 `cfg` 须由管理员按独立核准的真实值提供。

```bash
hlctl live-plan -action install -root / -device "$device" -bundle "$bundle" -sha256 "$sha" -config "$cfg"
```

核准计划后，将返回的 `planDigest` 作为该动作独立的 `reviewed` 参数。确认安装和停服文件核验示例如下。

```bash
hlctl live-install -root / -device "$device" -bundle "$bundle" -sha256 "$sha" -config "$cfg" -confirm-plan "$reviewed"
hlctl live-verify -root / -device "$device"
```

`live-verify` 验证已停止的文件、配置和 SQLite，状态 `installed` 仅表示文件已就位。人工启动、HTTPS 接入、采样和资源验收均单独审批。服务和工具使用同一挂载目录的独占锁。进程取得锁后，重新核对启动程序、安装状态、事务、配置和静态文件。已停用、替换过或来自旧版本的进程不能恢复启动。写操作以已打开的专用盘目录为根，挂载脱落不会切换到系统卷。遇旧服务、未完成恢复、监听冲突、已有规则、数据库边车或后改文件先停下核对，禁止直接删除。

| 目标 | 计划 | 审核后执行 |
|---|---|---|
| 撤销执行权限 | `live-plan -action disable` | `live-disable -confirm-plan "$disable_digest"` |
| 撤程序并保留应用数据 | `live-plan -action uninstall` | `live-uninstall -keep-data -confirm-plan "$uninstall_digest"` |
| 中断后核对并恢复 | `live-plan -action recover` | `live-recover -confirm-plan "$recover_digest"` |

每行都以 `hlctl` 开头，附加 `-root / -device "$device"`。先确认已人工停服，再撤执行权限，再保留卸载。恢复以清单提交点决定完成或回退。配置、认证、历史和受限备份不自动清除。撤销外部授权、处置备份和清理空 cgroup 仍须按下列步骤独立核验。保留重装时回到 `live-plan -action install` 流程，省去 `-config`。候选包额外提供升级、回滚、保留配置替换和单独的双确认清除。清除包括受限备份，必须先有独立恢复点。详见[候选包操作表](PACKAGE.zh-CN.md)与[可选服务注册说明](SERVICE.zh-CN.md)。

## 实机仍待审批与验收

1. 先确认独立管理通道、近期可恢复异机备份、停用窗口和紧急联系人。核磁盘 UUID、挂载顺序、可执行性及备份范围。实机只读预检入口是 `hlctl preflight -root / -device /dev/disk/by-uuid/已核实标识`。仅在授权后于目标本机运行。检查当前权限、OpenWrt 依赖、IPv4/IPv6 监听、表名和队列归属、冲突文件、控制器和块设备。该入口没有安装权限。磁盘预检、安装和安装核验要求可用空间至少 20%、至少 256 MiB 以及 128 个空闲 inode。停用、保留卸载与恢复保留 8 MiB 最低要求和 inode 检查。运行期要求至少 128 MiB，并持续检查 20% 余量。缺少 UUID 路径时先核对固件与挂载方式，不能临时改填裸设备名。演练值不能代替容量规划。
2. 在专用挂载可用后才允许服务启动。检查 cgroup v2 根控制器及向子组的委派。如有缺项，先列出根原值、已有子组、需新增的委派项和所有依赖，另行审查在服务前执行的最小前置步骤。禁止依赖晚于服务的通用启动脚本。保留原有设置。撤销时只在确认无人依赖后撤销本次新增项。观测程序只进入自身的 `homelab-observe` 子组，须核 PID 归属、CPU、内存、pids 和实际节流。加入前检查专用组没有成员及子组，核实 `cgroup.events` 中的 `populated` 与 `frozen` 都为 0，`cgroup.freeze` 请求也为 0。冻结状态未知时不启动。停用后核对该组确实无进程再处理空组。撤回操作不主动解冻任何组。
3. [nginx 模板](../deploy/observe/nginx.conf.example) 仅供复核，工具不会安装它。确认内网证书、DNS、SNI、主机名和独立来源名单，现有默认站与公网绑定不变。单独以 0600 文件覆写 `X-HL-Proxy`，令牌取自有效认证文件。核对反代的地址来源信任链、TLS、Cookie 和 SSE，拒绝伪造头、非批准地址、未登录 API 和直连访问。当前观测接口不需要 WebSocket 或测速上传。撤销只删除本项目新增的站点、私密片段、授权和入口，保留共享证书并复验原站点。
4. 同窗比较试用前、空闲、页面活跃和自然高负载时 CPU、RSS、内存压力、OOM、写盘量、数据库与 WAL 增长、WAN 延迟与丢包及 DNS 可用性。观察登录后健康接口的采样时间推进，并独立核对 IP、设备在线证据和数据源时间。出现网络异常、异常写入或资源不足立即停止试用。不可用本工具的文件核验替代实机业务回归。
5. 实机停用需先冻结写入、核待恢复事务、停止本项目实例、撤自启和入口，按安装清单核固件升级保留、数据、额外授权、日志及 cgroup。另在获准的隔离系统验证重启无复活。不能恢复整套防火墙、重置根队列、重启承载业务的宿主、删除虚拟盘或清理原服务。
