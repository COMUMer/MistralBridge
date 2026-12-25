# Mistral Bridge 技术设计

本文面向维护插件、排查协议问题和构建发布包的开发者。功能行为以当前源码为准。

## 设计边界

Mistral Bridge 是 CLIProxyAPI（CPA）的原生 Go 动态库插件。CPA 负责接收客户端 HTTP 请求、管理 API 鉴权、执行模型路由，以及提供带 CPA 网络代理配置的 HTTP 回调。插件负责凭证和映射状态、Mistral 请求转换、响应规范化、用量统计和管理页面。

插件通过 CPA 提供的 C ABI v1 和 JSON RPC 方法与宿主通信。未配置独立代理时，网络请求使用 `host.http.do` 或 `host.http.do_stream`，沿用 CPA 的 HTTP 出口策略。配置独立代理后，由 [proxy.go](../internal/bridge/proxy.go) 使用 Go HTTP Transport 发送请求，显式覆盖环境代理，支持 HTTP、HTTPS、SOCKS5 和 SOCKS5H。该路径保留插件日志和调试捕获，但不经过 CPA 的 HTTP 回调日志。主要入口位于 [main.go](../cmd/mistral-bridge/main.go)、[plugin.go](../internal/bridge/plugin.go) 和 [mistral.go](../internal/bridge/mistral.go)。

控制台 HTML、CSS、JavaScript 和图标通过 Go `embed` 编译进动态库。面板内打开时复用同源 CPA / CPAMP 管理会话；直接打开控制台时显示管理密钥连接入口。

```mermaid
flowchart LR
    Client[OpenAI 兼容客户端] --> CPA[CPA API 与模型路由]
    CPA --> Plugin[Mistral Bridge executor]
    Plugin --> State[凭证与模型映射]
    Plugin --> HostHTTP[CPA host.http 回调]
    Plugin --> IndependentProxy[已配置的插件独立代理]
    IndependentProxy --> Mistral
    HostHTTP --> Proxy[CPA 网络代理配置]
    Proxy --> Mistral[Mistral API]
    Mistral --> HostHTTP
    HostHTTP --> Plugin
    Plugin --> CPA
    CPA --> Client
    Panel[CPA 或 CPAMP 管理面板] --> Management[插件管理 API]
    Management --> Plugin
```

## 插件生命周期

`cmd/mistral-bridge/main.go` 导出 `cliproxy_plugin_init`、`cliproxyPluginCall`、`cliproxyPluginFree` 和 `cliproxyPluginShutdown`。初始化时注册 ABI 版本 1 和宿主回调函数。每个 RPC 请求通过 `internal/bridge.HandleMethod` 分派，响应包装为 `{ "ok": true, "result": ... }` 或包含 HTTP 状态的错误对象。

`plugin.register` 返回 schema version 10、插件元数据和能力声明。当前声明的主要能力如下。

| 能力 | 用途 |
| --- | --- |
| `model_provider` | 从已启用映射生成 CPA 模型列表 |
| `auth_provider` | 解析 CPA 原生凭证文件；执行器使用宿主选定的凭证 |
| `executor` | 执行非流式和流式 Chat Completions |
| `thinking_applier` | 将 CPA 思考级别写入请求字段 |
| `management_api` | 注册控制台页面与管理路由 |
| `usage_plugin` | 注册用量回调，目前返回空结果 |
| `quota_provider` | 将双池计费额度（月度、周度及其他 `windows` 周期）转换为 CPA 原生套餐、金额摘要与额度组 |

`executor.count_tokens` 返回 HTTP 501，因为当前上游路由不提供此插件能力。

## 模型与凭证解析

模型映射包含请求模型名、上游模型名、可选思考映射、可选凭证绑定和启用状态。`model.static` 提供目录并同步凭证，`model.for_auth` 按启用状态和绑定关系发布每个凭证的可用模型。客户端使用模型别名；如需前缀，在 CPA 原生凭证中配置 `prefix`，由 CPA 解析。插件不再强制接管带 `mistral-bridge-comum/` 的请求。

