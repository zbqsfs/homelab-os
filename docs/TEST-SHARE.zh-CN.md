# 独立测试共享管理工具 hl-share

仅供管理员在**新建、隔离、可丢弃的测试共享**中手动使用。工具没有默认路径，不读取站点配置，不连接管理接口，不启动 Samba，不执行挂载，不修改现有共享或系统配置。没有网页入口、守护进程或永久删除命令。不要用已有资料盘、备份盘、家庭共享、系统盘或应用数据卷试验。

## 管理员事先准备

1. 确认测试共享已单独挂载在 `/mnt/` 或 `/media/` 下。每次都要提供确切的挂载点和来源。CIFS 来源须与 Linux 挂载表逐字相同，如 `//nas.example/scratch`，不得含凭据或使用 `nobrl`、`noperm`、`noserverino`、`cache=loose`。本地测试卷须使用 `/dev/disk/by-uuid/<完整 UUID>`，仅支持能验证块设备号一致的 ext4、XFS 或 Btrfs。挂载须可读写、根为整个文件系统，不能有嵌套、重叠或符号链接。工具按设备号排除根、overlay 和应用卷，管理员还须核查底层存储和远端共享身份。
2. 用独立低权限账号，在挂载点下预先新建空的一级目录，如 `hl-test-scratch`。名称须以 `hl-test-` 开头，再跟 1–40 个小写字母、数字、连字符或下划线，后缀首字符须是字母或数字。目录属主须为当前账号，权限 0700。管理员在该目录新建普通文件 `.hl-share-v1`，属主相同，权限 0600。写入一行 `homelab-test-share-v1 hl-test-scratch`，末尾仅一个 LF，第二个字段换成实际目录名。禁止通过给既有目录加标记来接管数据。
3. 在服务器端配置独占写入权限，确认无其他客户端、同步程序或同账号进程改动目录。确认底层支持 Linux 的 openat2、flock、RENAME_NOREPLACE、目录同步和稳定文件标识。共享端的 ACL、锁和缓存语义需独立核验。某些网络文件系统无法满足要求，失败时停止。
4. 仅在 Linux 本地执行。在仓库的 `agent` 目录可用 `go build -o hl-share ./cmd/hl-share` 单独构建，将此工具放在测试卷外受保护的位置。

## 操作示例

以下为虚构参数。先核实实际挂载和目录。每条命令单独核对结果和退出状态，失败则停止。示例中版本、确认摘要和回收编号均由管理员从上一步输出中手动填写。

```sh
scratch_file() {
    action="$1"
    shift
    ./hl-share "$action" -mount /mnt/share-test -device //nas.example/scratch -dir hl-test-scratch "$@"
}
scratch_file list
scratch_file upload -name sample.bin < local-test.bin
scratch_file list
```

清单显示文件名、字节数和版本。上传只接受标准输入，不覆盖同名文件。下载仅向标准输出写入验证过的字节。本地输出文件由调用方管理，请在独立私有工作目录中使用全新文件名，下载失败时不要使用残留文件。

```sh
v='从清单复制 sample.bin 的 version'
(umask 077; set -C; scratch_file download -name sample.bin -version "$v" > received.bin)
scratch_file rename -name sample.bin -to renamed.bin -version "$v"
```

改名后版本变化。第一次执行 trash 只预览位置与版本，确认无误后再次提交相同参数和摘要。软删除只改名，文件仍占空间。清单中带有 trashId 的条目属于回收区，恢复需要回收区的新版本。原名被占用时，恢复会失败并保留双方数据。

```sh
v='从改名结果复制新的 version'
scratch_file trash -name renamed.bin -version "$v"
proof='审核预览后复制 confirm'
scratch_file trash -name renamed.bin -version "$v" -confirm "$proof"
scratch_file list
id='从回收项复制 trashId'
v='从同一回收项复制 version'
scratch_file restore -id "$id" -version "$v"
```

## 限制与异常处理

- 仅允许单层普通文件，当前用户独占、0600、单个硬链接。文件名最多 120 字节，限汉字、英文字母、数字、下划线、点和连字符。拒绝前导点或连字符、连续点、尾点、保留设备名、大小写冲突及仅修改大小写。任意不安全条目会阻止整目录操作。
- 含回收区最多 128 项，总计 128 MiB，每项最多 32 MiB。下载先在内存中校验完整文件，清单计算内容摘要。请在资源充足的设备上运行。
- 标记文件的排他锁串行化工具实例。版本绑定文件名、设备、inode、长度、时间和内容摘要。操作前重新检查挂载与文件，发布使用不可覆盖的原子改名。版本与确认摘要不授予权限。无法保证绕过锁的外部进程在操作瞬间替换源文件时仍安全，必须保持独占。
- 出现并发冲突时重新核对清单，不自动重试。若报告同步或发布结果不确定，先核查源和目标。异常中断后可能残留 `.hl-incoming-*`，这会阻止后续操作。应停止所有写入，由管理员在测试共享内核对并隔离残留，工具不会自动接管、清空或重建目录。
- 验证范围为临时目录中的文件操作和模拟的挂载表。未接入实际 NAS、CIFS 服务端、家庭设备或生产卷，未验证真实共享的一致性、权限映射和断电行为。
