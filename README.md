<div align="center">

<img src="web/logo.png" alt="Mistral Bridge" width="96" height="96">

# Mistral Bridge

将 Mistral 接入 CPA，在 OpenAI 兼容客户端中使用。

[![Build](https://github.com/RzMY/MistralBridge/actions/workflows/build.yml/badge.svg)](https://github.com/RzMY/MistralBridge/actions/workflows/build.yml)
[![Go](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)](go.mod)
[![Platforms](https://img.shields.io/badge/Linux%20%7C%20macOS%20%7C%20Windows-64748b)](https://github.com/RzMY/MistralBridge/releases)

**简体中文** · [English](README_EN.md)

[下载版本](https://github.com/RzMY/MistralBridge/releases) · [构建产物](https://github.com/RzMY/MistralBridge/actions/workflows/build.yml) · [反馈问题](https://github.com/RzMY/MistralBridge/issues)

</div>

Mistral Bridge 是 CLIProxyAPI（CPA）的原生动态库插件。它对齐 Mistral 与 OpenAI Chat Completions 的请求、响应和思考字段，并提供凭证、模型映射和请求日志管理页面。开发和维护说明见[技术设计文档](docs/technical-design.md)。

本 fork 使用独立的插件 ID `mistral-bridge-comum` 和名称 `Mistral Bridge COMUMer`，可以与官方 `mistral-bridge` 同时安装；插件数据、凭证类型和原生凭证引用文件均独立。

## 功能

- **协议适配**。转换 assistant 思考字段、Mistral thinking/text 内容及流式增量响应，支持工具调用消息中的思考内容。
- **DeepSeek DSML 修复**。可为指定的上游 DeepSeek 模型开启流式 DSML 工具调用恢复；默认关闭，原生 tool_calls 不重写也不重复，存在工具调用且原 `finish_reason` 为 `stop` 或空时归一为 `tool_calls`。
- **凭证管理**。添加、编辑和测试多个 Key，批量刷新 Vibe / Studio 双池的月度与周度额度，逐个检测当前渠道额度并提示各周期重置时间，批量启用或停用凭证，切换 Vibe / Studio 使用渠道，同时设置调度优先级。Vibe 或 Studio 任一边的月度/周度额度用尽或不可用时会自动切换到另一边，额度恢复后自动切回；两边额度都确认用尽时自动停用该凭证；自动停用的凭证在重新查询额度并确认任一池可用后会自动重新启用，后台会在缓存的 `reset_at` 到期并固定延迟 2 分钟后触发查询，查询失败不会启用；手动停用的凭证不会自动启用；请求前会按缓存周期自动刷新额度。
- **额度监控**。已启用凭证按剩余额度自适应后台刷新：额度充足时活跃凭证每 30 分钟、空闲凭证每 60 分钟检查一次；任一周期已用达到 90% 或剩余不超过 5 USD 时活跃每 5 分钟、空闲每 15 分钟；已用达到 98% 或剩余不超过 1 USD 时活跃每 2 分钟、空闲每 5 分钟。凭证超过 60 分钟没有请求视为空闲；查询失败按 5、10、30 分钟退避。后台每 30 秒扫描，最多 8 个并发查询，完成一个后立即补位，不等待下一轮扫描。收到 Mistral 的 429、402 或包含额度/余额/限额关键词的错误时，会异步重新核实对应凭证，只有真实查询确认两边耗尽才自动停用。
- **模型映射**。拉取上游目录，自定义客户端模型名和思考强度映射。启用、禁用或修改映射后同步到 CPA 模型列表。
- **历史统计**。独立保存按 UTC 日期、模型和凭证汇总的累计用量，清理明细不影响历史。支持日志条数、天数及容量设置，并可通过请求数悬停查看升级或降级期间的历史完整性。[统计与升降级说明](docs/history-statistics.md)
- **请求日志**。按模型、结果、凭证、思考强度和时间范围筛选，汇总请求数、Token、缓存命中率及生成速率。
- **请求调试**。启用后同步保存协议转换前的真实原始请求、CPA 转换后的执行器输入，以及发往 Mistral 的完整请求与响应。认证信息脱敏，独立保留最近 100 条，可从请求日志对照查看，并将原始请求导入请求编辑预览。
- **请求编辑**。默认开启的独立开关映射常用 OpenAI、Responses、Claude 和 Gemini 参数。自定义规则可设置、复制、移动或删除请求体与标头字段；默认开启的自动丢弃开关清理剩余不兼容字段，并在日志提示丢弃内容。支持排序、单条启停、JSON Pointer 数组通配符、导入真实脱敏调试请求，以及 JSON 格式化和字段折叠预览。[配置说明](docs/request-edit.md)
- **凭证代理池**。在“代理设置”中维护命名代理，为每个 Key 绑定不同出口或选择独立直连。与 CPA 原生凭证代理同步，CPA 手动修改优先保留。聊天、流式、模型及额度查询共用相同规则。[配置说明](docs/proxy-pool.md)
- **面板集成**。复用 CPA / CPAMP 保存的同源管理会话，跟随面板实时切换简体中文和英文，并跟随 CPAMP 的深浅主题。独立打开控制台时，优先使用同源面板保存的语言，其次使用浏览器语言。

## 界面预览

![凭证管理](imgs/keys.png)
![历史统计](imgs/statistics.png)
![请求日志](imgs/logs.png)

## 安装与配置

需要支持 C ABI v1 和插件 schema version 10 的 CPA。已在 CPA `v8.0.78` 与 CPAMP 中验证。

### 在线安装

在 CPA 插件市场的 CLIProxyAPI源（官方源） 中安装 Mistral Bridge。

### 手动安装

1. 从 Releases 下载对应 ZIP，或从成功的 Actions 运行中下载构建产物。平台按 **CPA 所在主机或容器** 的系统和架构选择。
2. 解压，将动态库放入 CPA 插件目录对应的系统和架构子目录。以 Linux amd64 为例，路径为 `plugins/linux/amd64/mistral-bridge-comum.so`。
3. 在 CPA 配置中启用插件并重启 CPA。

```yaml
plugins:
  enabled: true
  dir: plugins
  configs:
    mistral-bridge-comum:
      enabled: true
```

| CPA 运行平台 | 支持架构 | ZIP 内的动态库 |
| --- | --- | --- |
| Linux | amd64、arm64 | `mistral-bridge-comum.so` |
| macOS | amd64、arm64 | `mistral-bridge-comum.dylib` |
| Windows | amd64、arm64 | `mistral-bridge-comum.dll` |

当前 fork 的自动发布只提供 Ubuntu amd64 / arm64 包；macOS 与 Windows 版本需自行构建。

Linux 发布包以 Ubuntu 22.04 为构建基线，适用于 glibc 2.35 及以上环境，包括 Debian Bookworm 的 CPA 镜像。Docker 部署时，插件目录需要挂载到容器内，并与 `plugins.dir` 一致。

### 第一次使用

1. 在 CPA / CPAMP 侧栏打开 **Mistral Bridge**。独立管理页路径为 `/v0/resource/plugins/mistral-bridge-comum/console`。
2. 在 **凭证管理 → 添加凭证** 中填写 Mistral Key。默认 API 地址为 `https://api.mistral.ai/v1`。
3. 进入 **模型映射**，点击 **拉取目录**，再通过 **添加映射** 选择上游模型、填写请求模型名称并保存。新映射默认启用，之后可通过列表中的状态开关启用或停用。
4. 等待“模型列表已同步到 CPA”提示，在客户端填写 CPA 的 API 地址和客户端 API Key，选择刚配置的请求模型。

首次安装的凭证、目录、映射与日志为空。拉取目录会更新上游候选列表，客户端可用模型由已启用的映射决定。独立打开管理页时，使用该面板的管理密钥连接。

## 调用模型

例如配置以下映射。

| 请求模型 | 上游模型 |
| --- | --- |
| `mistral-small` | `mistral-small-latest` |

客户端向 CPA 的 `/v1/chat/completions` 发送请求，`model` 填 `mistral-small`。

```json
{
  "model": "mistral-small",
  "messages": [{"role": "user", "content": "你好"}],
  "stream": true
}
```

请求模型名直接用于 CPA 的模型列表和调用。每个 Key 自动注册为 CPA 原生凭证；绑定留空时由 CPA 根据优先级、权重和冷却状态选择，指定凭证时只向该凭证发布模型。权重、冷却、重试与其他提供商共用 CPA 调度。[原生接入与配置](docs/native-cpa.md)

思考强度映射可填写 `high=medium, low=none`。留空会传递请求中的强度，最终可用值取决于上游模型。

在模型映射中打开 **超限时丢弃图片** 可设置每次请求的图片上限，开关默认关闭。开启后默认上限为 20 张，**批量裁剪**每批省略最早的 10 张。连续追加图片时，总数为 21～30 张的请求都省略前 10 张，到第 31 张才省略前 20 张，便于复用缓存前缀。选择 **滑动窗口** 则只省略超过上限的张数。映射表显示当前状态和参数，预览及请求日志可查看实际省略的位置。

在 **请求编辑** 中配置输入字段转换。例如 `seed` 自动映射为 `random_seed`，`max_completion_tokens` 自动映射为 `max_tokens`；已有非空原生值时保留原值。内置映射之后执行自定义规则，再应用模型映射、思考强度映射、凭证和使用渠道。普通与流式请求使用相同规则，保存后无需重启。输入标头仅作为规则来源，需通过规则明确设置或复制才能转发给上游。

## 额度、日志与数据

| 项目 | 行为 |
| --- | --- |
| 调试明细 | 默认关闭。启用后保存完整上游请求和响应，可能包含提示词与模型输出；认证头及已配置 Key 会脱敏。仅保留最近 100 条且总量最多 256 MiB，超过单条上限的明细不会保存。关闭模式不会自动删除已有明细。 |
| 使用渠道 | 可选择 Vibe、Studio / API 或按 Key 创建来源。Vibe 注入 `metadata.call_source="vibe_code"`，Studio 移除该字段并保留其他 metadata。切换后新请求生效，无需重启。创建来源与使用渠道分别显示。 |
| CPA 原生额度 | 在支持插件额度的 CPA 管理页直接查看套餐、Vibe／Studio 双池的月度与周度额度并刷新，与插件页面共用缓存。[接入与面板兼容性](docs/native-cpa.md) |
| 月度与周度额度 | 同时展示 Vibe 与 Studio / API 的月度额度和 Mistral `windows` 返回的周度（及其他周期）额度，包括剩余量、用量比例、重置时间、按量付费与刷新状态，并突出当前请求渠道。同一组织的多个 Key 共享对应额度池。 |
| 额度不可用 | 显示接口返回的状态或错误；存在历史结果时保留结果与时间。自定义 API 地址显示额度查询不可用。 |
| 请求明细 | 时间、请求模型、上游模型、思考强度、结果、掩码凭证、首字时间、总耗时与 Token 用量。 |
| 统计范围 | 历史统计首页默认展示全部历史总量，并支持昨天及自定义时间范围；日志页展示匹配的保留明细。历史缺失字段显示 `—`，无法恢复或确认完整性的历史会明确提示。 |
| 日志保留 | 默认最多 10,000 条、30 天、32 MiB，同时满足三项限制；可在请求日志第二行的保留设置中调整。清空明细与重置统计分别操作。 |
| 缓存命中率 | 已返回缓存用量的请求中，缓存 Token 总量占输入 Token 总量的比例。 |
| 平均 Token 速率 | 成功流式请求的输出 Token 总量，除以首字后的生成耗时总和。非流式请求的首字时间显示 `—`。 |

Studio 渠道使用上游默认计费，最终扣费由 Mistral 判定。远程实测中，Studio 来源 Key 可通过 Vibe 标记改扣 Vibe 池；Vibe 来源 Key 去掉标记后仍扣 Vibe 池。页面在后一种配置下显示提示，不将所选渠道视为已确认的实际扣费池。

状态保存在 `<auth-dir>/plugin-data/mistral-bridge-comum/state.json`，请求元数据保存在同目录的 `requests.jsonl`，调试明细位于 `debug-logs/`，历史统计账本和保留设置位于 `telemetry/`。未取得 CPA `auth-dir` 时使用 `$HOME/.cli-proxy-api/plugin-data/mistral-bridge-comum`，也可通过 `MISTRAL_BRIDGE_DATA_DIR` 指定目录。

`state.json` 包含上游 Key，页面仅展示掩码。容器部署请持久化插件目录和数据目录。要重新体验首次使用流程，可以停止 CPA 后备份并移走该插件的数据目录，再启动 CPA。

代理配置保存在同一 `state.json` 的 `proxy_url` 字段中，保存后对新请求生效。点击“沿用 CPA 配置”，或清空代理地址后保存，即可恢复 CPA 的 HTTP 回调通道。凭证独立代理优先于插件默认值；两者均为空时才沿用 CPA 全局配置。代理池与 CPA 的协调规则见 [凭证代理池](docs/proxy-pool.md)。独立传输保留插件日志和调试明细，但不经过 CPA 的 `host.http` 回调。

插件内置下载页面中的 23 个模型 TPM/RPS 限额，预算不足及上游 429 会反馈给 CPA 原生冷却与回退。普通和流式请求均适用。[限额、调度与测试说明](docs/rate-limits.md)

## 源码结构

```text
cmd/mistral-bridge/    动态库入口、C ABI 导出与宿主回调适配
internal/bridge/       插件业务逻辑及同包 Go 测试
internal/bridge/data/  编译时内嵌的模型限额与请求字段定义
web/                  控制台前端、图标及 Go embed 资源入口
docs/                 技术设计与功能说明
scripts/              构建发布工具、集成检查与资源更新脚本
imgs/                 README 展示截图
```

Go 测试与对应实现放在同一目录。`build/`、`dist/` 和 `archives/` 用于本地构建产物及归档，已由 Git 忽略。构建动态库时指定 `./cmd/mistral-bridge`；测试和静态检查从仓库根目录运行。

## 从源码构建

使用 Go 1.26.11 和目标平台的 C 编译器。在 Linux amd64 环境中执行以下命令。

```sh
CGO_ENABLED=1 GOAMD64=v1 CGO_CFLAGS="-O2 -g -march=x86-64" \
  go build -trimpath -buildvcs=false -buildmode=c-shared \
  -ldflags="-s -w -X github.com/RzMY/MistralBridge/internal/bridge.pluginVersion=0.5.20" \
  -o build/mistral-bridge-comum.so ./cmd/mistral-bridge
```

当前 fork 的发布工作流只构建 Ubuntu 的 amd64 / arm64 包，其他平台可按相同方式在原生环境自行构建；CPU 基线为 amd64 v1 或 ARMv8.0。测试与打包命令在发布工作流中维护。[构建工作流](.github/workflows/build.yml)

```sh
go test -race -count=1 ./...
go vet ./...
node --check web/app.js
python3 -m unittest discover -s scripts -p 'test_*.py' -v
```

## 自动构建与发布

推送到 `main` 会执行测试、检查、Ubuntu amd64 / arm64 构建及动态库加载验证，并生成保留 14 天的 `mistral-bridge-comum-dev-<commit>` Actions 产物。

推送 `v0.5.20` 这样的数字版本 tag，会执行相同流程，并在全部通过后创建带发布说明的 **Release 草稿**。插件元数据使用 tag 中的版本号。草稿包含 Ubuntu amd64 / arm64 两个 ZIP 和 SHA-256 `checksums.txt`，ZIP 名称采用 `mistral-bridge-comum_<version>_<goos>_<goarch>.zip`，内部根目录放置对应动态库。

```sh
git tag v0.5.20
git push origin v0.5.20
```

请将示例版本替换为本次发布版本。重跑会更新已有草稿及附件；已公开的版本受到保护。审核草稿后手动发布，商店通过 GitHub 最新发布接口发现版本。工作流使用仓库自动提供的 `GITHUB_TOKEN`。[插件商店规范](https://github.com/router-for-me/CLIProxyAPI-Plugins-Store#release-requirements)

## 致谢

感谢 CPA 提供插件运行时、magpie 提供 Mistral 协议适配参考，以及 ClinePassBridge 的管理界面与文档组织参考。[CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) · [magpie](https://github.com/yetone/magpie) · [ClinePassBridge](https://github.com/xiao-qiu-qiu/ClinePassBridge)

项目图标基于 Mistral 像素标记增加桥接元素，用于识别此社区插件。Mistral 名称与原始标记归 Mistral 所有。[品牌素材](https://mistral.ai/brand/)