每个已发布模型声明 128,000 的上下文长度、8,192 的最大输出 Token，并声明 `temperature`、`top_p`、`max_tokens`、`reasoning_effort`、`tools`、`tool_choice` 和 `stream` 参数。

请求处理按以下规则选择凭证。

1. 映射包含 `key_id` 时，只考虑绑定且已启用的凭证。
2. 映射未绑定凭证时，考虑全部已启用凭证。
3. 通过 `auth_provider` 注册每个 Key；`model.for_auth` 按绑定发布模型，由 CPA 完成凭证选择，执行器严格使用所选 AuthID。

映射不存在、被禁用或没有可用凭证时，请求不会发给 Mistral。凭证优先级范围为 `-1000` 到 `1000`。

模型目录拉取调用凭证 API 地址下的 `/models`。如果目录条目都没有 `completion_chat` 字段，目录中的非空模型 ID 会作为候选项；只要上游提供了该字段，插件就只保留值为 `true` 的模型。目录同步只更新候选目录，不会自动创建或启用映射。

模型映射和 CPA 模型列表通过 revision 同步。`models_revision` 只对启用映射的客户端模型名计算 SHA-256 前 12 字节，因此修改上游模型、思考映射、图片裁剪、凭证绑定或停用映射不会触发模型重新发布；凭证侧另以启用映射的客户端模型名与绑定凭证计算 `nativeModelRevision`，用于更新引用文件的 `bridge_models_revision`。控制台调用 CPA 自身的 `PATCH /v0/management/plugins/mistral-bridge-comum/config` 写入该 revision，CPA 随后调用 `model.static` 重新读取模型。此时插件更新 `published_revision`，控制台通过两者相等判断同步完成；revision 未变化时控制台直接跳过发布请求。这个配置路径由 CPA 提供，不是插件注册的自定义管理路由。

## 请求转换

执行器只处理 OpenAI Chat Completions 格式。`request_edit.go` 提供输入标头与请求体的编辑模块，配置保存在 `state.json` 的 `request_edit` 中；旧状态和首次安装默认开启内置映射及 `auto_drop_incompatible`，自定义规则为空。普通和流式请求通过 `prepareCompletionRequest` 使用同一配置快照，先执行内置映射、再顺序执行自定义规则，然后清理剩余不兼容字段，最后应用模型、思考映射、使用渠道、凭证与请求模式。详细字段对照和规则 API 见[请求编辑说明](request-edit.md)。

`request_filter.go` 使用编译进动态库的 `internal/bridge/data/request_schema.json` 字段投影清理明确禁止额外属性的对象，按 discriminator 选择已知消息、内容块和工具类型。开放对象和不明确的分支保持原内容，不将字段清理当作值校验。投影由 `scripts/update_request_schema.py` 从官方 OpenAPI 生成，不引入运行时依赖。`auto_drop_incompatible` 缺省或 `null` 时按开启处理，显式 `false` 持久化后重载保持关闭。

自动清理生成 `dropped_count` 和 `dropped_fields`，通过请求 trace 写入普通日志，即使调试模式关闭也保留。明细记录 JSON Pointer 路径、原因和值摘要；认证内容先脱敏，再按数量和字节限制截断。查询支持路径和值搜索，预览返回同一清理报告。原始请求、完整提示词不因该功能整体写入普通日志。

每条消息的 OpenAI `developer` 角色会转换为 Mistral 支持的 `system` 角色，消息内容和顺序保留。转换在插件执行器中完成，同时覆盖 Chat Completions 入口与 CPA 转换后的 Responses 请求，以及流式和非流式调用；工具参数 schema、工具调用参数与 metadata 内的同名文本不受影响。Mistral 不支持 `developer` 角色，直接透传会触发 `body.messages[i]` 的 `union_tag_invalid` 和 HTTP 422。

消息 `content` 数组中各内容块的 `cache_control` 会在发送前移除。该客户端缓存提示字段不属于 Mistral 内容块 schema，透传会触发 HTTP 422。文本、多模态内容和工具参数 schema 保留。

