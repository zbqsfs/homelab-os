# HomeLab OS 家庭观测版 · Linux amd64 候选包

适用于独立管理通道已核实的 iStoreOS 或 OpenWrt 测试机。管理入口为本目录的 ./homelab 命令，查看帮助不会安装。安装、开机注册、人工启停和对外开放各自独立。普通安装仅写专盘。卸载默认路径保留数据，另有明确确认的彻底清除。这个包没有原版自动部署程序，也不带家庭地址、口令、登录会话、备份或控制工具。

## 使用前

先在独立可信渠道核对压缩档的 SHA-256。解压在 root 专有的 0700 暂存目录，使用 umask 077。不要覆盖旧包或将包解压到应用目录。保留每个版本的配套 hlctl。先运行以下只读检查。

~~~sh
./homelab package
./homelab --help
~~~

命令内校验用于发现文件损坏。它不能证明发行者身份。正式使用前还需要独立管理通道、审批、维护时限、经恢复验证的双盘备份和原网关健康基线。禁止在主路由上试错。

- 只使用独立、按 UUID 核对的 ext4 数据盘，挂载点 /mnt/hl-data 必须可执行、可写，不能与系统同盘或嵌套挂载到应用中。初始空闲至少 20%、256 MiB 和 128 个 inode，具体还取决于事务所需备份。预先存在的 apps 目录必须由 root 拥有，权限 0700。不得把空挂载点当专盘。
- 实机需要预先委派 cgroup v2 的 cpu、memory 和 pids。程序不会格式化或分配磁盘，不会安装挂载规则、修改根控制器、接管 DNS、防火墙、代理或原 nginx。服务组需为空且未被冻结。
- 私有配置目录 cfg 为独立 0700 目录，内部仅放 site.json、observe.json、auth.json 三个 0600 文件。examples 是样例，示例 UUID、域名和地址不能用于实际部署。只启用获准来源。需要外部访问令牌的来源须单独配置安全注入。开机脚本不会继承交互终端会话。
- 首次认证在独立管理环境初始化。使用管理员持有的秘密管理工具将新口令经标准输入传入 bundle/homelab-observe -init-auth -out "$cfg/auth.json"。不要在命令行、仓库或日志写入口令。不得覆盖现用认证。先用 ./homelab check "$cfg" 检查配置，安装计划还将校验认证、设备和已安装状态。
- 审核独立 HTTPS 入口，限制 LAN 来源、证书、Host 和反向代理凭证。代理只连接回环 4180。示例站点仅供审查，不能直接替换系统站点。停服期间保持原网关及独立管理可用。

## 先预览，再逐项执行

以下均是单步语法。device 取已核对的 /dev/disk/by-uuid/完整UUID 路径。每次写操作都先看同一作用域的 plan 输出，核对 changes、phase、revision、targetRelease 及卷。reviewed 由管理员填写刚复核的 planDigest。计划绑定启动及卷身份，文件有变化须重做计划，不要自动批准。退出码 0 仅表示该步骤成功。错误时先查看 blockers，禁止盲删。

~~~sh
./homelab live plan install -device "$device" -config "$cfg"
./homelab live install -device "$device" -config "$cfg" -confirm-plan "$reviewed"
./homelab live verify -device "$device"
~~~

隔离演练使用 ./homelab trial 代替 ./homelab live，将 -device "$device" 换成 -root "$image"。镜像必须是独占私有绝对目录，含 .hlctl-offline.json 及虚构设备信息、所需的 etc/init.d、etc/rc.d、lib/upgrade/keep.d、mnt/hl-data/apps 空目录。注册演练时镜像清单和 site.json 使用相同的虚构完整 UUID。演练接口不接受根目录 /。实机不得使用镜像声明。

### 随包自测

用一台隔离的 Linux amd64 测试机，当前网络命名空间中只有回环启用且无对外路由。先独立校验压缩包并在专用目录中解压。进入已核验的独立测试卷下的另一个 0700 私有空目录，路径形如 /mnt/测试卷名/测试目录名，路径只用英文字母、数字、点、下划线和短横线。pkg 为解压后的 homelab-observe-linux-amd64 目录绝对路径。需要 ip、jsonfilter、openssl 和常用文件工具。

~~~sh
sh "$pkg/tools/observe-package-test.sh" "$pkg"
~~~

自测只操作新建的离线镜像，自动生成一次性样本。覆盖首装、注册和撤销、保留卸载、重装、拒绝错误确认与外来文件、清除和清单复核。需同时看到 complete-inventory-restored、disposable-directory-removed 以及退出码 0。脚本不接受真实配置或设备参数。实机的自启、站点、数据源和恢复时间仍需单独验收。

## 动作与附加条件

