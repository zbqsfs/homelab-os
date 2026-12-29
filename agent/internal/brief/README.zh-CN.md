# hl-brief 单份脱敏摘要 MCP

`hl-brief` 是独立的本地只读进程。管理员从家庭观测页的导出功能取得 `summary.json`，自行核准所含的统计信息，使用文件描述符 3 将这一份常规文件交给进程。进程不接受路径、启动参数或环境变量指定的输入，不读站点配置，不访问网关或网络。更新数据必须由管理员重新提供导出并启动新会话。导出仍含家庭活动规模信息，按私有文件保护。

## 使用方法

在 `agent/` 下构建。将下例中重定向的文件换为已授权的导出。MCP 宿主必须能为子进程预先打开描述符 3。仅支持标准输入输出的宿主可由管理员使用固定文件的本地启动脚本完成重定向，脚本不得转发模型传入的参数。

```sh
GOPROXY=off go build -o /tmp/hl-brief ./cmd/hl-brief
/tmp/hl-brief 3<summary.json <<'REQUESTS'
{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"offline-check","version":"1"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/list"}
{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"household_summary","arguments":{}}}
REQUESTS
```

标准输入和输出均使用每行一个 JSON-RPC 2.0 消息，单行须小于 16 KiB，不支持批量。支持 MCP 2025-11-25、2025-06-18、2025-03-26、2024-11-05 的基本初始化、ping 和工具调用。只提供无参数工具 `household_summary`，无资源、命令、订阅、写入或文件选择接口。请求 ID 使用整数或不超过 96 位的字母、数字及 `_.:-`。

## 数据含义

只接受观测服务 `/export` 当前格式，最多 256 KiB。顶层必须含 devices、services、sources、hours 四个字段。设备和服务数为不超过一百万的非负整数。固定 13 个来源仅允许 ok、denied、unavailable、pending、paused、stale、unconfigured 状态。小时记录最多 2161 条，毫秒时间必须整点递增。重复键、额外字段、无效状态、负数、溢出或超限均拒绝。

工具的文本结果为 JSON，包含设备数、服务数、固定来源的状态、已记录小时桶数 `hourBuckets` 和这些桶的上下载总字节数 `uploadBytes`、`downloadBytes`。时段可能存在缺口，不能推算完整日用量。空历史保留两个 null，实际记录的零值仍为零。不返回各小时时刻、原始明细、设备身份、事件、标签和地址。启动错误只写固定诊断到标准错误。

在 `agent/` 下执行 `GOPROXY=off go test -race -count=1 ./internal/brief` 检查握手、重复读取、脱敏、无历史、缺字段、非法工具参数、超限和溢出。