开启内置映射时，OpenAI 请求顶层的 `store`、`stream_options`、`user`、`logit_bias`、`prompt_cache_retention`、`safety_identifier` 会移除；这些字段不在 Mistral 原生请求 schema 中。`max_completion_tokens`、`max_output_tokens` 等别名转换为 `max_tokens`，`seed` 转为 `random_seed`，停止序列和 Gemini 采样参数映射到对应原生字段。已有非空原生字段优先。工具参数 schema 与 metadata 内同名字段不受影响。关闭内置开关后这些转换及角色、消息附加字段的兼容处理停止，自定义规则继续生效。

自定义规则支持 body/header 之间的复制或移动，以及设置 JSON 值、删除字段和通配符路径。标头名称大小写不敏感；输入标头只用于取值，输出仅包含规则明确写入的标头与执行器标准标头。规则保存前校验路径、操作、JSON 值及标头合法性，不能改写 model、stream、鉴权或传输标头。运行时路径类型不匹配返回 HTTP 400 和规则定位信息，不发送上游请求。设置值以 `value_json` 字符串持久化，避免浏览器处理 64 位整数时失去精度。

### 思考字段

请求顶层的 `reasoning_effort` 经过映射后发送给上游。映射项以逗号分隔，例如 `high=medium, low=none`。没有配置映射时，请求值会被规范化为小写。`off` 会转换为 `none`。配置了映射但没有匹配项时，仍传递规范化后的原值。

消息中的 `reasoning_content`、`reasoning` 和 `reasoning_details` 会被抽取并移除。只有 `assistant` 消息会把思考文本编码为 Mistral 的 `thinking` 内容块，并放在文本内容之前。已有数组内容会保留并接在思考块后面，工具调用等其他消息字段保留。

### 流式与非流式请求

非流式请求通过统一 HTTP 分派发送到凭证 API 地址下的 `/chat/completions`。配置独立代理时使用插件 HTTP Transport，否则调用 `host.http.do`。插件读取原始响应体并规范化后返回 CPA。

流式请求根据配置通过插件 HTTP Transport 或 `host.http.do_stream` 打开上游流。插件确保请求中的 `stream` 为 `true`；默认内置映射移除 OpenAI 的 `stream_options`，使用 Mistral 原生流式 usage。上游数据由本地响应体或 `host.http.stream_read` 分块读取，插件逐行规范化 SSE 事件，再通过 `host.stream.emit` 传给 CPA。客户端断开时，普通模式结束读取；调试模式会继续读取上游以保存完整响应。流关闭时释放响应体和请求上下文。

### 响应规范化

非流式响应的 `choices[].message.content` 和流式响应的 `choices[].delta.content` 如果是 Mistral 内容块数组，插件会拼接其中的 `text` 块作为 OpenAI `content`，并把 `thinking` 块文本写入 `reasoning_content`。数组中其他类型的内容块当前不会转换。响应根对象、usage、finish reason 和工具调用等其他字段会保留。流式模式对每个 `data:` 事件执行相同转换，其他 SSE 行原样转发。

非流式响应和 SSE usage 都会提取输入、输出和总 Token。缓存 Token 从 `prompt_tokens_details.cached_tokens` 或兼容字段 `num_cached_tokens` 读取。`total_tokens` 缺失时由输入与输出 Token 相加得到。

### DeepSeek DSML 流式修复

流式响应可在配置 `dsml_repair` 开启后，对配置白名单中的上游 DeepSeek 模型执行 DSML 工具调用恢复。开关默认关闭；模型必须同时满足白名单匹配（忽略大小写）、映射后的上游模型名和 DeepSeek 模型名前缀。配置保存在插件状态中，控制台“DSML 修复”页和 `PATCH /dsml-repair` 均可更新。