| 动作 | 操作条件与结果 |
| --- | --- |
| install | 首装带 -config。保留重装不带 -config，复用原配置、认证和兼容历史。 |
| verify | 仅在停服时直接核验，不需要 plan。检查已提交状态、静态文件、权限、配置、数据库和注册文件。bootRegistered 只在 verify 成功时作为完整性证据。 |
| register | 可选。预先保证启动时有唯一专盘、UUID 入口和资源委派。只在已安装状态写入独立注册回执、/etc/init.d/homelab-observe 和 /etc/rc.d/ 下的 S95、K10 两个链接。需要同版工具及支持常驻的二进制。无自动重试及固件升级保留项。操作不会立即启动。 |
| unregister | 确认已停服，使用已注册版本的配套工具撤销开机入口。核对同一安装的回执和文件归属，历史损坏时仍可单独撤销注册。它不修复数据库。中途退出可重新计划同一操作。 |
| upgrade | 已停服且撤注册后用新包计划并执行，保留原配置和数据库。保留最近一次升级的程序回滚点。 |
| rollback | 升级异常时停服、撤注册，使用升级工具恢复上版程序及网页。保留最新合法历史和已撤销的会话。只接受兼容的原始 v1 表结构。回退后用匹配版本的工具注册，旧手动版本仅限时运行。 |
| disable | 停服并撤注册后撤掉执行权限。应先完成需要的程序回滚，停用和重装不会延续升级回滚点。 |
| uninstall | 必须先 disable。执行额外加 -keep-data。移除程序和网页，保留三份配置、历史、受限审计及备份。 |
| configure | 仅在保留卸载后按 -config 预览替换三份配置。执行另加 -confirm-revision 及刚复核的 revision。认证有变须轮换会话密钥或推进会话版本，并独立轮换对应反代密钥。随后保留重装。 |
| recover | 只用于普通事务存在 pending.json 时。按照已提交状态恢复，拒绝丢失、篡改或未知对象。注册中断重新计划注册或撤销，清除中断重新计划清除。 |
| purge | 保留卸载后才允许彻底清除。首装失败且已确定恢复为空时也可单独清理已核明归属的事务记录。须额外确认清单版本。无可恢复的本地回滚点。 |

上述每个写动作都使用同一种两步语法。以保留卸载为例，停止应用、撤销已注册入口并完成 disable 后才可执行。

~~~sh
./homelab live plan uninstall -device "$device"
./homelab live uninstall -device "$device" -keep-data -confirm-plan "$reviewed"
./homelab live verify -device "$device"
~~~

如另行批准彻底清除，先核对外部备份可恢复。清除会删除专盘上的项目配置、认证、历史、事务账本及其本地备份。外部系统和历史备份不会被改动。这里的 revision 取自最新清除计划。先前确认不得复用。

~~~sh
./homelab live plan purge -device "$device"
./homelab live purge -device "$device" -confirm-plan "$reviewed" -confirm-purge "$revision"
./homelab live plan purge -device "$device"
~~~

最后一条应显示 clean 且没有变更清单。重新预览只读且不创建目录。遇中断时清理标记 .homelab-cleanup.json 保留清单，可重新核对剩余项并再次双确认。未知文件、硬链接、外来软链接、账本不一致或数据库旁文件会阻止相关变更。禁止递归清空目录、手删事务、强制解锁或忽略校验。安装时先在私有目录写妥归属记录，随后独占发布账本。事务在创建备份对象前先记录来源。突然断电可能留下 .hlctl-init-* 或 .hlctl-* 临时对象。工具不会凭前缀认领或删除这些对象，遇到这类情况请保留现场并复核。

## 启动与卸载复核

首次手动试用由管理员在已批准窗口限时前台运行。常驻模式必须经已注册的 procd 服务，使用相应版本的 init 服务入口。没有通过开机和业务验证前，不得认为已具备真实接管能力。

~~~sh
app=/mnt/hl-data/apps/hl-home
"$app/homelab-observe" -trial 5m -data "$app" -static "$app/dist"
~~~

退出或变更时先撤本项目访问入口，保持原站和独立管理。已注册服务在确认实例身份后通过原服务入口正常停止，前台试用使用定向正常终止。核实进程和监听消失、专组无成员、数据库已关闭，然后依次撤注册、停用、保留卸载，按需另批清除。已登记启动链接丢失、部分残留或版本不符时，先用对应工具重新核对 unregister。

清除只处理本程序清单内文件，不删除预先存在的 apps 父目录、系统挂载、专盘、其他项目文件或异机备份。进入过服务的临时空 cgroup、外部证书、独立站点、访问令牌、日志、导出和解压目录应由对应所有者按变更记录单独复核和撤销。没有前置归属证据时保留。重启后再核实程序没有重新运行，原路由、DNS、代理、家庭自动化及其他站点正常。
