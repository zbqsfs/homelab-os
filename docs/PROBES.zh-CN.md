# 受限手动测速

## 启用边界

默认 `mode=observe` 拒绝测速任务。两种模式都没有定时测速、批量测节点、主动探活、订阅更新或策略切换。浏览测速页只读取可用范围。公开演示拒绝整个家庭 API。

`hlctl` 的默认安装与现场安装都只接受 `observe`。使用测速模式须单独获得目标、流量预算和维护窗口授权，在已核验的专盘上另建独立配置目录。不得直接修改受安装清单保护的配置。目录和其中的 `homelab-observe` 均为 0700，私有配置为 0600，网页在同一目录下的 `dist`，站点的 `routerDataDir` 须与此目录完全一致。需另行核实来源和文件摘要。保留原有证书、来源地址、反向代理密钥、密码会话、数据卷和资源限制检查。禁止在同一数据目录或同一端口运行两个实例。以下为配置和隔离验收说明，未进行生产启用。

在私有 `observe.json` 中保留原有字段，将模式设为 `probe` 并添加 `probes`。以下片段只授权文档示例客户端测内网。两处开关必须同时满足。管理员需在原有 `clients` 和 `adminClients` 两张清单中，且通过密码登录。API 令牌、访客与免登录路径均无此能力。

```json
{
  "mode": "probe",
  "probes": {
    "adminClients": ["192.0.2.101"],
    "lan": true
  }
}
```

撤销时取消在途任务，停止专用服务，恢复 `mode=observe` 并移除整个 `probes`，撤下专用上传例外，校验配置后再启动。配置更换时要重启，旧配置失效后无法新建任务。导出摘要不含测试记录、服务器地址、出口地址或任务标识。

## 操作与口径

1. 登录后进入「代理 → 测速」。选择内网、外网或代理，再核对目标 ID、服务器和路径。未单独授权的选项保持锁定。
2. 点击「开始测速」，复核弹窗的目标与预计耗流，再点击「确认」。只有确认后才发起该次请求。内网测浏览器与本控制台之间的 HTTPS 路径，外网和代理由网关访问指定服务。页面显示上传、下载、开始时间、载荷计数和核验状态。
3. 可点击「取消」。离开测速页会中止请求。退出会话、客户端断开或任务到期会终止在途传输。没有独立后台测速进程。全站只容许一个活动任务，从开始计时限 20 秒，开始间隔至少 30 秒。
4. 单次上行与下行测试载荷各 1 MiB，总计 2,097,152 字节。界面按原项目以 1024 进位显示 MB。握手、协议、重传会增加实际网络开销。上行从发起端发往服务端，下行反向，Mbps 按有效载荷字节乘 8 并除以实测耗时和 10⁶。内网计时由浏览器完成，远端计时由网关完成，包含方向对应的请求延迟。短时样本受 CPU、反代、往返时延影响，不能作为链路协商速率或运营商峰值证明。断开、超时或核验失败时不展示测速成绩。部分失败只保留已计数的载荷，发送方交给网络栈的字节可能未送达。

## 外网与独立代理

外网或代理需要受控的、可信的 HTTPS 测速服务。仅在 `probes` 中增加以下配置，均由管理员离线指定。无服务、出口动态变化、无法确认独立代理或两种路径共用同一出口时，保持对应目标未配置。

| 字段 | 限制和用途 |
| --- | --- |
| `wanEgress` | 网关预期的公网 IPv4 出口。只要有远程目标就必须提供。 |
| `targets` | 最多 8 项，只允许由 ID 选择，不能从前端提交 URL、端口或代理参数。 |
| `targets[].id` | 唯一路径名。保留名称 `lan`，建议用可识别的运维标签。 |
| `targets[].host`、`address` | TLS 主机名与固定公网 IPv4。目标固定 HTTPS 443 和 `/v1/probe`。地址不经 DNS 解析。拒绝私网、回环、链路本地、文档和保留网段。 |
| `targets[].proxy` | 缺省走网关普通出站。指定时必须同时提供独占的 `port` 及 `egress`。端口范围 10240–65535，仅允许本机 127.0.0.1 上已单独绑定出口的 HTTP CONNECT 服务。代理预期公网 IPv4 须与网关出口不同。 |

不继承环境代理，不调用代理控制接口，不临时切换任何组，不提供回退路径。代理请求只能向指定监听发送固定地址的 CONNECT。网关对目标进行标准证书和主机名验证，要求 TLS 1.2 或更高版本。外网路径与代理路径均在同一条 TLS 连接上依次完成以下步骤，任何重连、重定向、路径校验失败或响应格式不符都会失败。

| 请求 | 服务端契约 |
| --- | --- |
| `HEAD /v1/probe` | 204，先核验出口，成功前不发送测试载荷。 |
| `GET /v1/probe` | 200，`Content-Type: application/octet-stream`，`Content-Length: 1048576`，恰好 1 MiB 不可压缩数据。 |
| `POST /v1/probe` | 读取恰好 1 MiB 随机载荷后返回 204，附 `X-Probe-Received: 1048576`。 |

每个响应必须单独回显该请求的 `X-Probe-Nonce`，并用唯一的 `X-Probe-Egress` 返回服务端从套接字实际观测到的来源 IPv4。禁止根据客户端传入的转发头推断出口。不能启用缓存、压缩或分块传输。这个办法核对独立隧道和指定公网出口，无法分辨共享同一公网出口的中间节点，也无法防止已获信任的测速服务虚报。未确认服务和专用监听的可信性之前不授权。

## 反向代理