修复层位于 `normalizeChoices` 之后、`host.stream.emit` 之前，按 choice 与 `content`、`reasoning_content`、`reasoning` 字段分别维护状态。它识别带 DSML marker（全角/半角竖线、单/双竖线及可选空白）和不带 marker 的已知结构标签，支持 `tool_calls`、`function_calls`、`calls`、`invoke`、`parameter`、缺失外层包裹、多个 invoke、多行参数、自闭合空参数以及 `string="true|false"`。工具名从最终上游请求的 `tools` 校验；没有工具声明或 `tool_choice=none` 时不生成调用，但仍会清理正文中的 DSML 文本。代码块和行内代码按增量 Markdown 状态屏蔽（简化实现，不覆盖全部 CommonMark 边界）；该屏蔽作用于 DSML 参数值之外的正文，参数值内的反引号不改变外层 Markdown 状态。参数值内出现结构闭合标签时，解析器按结构结束处理；当前 invoke 尚未结束时，若随后出现非空白正文、重复的参数闭合或缺失必要的参数闭合，则该 invoke 判为无效，不会下发截断参数。由于 DSML 没有转义机制，参数值内完整嵌套 DSML 结构（包括成对的结构闭合标签）不在支持范围内，可能提前结束外层调用。流结束时的未完成标签候选按残缺丢弃；未完成块的回退文本会在输出前再次清理识别到的 DSML 标签。

完整且校验通过的 invoke 在闭合时构造调用；生成 ID 采用 Mistral 要求的 9 位字母数字，并避免同一响应内重复（包括同事件已出现的原生 ID）。恢复出的调用延迟到该 choice 的 finish 前下发：如果上游原生 `tool_calls` 已经出现，则丢弃恢复结果并保留原生调用，避免重复。最终 choice 存在工具调用且原 `finish_reason` 为 `stop` 或显式空字符串时改为 `tool_calls`；`null`、缺失值视为尚未结束，`length`、`content_filter` 保留原值。合成帧复用当前响应信封、不携带 usage，原始 finish、usage 和 `[DONE]` 的相对顺序保持不变；finish 事件同时携带正文与未闭合 DSML 时，先输出当前正文，再输出残缺块的回退文本，避免顺序反转。单个 invoke 字节数、参数数量、标签缓冲、回退文本缓冲和待发送调用数量均有上限：单个 invoke 字节数、参数数量或待发送调用数量超限时不生成对应调用；标签缓冲超限时丢弃超长候选并使当前 invoke 失效；回退文本缓冲超限时截断回退文本；均不泄漏原始标签。

本次修复只接入流式路径；非流式响应的现有规整行为本次未修改。

上游错误支持字符串消息以及 `detail`、`error.detail`、`message.detail` 和 `error.message.detail` 包装的校验数组。校验摘要只保留字段路径 `loc` 和原因 `msg`，不向客户端转发包含原始请求数据的 `input`。

## 模型限额调度

`native_auth.go` 注册原生凭证并同步其生命周期；模型注册只补写缺失或变化的引用文件，不再强制重写全部 Key。CPA 执行优先级、权重、重试和上游错误冷却。`rate_limits.go` 只检查所选凭证的 RPS Token Bucket 和 TPM 预留；在突发额度内即时放行，耗尽后排队，超出等待上限时返回结构化临时冷却提示。普通请求在响应后结算，流式请求由 relay 在完成或中断时结算。具体限额、估算边界和集成测试见 [模型限额与冷却](rate-limits.md)。

## 凭证与额度

凭证记录包含名称、API Key、上游 API 地址、启用状态、优先级、创建时间、创建来源 `source`、使用渠道 `channel` 和双池额度 `quotas`。每个池保留月度字段（`limit`、`used`、`remaining`、`used_percent`、`reset_at`），并将 Mistral 预算响应 `windows` 中的周度及其他周期（如 `5h`）归一化到 `windows` 列表；同一周期名称存在多个计量范围时优先 `user`，其次 `member`，最后 `customer`。API Key 保存在本地 `state.json`。管理 API 返回的 `safeKey` 不包含原始 Key，只返回尾号掩码和供控制台管理使用的公开字段。

渠道可选 `auto`、`vibe`、`studio`；旧记录未配置渠道时按创建来源选择，`chat` 对应 Vibe，`api` 对应 Studio。创建来源未知时自动模式保持原请求，页面提示可手动选择。普通和流式聊天请求在协议转换后统一处理渠道：Vibe 覆盖 `metadata.call_source` 为 `vibe_code`，Studio 移除该键；其他 metadata 保留，空 metadata 对象移除。改变标记的值不能用于强制 Studio 计费。Studio 路径使用上游默认计费，实测 Vibe 来源 Key 仍可能扣 Vibe 池，因此页面标识当前请求渠道，并为此配置显示扣费提示。

