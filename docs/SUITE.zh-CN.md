# 家庭观测版统一套件

从 GitHub 检出本分支即可构建。构建机需要 Git、Python 3.10+、Node 26、pnpm 11 或兼容版本、满足 agent/go.mod 的 Go 版本。目标为 Linux amd64、OpenWrt 或 iStoreOS、procd 和 ubus。套件把观测进程和三个只读采集器放在同一维护流程下。归档内的文档主要供现场查阅，源码、测试和可选组件的链接请在 Git 工作副本中打开。安装不会开通生产网络、变更挂载规则、重配资源控制器或操作外部系统。

## 1　构建并留存升级依据

在干净的 macOS 或 Linux 工作目录构建。不要将个人文件放入源码树、public 或 dist。首次构建需访问依赖仓库。可使用已经验证的本地依赖缓存。

```sh
umask 077
git clone --single-branch --branch adapt/household-observe https://github.com/zbqsfs/homelab-os.git
cd homelab-os
pnpm install --frozen-lockfile
(cd agent && go mod download && go mod verify)
pnpm test
pnpm build
python3 -B scripts/observe-suite-test.py
python3 -B scripts/observe-package.py --assets-digest
```

检查 dist 的来源和内容，核对最后显示的摘要。将核准的值填入 ASSETS。在源码树外使用新的输出文件名。

```sh
ASSETS='替换为已核对的静态资源摘要'
python3 -B scripts/observe-suite.py --reviewed-assets "$ASSETS" --output ../observer-v1.tar.gz
```

保留整个归档以及构建器打印的 suite archive、kit 和 upgrade.json 的 SHA-256。把归档校验值经可信独立渠道交给目标管理员。每一代升级都用当前运行版本的 upgrade.json 和当时保存的摘要。清单仅含发布程序和模板信息，无站点配置或设备身份。不要手工编辑，也不要把某一代的归档覆盖成另一代。

## 2　目标准备

- 先验证整机备份可恢复和独立管理入口。首次演练请用没有生产上联的独立测试机，不能与旧站点、控制服务或其他维护进程争用。程序需要 root、DMI 产品 UUID、boot_id、内核 openat2 和 renameat2、tmpfs /tmp、标准 BusyBox 工具、sha256sum、ubus、procd 和可用 cgroup v2 的 cpu、memory、pids。宿主必须事先完成资源委派。
- 一块独立 ext4 数据盘须已按 UUID 挂载到 /mnt/hl-data，读写、可执行、nodev、nosuid，无嵌套挂载。apps 目录已存在且为 root:root 0700。须满足核心的空间与 inode 余量。不得使用系统盘或未挂载的空目录。这里不提供分区、格式化或挂载命令。
- 通过已有受控通道传送归档。核对外层摘要，检查没有同名目录，用全新私有目录解包。示例中的 /tmp 应有足够空间且可执行。可改用其他独立可信的绝对路径。父路径不得经过软链。不要把包解到应用或配置目录。

```sh
set -eu
umask 077
ARCHIVE=/tmp/observer-v1.tar.gz
EXPECTED='替换为独立记录的归档摘要'
test "$(sha256sum "$ARCHIVE" | cut -d' ' -f1)" = "$EXPECTED"
mkdir -m 700 /tmp/observer-v1
cd /tmp/observer-v1
tar -xzf "$ARCHIVE"
sha256sum -c SHA256SUMS
./suite/gateway/homelab package
```

解包后的 suite 目录必须完整，目录 0700，程序 0700，其他文件 0600，均为 root:root。不要把自己的文件或工具放进 suite。保留归档以便日后重新解包执行 verify 或卸载。若要升级已安装的版本，跳到第 5 节。

## 3　仅在首次安装时生成本地站点

将 suite.example.json 复制到独立的 root 私有目录，在目标机本地编辑。设置实际的完整小写设备 UUID 路径、站点域名、网关、LAN 网段、允许访问的具体客户端 IPv4 和历史天数。示例占位值须替换。links、protected、serviceHosts 可留空。私有目录及上级路径不得对不可信用户开放。不要提交这些文件。

```sh
mkdir -m 700 /tmp/homelab-private
cp suite.example.json /tmp/homelab-private/suite.local.json
chmod 600 /tmp/homelab-private/suite.local.json
```

把新口令以单行标准输入传给 hl-site。至少 12 字节，建议由本机秘密管理工具随机生成。以下 PASSWORD_FILE 指向由管理员事先保护的临时 0600 文件，亦可用秘密管理工具直接通过管道传入。不接受口令参数或终端回显输入。设备信息和口令不会进入构建产物。

```sh
CFG=/tmp/homelab-private/cfg
./hl-site -input /tmp/homelab-private/suite.local.json -out "$CFG" < "$PASSWORD_FILE"
./suite/gateway/homelab check "$CFG"
```

输出目录必须尚不存在。成功后只有 site.json、observe.json 和 auth.json。应另行妥善保管认证及备份，及时由管理员撤下临时明文材料。输入错误时工具会拒绝覆盖旧目录，检查遗留内容并选用新路径重试。主配置只启用本机 WAN，设备账本和外部来源由独立签名清单注册。扫描或复制其他网关的身份均无必要。

## 4　安装与只读验证