只测外网或代理时，无需改变现有上传体积限制。内网传输需要单独配置一条精确匹配规则，仅加在原控制台受保护的 HTTPS 虚拟主机内。以下是 [nginx 示例](../deploy/observe/nginx.conf.example) 的可选补充，保留站点层的监听地址、SNI、Host、客户端白名单及 TLS 校验。替换示例域名与私有头文件路径，先完成语法与隔离验证。其他路由继续保持原有 64 KiB 和超时配置。

```nginx
location = /api/v1/household/probe/upload {
    proxy_pass http://127.0.0.1:4180;
    proxy_http_version 1.1;
    proxy_set_header Host console.home.example;
    proxy_set_header X-Forwarded-For $remote_addr;
    proxy_set_header X-Forwarded-Proto https;
    proxy_set_header X-Real-IP "";
    proxy_set_header Forwarded "";
    include /etc/nginx/private/homelab-observe-header.conf;
    proxy_set_header Connection "";
    proxy_set_header Upgrade "";
    proxy_buffering off;
    proxy_request_buffering off;
    proxy_cache off;
    proxy_read_timeout 25s;
    proxy_send_timeout 10s;
    client_body_timeout 8s;
    client_max_body_size 1m;
    access_log off;
}
```

下载走原有非缓冲规则，后端同时返回 `X-Accel-Buffering: no` 与 `Cache-Control: private, no-store, no-transform`。保持二进制响应不压缩。上传拒绝未知长度、分块、压缩和不等于 1 MiB 的请求。

## 接口与隔离验收

所有接口均在 `/api/v1/household/probe` 下，沿用原有会话、来源和反代检查。`GET` 根路径只读权限及上限，`POST /start` 接受 `{"id":"lan","confirm":true}` 或已授权目标的 ID。返回的随机任务标识仅放入后续请求头 `X-HL-Probe`，与浏览器会话、Host 和管理客户端绑定。内网依次调用 `POST /upload`、`GET /download`、`GET /status`。远程使用同步 `POST /run`。取消用 `POST /cancel`。后两者使用空 JSON 对象。限制时间内只能读最近一次任务的结果，状态最长可查询 60 秒，不落盘。任务冲突或冷却返回 429，过期或顺序错误不能重放。

在已备好本机依赖缓存的隔离工作区执行。测试使用回环 TLS 和 CONNECT 替身，测试拨号器没有外部网络路径。

```sh
node --test tests/household.test.mjs tests/demo.test.mjs
cd agent
GOPROXY=off go test -race -run '^TestProbe' ./internal/observe
```

浏览器回环验收需要已缓存的 Go 依赖、本机 nginx、OpenSSL、Chromium 和 Python Playwright。确保回环端口 18418、18443 空闲，在仓库根目录执行以下命令。

```sh
pnpm build
mkdir -p evidence
python3 scripts/observe-probe-test.py evidence >evidence/probe-browser.log 2>&1
```

[测速验收脚本](../scripts/observe-probe-test.py) 将 `dist/` 复制到临时目录，离线构建仅限内网测速的 Go 测试夹具，用临时证书和反代密钥启动回环 HTTPS。浏览器验证登录、确认前无主动传输、双向各 1 MiB、结果核验、冷却期 429 和四档页面宽度。输出目录可自行指定，截图文件为 `probe-lan.png`。脚本退出时关闭服务并释放临时目录。截图中的数字仅来自本机回环，不代表实际宽带或代理性能。

## 可选自管 HTTPS 测速端

`agent/cmd/hl-probe-endpoint` 供单独获准的测速主机使用。控制台不安装、不启动此服务。内网测速不使用它。仅允许独享且已获授权的固定来源出口 IP，前置防火墙也须只放行这些来源。共享 NAT、出口不稳定或无法限制访问时不得启用。来源 IP 限制无法区分共用出口的用户。不要使用 CDN、反向代理、TLS 卸载或代理转发头来替代来源验证。

服务只有一个参数 `-config`，值为私有 JSON 文件路径。缺少任一必要字段时拒绝启动。配置和私钥必须是普通文件，权限不宽于 0600。服务证书必须覆盖指定主机名且在有效期内，完整证书链需受网关信任。以下是保留网段的结构示例，不能直接用于真实测速。

```json
{
  "listen": "192.0.2.10:443",
  "host": "measure.example",
  "allow": ["198.51.100.20", "203.0.113.30"],
  "cert": "server-chain.pem",
  "key": "server-key.pem"
}
```

- `listen` 必须是显式单个本机 IPv4 和 443 端口，禁止通配监听。使用独立低权限账号和最小端口绑定权限。`allow` 接受 1–8 个不重复的确切来源 IPv4，分别与已批准的网关或专用代理预期出口对应。只将获准的测量主机填入网关目标清单。
- TCP 接受连接后先检查直接对端，再进入 TLS。最多保留 4 个获准套接字，要求 TLS 1.2 以上、正确的 SNI 和精确 Host。只支持 HTTP/1.1 的固定路径，校验同连接顺序与各步独立的随机标识。每次预检后全站冷却 30 秒，任务窗口 20 秒，一个时段内仅接受一个任务。上传、下载各限 1 MiB。
- 仅生成随机下载载荷，上传直接丢弃。响应出口地址来自连接套接字。服务不会代发请求、访问外部地址、保存载荷或记录请求头。撤销时停止该独立进程，关闭专用防火墙放行并移除网关对应目标。

下列命令只在回环测试中建立临时 TLS 服务，测试覆盖连接绑定、错误来源与伪造转发头、Host 与 SNI、顺序、重复随机标识、体积及冷却限制。

```sh
cd agent
GOPROXY=off go test -race ./cmd/hl-probe-endpoint
GOPROXY=off go vet ./cmd/hl-probe-endpoint
```