连接测试通过所选凭证请求模型目录。额度查询只对 Mistral 官方 HTTPS 主机启用，并按插件代理配置选择独立 HTTP 通道或 CPA HTTP 回调，请求 Vibe 身份、预算和订阅接口。`whoami.plan_type` 保存创建来源，身份查询失败不阻断双池预算查询。`quotas.vibe` 与 `quotas.studio` 分别读取 `vibe_budget`、`api_budget`：顶层 `initial_budget` 与 `usage_percentage` 作为月度额度，`windows` 数组解析为周度、`5h` 等额外周期（缺少顶层月度字段时可从 `name=month` 的窗口回退），按量付费设置也按池解析。额度刷新按凭证 ID 合并并发请求，5 分钟内默认复用已有结果。批量刷新入口使用最多 12 个工作协程并发拉取多个凭证，汇总结果与失败信息一次性返回；控制台不再为每个凭证各发一个请求。单池失败保留该池上次成功结果与时间，并附带最新错误；并发切换渠道不会被额度刷新覆盖。保留旧 `quota` 字段作为当前请求渠道的预算视图，旧单池缓存不会误用于另一个池。

额度检查 `POST /keys/quota/check` 始终刷新该凭证，检查当前使用渠道的月度额度与 `windows` 中每个周期是否仍有剩余，返回 `usable`、`over_limit`、按周期明细和最新 `safeKey`；按量付费开启时仍判定套餐额度是否超限，并在界面提示超额可能继续计费。Mistral 的 `windows` 条目可能省略 `amount`/`used` 字段，此时仍保存 `usage_percentage`、`resets_at` 并展示周度等周期；`has_limit` 用于区分是否存在可用的绝对额度金额，超限判断则始终以百分比为准。部分账号也可能只返回 `usage_percentage` 和 `resets_at`，此时月度额度同样可以仅按百分比展示，周度等窗口仍保留。

当前渠道的额度池不可用时，执行请求前先检查另一边额度池；Vibe 与 Studio 之间可双向自动切换，任一池的月度或全部 `windows` 出现耗尽、无可用额度或查询不可用时切到另一边，额度恢复或 `reset_at` 到期后自动切回。请求前若额度缓存超过 5 分钟，会在调度锁外按 Key 串行刷新一次。两边额度数据都明确确认耗尽（非临时查询错误）时，自动停用该凭证并同步到 CPA 原生凭证，同时记录 `auto_disabled` 标记。自动停用的凭证在额度刷新发现任一边恢复可用时自动重新启用，自动启用前必须有一次成功的新鲜额度查询；后台每 30 秒根据缓存的 `reset_at` 检查一次，重置时间到期并固定延迟 2 分钟后只触发一次实际额度查询，查询成功且任一边可用才恢复启用，查询失败时保持停用。后台对同一凭证的重复查询至少间隔 5 分钟。手动停用或手动启用都会清除 `auto_disabled` 标记，因此手动停用的凭证不会被自动启用。两边都耗尽时请求调度会直接返回 429，不再发往上游。原生凭证引用文件的同步只处理本次变更涉及的 Key（模型目录或模型绑定变化时更新全部 Key 的 `bridge_models_revision`）；启用、停用和编辑不再为此读取或重写所有 CPA 凭证文件。同步优先直接扫描 CPA auth 目录中的确定性引用文件，内容未变时跳过 `host.auth.save`，仅在 auth 目录尚未解析或不存在时回退到 `host.auth.list`。控制台在批量或单条启停后直接使用响应中的最新状态，不再重新请求 `/state` 触发全量同步；模型映射、目录拉取和默认代理保存也直接复用接口返回的完整状态。初始化连接仍会通过不带参数的 `GET /state` 发现 CPA 原生修改并修复缺失引用文件；其余已由后端完成定向同步的操作（新增/编辑凭证、代理池保存/删除、调试开关）以及模型发布轮询使用 `GET /state?sync=0` 读取插件状态，跳过这份全量扫描。不带 `sync=0` 的 `GET /state` 保持原行为。