DEVICE 必须与配置、块设备和挂载三者一致。先看计划，确认 phase、running 和 changes 符合预期，再将刚核准的 planDigest 单独录入 DIGEST。计划绑定操作、套件、磁盘、机器、启动及安装状态，不能跨步骤重用。示例中各节的计划与执行应分开操作。

```sh
DEVICE='/dev/disk/by-uuid/替换为已核实的UUID'
./suite/hl-suite plan install -device "$DEVICE" -config "$CFG"
```

```sh
DIGEST='替换为刚核准的安装计划摘要'
./suite/hl-suite apply install -device "$DEVICE" -config "$CFG" -confirm-plan "$DIGEST"
./suite/hl-suite verify -device "$DEVICE"
```

成功时为 installed，running 与 verified 均为 true。主程序只监听 127.0.0.1 的 4180 端口。未经认证的直接访问会被拒绝。要从浏览器使用，须另按 [HTTPS 和访问控制](OBSERVE.zh-CN.md) 配置独立内网站点，不能把回环端口直接转发出去。反向代理密钥来自本机 auth.json，须独立保护。

## 5　升级

在构建机从更新版代码重做第 1 节的依赖、测试和网页构建。使用已安装包根目录的 upgrade.json 及独立记录的摘要。没有旧清单时，可从原始可信归档取回。不能从陌生文件、未登记的旧安装或未知版本猜测归属。

```sh
python3 -B scripts/observe-suite.py --reviewed-assets "$ASSETS" \
  --previous "$OLD_MANIFEST" --previous-sha256 "$OLD_MANIFEST_SHA256" \
  --output ../observer-v2.tar.gz
```

在目标机按第 2 节检查并解到新目录。使用新目录中的程序。升级只接管本包声明的直接前版，核验前版登记、程序、启动文件、读端及身份。程序相同的情况下也可更新读取器。升级有短暂停服，须预先确认备份与维护窗口。无需重新生成配置。

```sh
cd /tmp/observer-v2
./suite/hl-suite plan upgrade -device "$DEVICE"
```

```sh
DIGEST='替换为刚核准的升级计划摘要'
./suite/hl-suite apply upgrade -device "$DEVICE" -confirm-plan "$DIGEST"
./suite/hl-suite verify -device "$DEVICE"
```

已经处于 retained 状态时先用原包复装，再走升级。保留新包的 upgrade.json 和摘要供下一次升级使用。若旧版模板、外部读取协议或身份不兼容，停止并在隔离副本中另做迁移。版本回退须使用已独立验证的同一时点系统盘和数据盘，先保存新历史并隔离旧会话。

## 6　干净卸载与保留复装

撤下外部访问入口，确认当前套件版本和备份。用**当前已安装版本**的完整包操作。以下两组操作各自审批，按需选择。

```sh
./suite/hl-suite plan uninstall -device "$DEVICE"
```

```sh
DIGEST='替换为刚核准的卸载计划摘要'
./suite/hl-suite apply uninstall -device "$DEVICE" -confirm-plan "$DIGEST"
./suite/hl-suite verify -device "$DEVICE"
```

成功时为 retained，running 和 bootRegistered 均为 false。观测和采集进程停止，撤去两组启动项、运行用程序、网页、三份读取器和空的临时收件目录。程序会拒绝删除来历不明或被改写的文件。核验后由管理员另行收起解包目录和私有输入文件。

保留内容包括 /mnt/hl-data/apps/hl-home 的三份配置和历史、.homelab-lifecycle 下的审计与回滚材料、.homelab-suite 下的归属记录和读端配置、种子及票据。它们仍属敏感数据。卸载不销毁用户记录，不改动专盘、HA 侧组件、外部授权、反向代理及预先准备的系统配置。请勿混用核心工具的单独 purge 或原版部署脚本。

同机同卷复装使用相同套件，无需 -config。

```sh
./suite/hl-suite plan install -device "$DEVICE"
```

```sh
DIGEST='替换为刚核准的复装计划摘要'
./suite/hl-suite apply install -device "$DEVICE" -confirm-plan "$DIGEST"
./suite/hl-suite verify -device "$DEVICE"
```

如果发生中断，保留现场、原包和两份事务记录。仅在套件能重新核验中断状态时使用 plan resume 和 apply resume，参数沿用原操作，首次安装须传入原 -config，执行须使用新计划的 -confirm-plan。若核心事务未完成、文件归属不明或校验拒绝，不要删记录或循环重试，优先在断网副本中恢复已核验备份。

## 7　接入可选数据源

初装在目标机生成八组独立读端身份，机器与公钥清单保留在专盘。外部采集初始关闭，不携带家庭地址、设备摘要、证书或访问许可。缺少读数时显示缺测。配置步骤、固定接口及权限见[六路投影及 Mihomo](INPUTS.zh-CN.md)和[HA 只读接入](HA-READER.zh-CN.md)。采集权限和业务数据的正确性应逐路核验，verify 检查程序、身份、登记和运行状态。所有现场证书、配置、票据与访问限制均由站点独立管理。

配置变更应先用原配置正常停下本项目的 homelab-collect，确认旧读数已撤回。用正确属主和权限原子替换核准的端点设置，按各自说明检查后启动 homelab-collect 并重新 verify。勿替换种子、HA 身份票据或绑定清单。PVE 和 NAS 需要符合文档的只读投影端点，套件不会登录其管理后台或提供源端服务。
