# NAS 测试容器桥

这是 NAS 侧独立运行的 `hl-container-bridge`，仅与[本机操作客户端](../managed/README.zh-CN.md)的 NAS 适配器配对。网关和网页均不安装或启动本程序。这里记录配置契约和隔离验收，没有实机安装、授权或启动记录。

## 运行前提

在 `agent/` 下可用 `GOPROXY=off go build -o /tmp/hl-container-bridge ./cmd/hl-container-bridge` 构建与当前平台匹配的二进制。NAS 平台和 Docker 版本需独立核对。进程仅接受无参数启动，无通用命令、文件、路径或目标参数。

- 使用受控系统账户和固定的 `/usr/local/bin/docker`。Docker CLI 的本机权限可能等同宿主管理员权限。必须限制服务账户、二进制及配置目录写权限，不得将 Docker 服务公开到网络或给网关挂载套接字。
- 仅给独立测试容器添加 `homelab.managed=noncritical` 标签。人工检查镜像、宿主挂载、依赖、端口和数据恢复方式，排除敏感挂载、基础设施及生产实例。每次请求重新核实完整容器 ID 和标签。只接受状态 running 或 exited、非 privileged、无 AutoRemove 且重启策略为 no 的容器。容器重建后必须重新审批完整 ID。
- 固定读取 `/etc/hl-container-bridge/`，目录建议 0700。其下 `bridge.json`、`cert.pem`（服务器证书链）和 `key.pem`（匹配私钥）均使用 0600 常规文件，拒绝软链接和超过 64 KiB 的文件。证书 SAN 必须匹配 host，客户端须信任签发 CA。
- 环境变量 `HL_MANAGED_NAS_TOKEN` 由独立凭据管理注入两侧，使用高熵随机值，32–128 个 Bearer 字符。不得保存到配置、参数或仓库。Docker 子进程使用固定精简环境，不继承令牌或 Docker 远端配置。更改授权时先停服务，完成检查后重新启动。
- 只绑定明确的私网 IPv4，允许的端口为 1024–65535，排除 2375 和 2376。防火墙另限单一客户端。只接受直接 TLS 连接、精确来源地址、Host 含端口、单个正确的 Bearer 头。拒绝浏览器 Origin 和转发来源头。禁止经反向代理暴露。

以下 `bridge.json` 示例全部采用文档专用地址，示例本身不能授权真实容器。

```json
{
  "host": "lab.example",
  "address": "192.0.2.41",
  "port": 9443,
  "client": "192.0.2.42",
  "containers": ["aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"]
}
```

## 接口和失败处理

| 请求 | 约束与结果 |
| --- | --- |
| GET `/v1/containers/{id}` | 只返回 id、state 和 nonCritical。响应强 ETag 覆盖 ID、运行状态、最近启停时间、重启计数和安全属性。 |
| POST `/v1/containers/{id}/start` | 仅允许已退出实例。须带最近一次读取的精确 If-Match。无请求体和查询参数。 |
| POST `/v1/containers/{id}/stop` | 仅允许运行中的实例，其余条件同上。固定 `docker stop --time -1`，避免超时升级为强杀。提前验证 NAS 版本支持此语义。 |

单次只处理一个检查或变更。缺少条件返回 428，条件过期或状态已改变返回 412。仅执行固定 inspect 字段投影、start、stop，读取结果上限 4096 字节。变更后再次核对身份与状态，成功返回 204。拒绝批量、重启、任意参数、原始 Docker 输出或容器日志。

每次 Docker 命令上限 6 秒，整次桥处理上限 8 秒。超时仅能终止本地客户端，守护进程可能仍在运行任务。执行结果或回读不明时返回 503，内存中锁住该容器后续写入，仍可只读核查。锁在进程退出时消失，禁止自动重启后直接重试。须先到 NAS 原生控制台确认任务和实例、核对客户端待处理审计，独立复核后再恢复服务。不同控制面没有共享事务，必须停用其他写入者。

`go test -race ./internal/containerbridge ./internal/managed` 验证了来源、令牌、路由、白名单、标签、字段过滤、参数、条件写、防重复和内存 TLS 端到端交互。测试替换了 Docker 执行器，未调用本地 Docker 或接触 NAS。