`PATCH /proxy` 接收 `proxy_url` 字符串；空字符串恢复沿用 CPA 配置。配置经过协议、主机和端口校验，并通过现有原子状态写入持久化；保存失败时回滚。代理支持 URL 中的认证信息，设置页直接显示地址。聊天请求开始时读取代理配置快照，保存变更不切换正在进行的流。代理 Transport 复用连接，切换配置或插件关闭时清理空闲连接。

后台额度监控（`quota_watch.go`）每 30 秒扫描一次当前状态，最多同时发起 8 个查询；某个查询完成后立即唤醒监控并补位，不等待下一轮 30 秒扫描。只查询已启用且未自动停用的凭证。额度充足时活跃凭证每 30 分钟、超过 60 分钟无请求的空闲凭证每 60 分钟查询；任一周期已用达到 90% 或剩余不超过 5 USD 时活跃每 5 分钟、空闲每 15 分钟；已用达到 98% 或剩余不超过 1 USD 时活跃每 2 分钟、空闲每 5 分钟。没有额度数据的凭证会尽快查询。耗尽周期的 `reset_at` 加固定 2 分钟延迟到期且额度快照早于该时间时会额外触发查询。查询失败按 5、10、30 分钟退避，成功或外部刷新后重置；后台使用请求完成时间记录请求活跃度，凭证明细变化以 `state.json` 中的额度更新时间判断。

上游推理请求返回非 2xx 时，`mistral.go` 在普通与流式路径以及续写重试路径检查状态码和错误正文：429、402，或正文包含额度、余额、信用、月度/周度限额、rate limit 等关键词时，会为该请求实际使用的凭证排入一次立即核实；同一凭证 30 秒内不重复排队。核实通过后台唤醒通道异步执行，重复使用实际额度查询和每 Key 锁：只有查询成功且确认两边耗尽才触发自动停用，429 等错误本身不会直接停用凭证。查询失败则保持原启用状态并按监控退避规则重试。

## 管理 API

管理路由由 `management.register` 注册，路径前缀为 `/v0/management/plugins/mistral-bridge-comum`。鉴权由 CPA 管理 API 负责，插件没有单独的管理密钥。控制台资源路径为 `/v0/resource/plugins/mistral-bridge-comum/console`。

| 方法和路径 | 行为 |
| --- | --- |
| `GET /state` | 返回凭证掩码、模型目录、映射、调试/代理/请求编辑/DSML 修复设置和 revision |
| `PATCH /request-edit` | 独立更新内置映射开关或替换有序自定义规则，保存失败回滚 |
| `PATCH /dsml-repair` | 更新流式 DeepSeek DSML 修复开关及上游模型白名单 |
| `POST /request-edit/preview` | 使用当前配置预览输入标头和请求体，不调用上游 |
| `GET /request-edit/debug-records` | 搜索、分页返回仍有调试明细的记录元数据 |
| `GET /request-edit/debug-record?id=...&kind=...` | 默认读取真实原始请求，可显式选择执行器输入或上游请求，不读取完整响应，不调用上游 |
| `POST /keys`、`PATCH /keys` | 添加或编辑凭证 |
| `POST /keys/test`、`POST /keys/quota` | 测试凭证或刷新单个凭证额度 |
| `POST /keys/quota/refresh` | 按 `ids`（省略时为全部）并发刷新多个凭证额度，支持 `force` 跳过 5 分钟缓存 |
| `POST /keys/quota/check` | 刷新并检测单个凭证当前渠道的额度，返回可用性、超限周期和最新 `safeKey` |
| `PATCH /keys/channel` | 持久化渠道切换，保留凭证其他设置、创建来源与双池额度 |
| `PATCH /keys/toggle` | 接受单个 `id` 或 `ids` 数组批量启用、停用凭证，并返回最新公开状态 |
| `DELETE /keys/delete` | 删除凭证并解除模型绑定 |
| `POST /models/sync` | 从上游拉取候选模型目录 |
| `POST /models`、`PATCH /models` | 添加或编辑映射，或批量切换启用状态 |
| `DELETE /models/delete` | 删除映射 |
| `GET /logs` | 查询筛选后的保留日志和统计 |
| `GET /stats`、`DELETE /stats` | 查询历史日汇总或重置统计周期 |
| `GET/PATCH /telemetry/settings` | 查询或更新日志条数、天数和容量上限 |
| `GET /logs/debug?id=...` | 读取一条调试记录 |
| `PATCH /debug`、`DELETE /debug` | 启用或关闭调试模式，或清理调试明细 |
| `DELETE /logs` | 清空普通请求日志和调试明细 |

## 数据与日志

默认数据目录由 CPA 提供的 `auth-dir` 决定。插件数据位于 `<auth-dir>/plugin-data/mistral-bridge-comum/`。如果宿主未提供该目录，插件使用 `$HOME/.cli-proxy-api/plugin-data/mistral-bridge-comum/`。设置 `MISTRAL_BRIDGE_DATA_DIR` 后会优先使用该目录。

| 文件或目录 | 内容和限制 |
| --- | --- |
| `state.json` | 凭证、模型目录、模型映射、调试模式、代理、请求编辑和 DSML 修复设置 |
| `requests.jsonl` | 兼容旧版的请求明细；默认最多 10,000 条、30 天、32 MiB，达到限额后分批清理 |
| `telemetry/` | 独立版本的保留设置、历史日汇总快照及有界恢复 journal |
| `debug-logs/<id>.json` | 单条调试交换记录，最多保留 100 条，总量最多 256 MiB |

状态变更通过临时文件和原子替换写入。写入期间使用互斥锁，写入失败会恢复内存中的旧状态。插件创建数据目录时请求 `0700` 权限，并将状态、请求日志和调试文件设置为 `0600`。`state.json` 中的 API Key 是明文，因此 CPA 数据卷需要作为凭证存储保护。

普通请求日志记录时间、请求和上游模型、思考强度、凭证标签及掩码、状态码、首字时间、总耗时和用量。日志接口保留筛选后的统计字段以兼容旧客户端，日志页只展示明细；历史统计首页基于独立保存的 UTC 日汇总并绘制趋势图，清理明细不影响累计。迁移、升降级边界和恢复协议见[历史统计设计](history-statistics.md)。缓存命中率按报告缓存用量的请求计算缓存 Token 总和除以输入 Token 总和。平均 Token 速率按成功流式请求的输出 Token 总和除以首字后生成耗时总和。

## 调试模式

调试模式默认关闭。每个请求在开始时读取一次开关状态，因此切换开关只影响之后开始的请求。启用后，`newRequestTrace` 在插件字段转换、路由校验和上游请求之前，复制 CPA RPC 的 `OriginalRequest`、`SourceFormat` 和输入 Headers 至 `original_request`，另将 `Payload`、`Format` 和 Headers 复制至 `executor_request`。前者保留 CPA 协议转换前的真实客户端请求，后者保留 CPA 转换后的执行器输入。宿主未提供原始正文时省略 `original_request`，不伪造回退。随后保存实际发往 Mistral 的方法、URL、请求头和转换后请求体至 `request`，并保存响应状态、响应头和正文。流式按读取顺序拼接响应块，非流式保存完整响应体。普通日志使用 `debug_available`、`original_request_available`、`executor_request_available` 标记可用来源；保存失败不发布这些标记。

保存前会遮蔽 Authorization、API Key、Token、Cookie、Password 和 Secret 类请求头，并将当前上游凭证及输入认证标头值从三个请求快照、响应和错误文本中替换为 `[redacted]`。输入和上游标头使用独立副本，脱敏不改写运行中的请求。其他提示词、模型输出和业务字段会保留，因此调试文件可能包含敏感数据。调试记录没有额外加密，访问控制依赖 CPA 管理 API 和宿主文件权限。

调试数据按最近修改时间清理，最多保留 100 条且总量不超过 256 MiB。超过 256 MiB 的单条记录不会保存。关闭调试开关不会删除已保存记录。控制台可单独清理调试数据，清空请求日志也会删除调试明细。

`preview_debug.go` 为请求编辑预览提供调试记录选择和导入。列表仅使用普通日志元数据和调试文件存在性；导入默认选择 `original_request`，也支持 `executor_request`、`upstream_request`。通过流式 JSON decoder 读完所选快照后停止；未找到且遇到 `response` 时立即返回来源缺失，不读取巨大响应体。旧记录没有的来源返回 HTTP 409，前端按元数据禁用对应按钮。已过期、非 JSON 对象或超过 1 MiB 的请求返回错误，前端验证两份输入后才替换内容。非 Chat 原始请求可原样查看，运行字段预览前需显式选择 CPA 转换后的执行器输入。`web/json.js` 以原数字字面量构造只读 JSON 树和格式化文本，不经 JavaScript Number 重写；对象和数组懒加载子节点，支持单个字段和整体展开、折叠。Node 测试覆盖大整数、指数、转义字符串、重复键及恶意属性名。

CPA v8.0.78 的 Responses 调用实际可能保留原始 `OriginalRequest`，同时将 `SourceFormat` 规范化为 `openai`。`originalDebugFormat` 在该情况下根据原始正文明确的 `input` / `contents` 形态，或 Anthropic 版本头识别来源协议，仅用于快照标识和预览提示，不改写原始字节。

流式上游返回非 2xx 状态时，调试模式会读取错误流并保存响应正文。关闭调试模式时，为避免额外读取开销，错误流会直接关闭。普通日志仍记录上游状态和解析得到的错误摘要。

上游错误支持字符串消息及 `detail` 验证错误数组。数组错误摘要包含字段位置和错误说明，不包含 `input` 中的提示词，完整错误正文仍保存在调试明细中。

## 构建与发布

构建需要 Go 1.26.11 和目标平台 C 编译器。插件使用 `-buildmode=c-shared` 生成 CPA 可加载的动态库。Linux 构建基线为 Ubuntu 22.04 和 glibc 2.35，amd64 使用 `GOAMD64=v1`，arm64 使用 `GOARM64=v8.0`。

核心校验包括 Go 格式检查、前端 JavaScript 语法检查、发布工具单元测试、Go 测试、`go vet`、动态库 C ABI 加载及插件注册版本验证。测试和构建细节维护在 [build.yml](../.github/workflows/build.yml) 和 [scripts](../scripts)。

当前 fork 的发布工作流固定使用 Go 1.26.11，只构建 Ubuntu 的 amd64 / arm64 两个平台包。推送到 `main` 会为两个 Linux 架构构建单平台包；单平台包保留 7 天，合并后的完整产物保留 14 天。推送 `vX.Y.Z` 数字版本 tag 会创建 Release 草稿。每个 ZIP 只包含对应动态库，平台资产名为 `mistral-bridge-comum_<version>_<goos>_<goarch>.zip`，发布集合同时提供 `checksums.txt`。其他平台可在各自原生环境按相同命令自行构建。

手动安装时，将动态库放入 CPA 插件目录对应的平台和架构目录，例如 Linux amd64 使用 `plugins/linux/amd64/mistral-bridge-comum.so`。在 CPA 配置中启用 `mistral-bridge-comum` 后重启 CPA。Docker 部署需要持久化插件目录和 `<auth-dir>` 数据目录。更多面向使用者的安装步骤见 [README](../README.md)。

`native_quota.go` 对接 CPA 标准额度 RPC，托管凭证通过 `refreshKeyQuotas` 与插件页面共享缓存及持久化；独立导入凭证使用自身计费身份。该能力只报告额度，不改写调度冷却。接口与面板兼容性见 [原生额度](native-cpa.md#原生凭证额度)。

`proxy_pool.go` 管理命名代理、凭证绑定与 CPA `proxy_url` 的所有权协调。`selectedNativeKey` 从执行请求读取代理快照，管理目录查询读取原生凭证文件；普通与原生额度请求复用同一解析函数。`proxy.go` 按代理 URL 缓存 transport，明确直连时禁用环境代理。详见 [代理池](proxy-pool.md)。
