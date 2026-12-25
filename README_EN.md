<div align="center">

<img src="web/logo.png" alt="Mistral Bridge" width="96" height="96">

# Mistral Bridge

Connect Mistral to CPA for OpenAI-compatible clients.

[![Build](https://github.com/RzMY/MistralBridge/actions/workflows/build.yml/badge.svg)](https://github.com/RzMY/MistralBridge/actions/workflows/build.yml)
[![Go](https://img.shields.io/badge/Go-1.26-00ADD8?logo=go&logoColor=white)](go.mod)
[![Platforms](https://img.shields.io/badge/Linux%20%7C%20macOS%20%7C%20Windows-64748b)](https://github.com/RzMY/MistralBridge/releases)

[简体中文](README.md) · **English**

[Releases](https://github.com/RzMY/MistralBridge/releases) · [Build artifacts](https://github.com/RzMY/MistralBridge/actions/workflows/build.yml) · [Report an issue](https://github.com/RzMY/MistralBridge/issues)

</div>

Mistral Bridge is a native dynamic-library plugin for CLIProxyAPI (CPA). It adapts Mistral requests, responses, and reasoning fields to OpenAI Chat Completions and provides a web console for credentials, model mappings, and request logs. See the [technical design document (Chinese)](docs/technical-design.md) for implementation and maintenance details.

This fork uses the independent plugin ID `mistral-bridge-comum` and display name `Mistral Bridge COMUMer`, so it can be installed alongside the official `mistral-bridge` plugin with separate data, credential types, and CPA credential references.

## Features

- **Protocol adaptation** converts assistant reasoning fields, Mistral thinking/text content, and streaming deltas, including reasoning in tool-call messages.
- **DeepSeek DSML repair** recovers streaming DSML tool calls for selected upstream DeepSeek models. It is off by default, never rewrites or duplicates native tool_calls, and normalizes finish_reason to tool_calls when tool calls are present and the upstream value is stop or empty.
- **Credential management** adds, edits, and tests multiple keys, refreshes monthly and weekly Vibe / Studio quotas in batches, checks the active channel quota and reports each period’s reset time, enables or disables credentials in batches, switches Vibe / Studio request channels, and configures scheduling priority. When either Vibe or Studio quota is exhausted or unavailable, requests automatically switch to the other pool and switch back after recovery; when both pools are confirmed exhausted, the credential is disabled automatically, and credentials disabled this way are re-enabled automatically only after a fresh quota query confirms that either pool is usable again (the background check is triggered after cached `reset_at` times pass plus a fixed 2-minute delay and does not enable on query failure; manually disabled credentials are not); quota data is refreshed before requests on the cache interval.
- **Quota monitoring** polls enabled credentials in the background based on remaining quota: an active healthy credential every 30 minutes and an idle one every 60 minutes; any period at 90% used or 5 USD remaining or less every 5 minutes while active and 15 minutes while idle; 98% used or 1 USD remaining or less every 2 minutes while active and 5 minutes while idle. A credential without requests for 60 minutes is treated as idle. Failed queries back off at 5, 10, and 30 minutes. The background scan runs every 30 seconds with at most 8 concurrent queries and refills a slot as soon as a query finishes instead of waiting for the next scan. Suspicious Mistral errors (429, 402, or a body mentioning quota, balance, credit, or a usage limit) trigger an asynchronous verification of that same credential, and it is disabled only when the real quota query confirms both pools are exhausted.
- **Model mappings** fetch the upstream catalog and configure client-facing names and reasoning-effort mappings. Changes to mappings and their enabled state update CPA's model list.
- **Historical statistics** persist daily UTC aggregates by model and credential independently of request details. Configure detail retention by count, age, and size, and inspect history completeness across upgrades and downgrades. [Storage and compatibility](docs/history-statistics.md)
- **Request logs** filter by model, result, credential, reasoning effort, and time range, with request counts, tokens, cache hit rate, and generation speed.
- **Request debugging** captures the true original request before CPA protocol translation, the translated executor input before plugin editing, and the complete upstream request and response. Credentials are redacted. The latest 100 exchanges can be compared in the request log, with the original request imported into the editor preview by default.
- **Request editing** maps common OpenAI, Responses, Claude, and Gemini parameters through an independent switch enabled by default. Custom rules set, copy, move, or delete body and header fields. A separate automatic cleanup switch removes remaining unsupported fields and shows discarded paths and value summaries in request logs. Includes ordering, individual toggles, JSON Pointer array wildcards, importing saved redacted debug requests, and an offline preview with lossless JSON formatting and collapsible fields. See the [configuration guide (Chinese)](docs/request-edit.md).
- **Independent proxy** supports HTTP, HTTPS, SOCKS5, and SOCKS5H URLs, including username and password, in the **Proxy settings** tab. Chat, streaming, credential tests, catalog fetches, and quota queries use this proxy when configured. Leaving it empty preserves CPA's HTTP transport and proxy settings.
- **Panel integration** reuses saved same-origin CPA / CPAMP management sessions, switches between English and Simplified Chinese with the panel, and follows CPAMP's light and dark themes. The standalone console uses the panel’s saved language when available, then the browser language.

## Interface Preview

![Credential Management](imgs/keys.png)
![Historical Statistics](imgs/statistics.png)
![Request Logs](imgs/logs.png)

## Installation and setup

CPA must support C ABI v1 and plugin schema version 10. The plugin has been verified with CPA `v8.0.78` and CPAMP.

### Online Installation

Install Mistral Bridge from the CLIProxyAPI repository (official repository) in the CPA plugin marketplace.

### Manual Installation

1. Download the appropriate ZIP from Releases or the artifacts of a successful Actions run. Select the operating system and architecture of **the host or container running CPA**.
2. Extract the library into the matching operating-system and architecture directory under CPA's plugin directory. For Linux amd64, use `plugins/linux/amd64/mistral-bridge-comum.so`.
3. Enable the plugin in CPA's configuration and restart CPA.

```yaml
plugins:
  enabled: true
  dir: plugins
  configs:
    mistral-bridge-comum:
      enabled: true
```

| CPA platform | Supported architectures | Library inside ZIP |
| --- | --- | --- |
| Linux | amd64, arm64 | `mistral-bridge-comum.so` |
| macOS | amd64, arm64 | `mistral-bridge-comum.dylib` |
| Windows | amd64, arm64 | `mistral-bridge-comum.dll` |

Automated releases from this fork provide Ubuntu amd64 / arm64 packages only. Build macOS and Windows packages locally when needed.

Linux release packages use Ubuntu 22.04 as their build baseline and support glibc 2.35 or newer, including the Debian Bookworm CPA image. For Docker, mount the plugin directory into the container at the location configured by `plugins.dir`.

### First use

1. Open **Mistral Bridge** from the CPA / CPAMP sidebar. The standalone console path is `/v0/resource/plugins/mistral-bridge-comum/console`.
2. Go to **Credentials → Add credential** and enter a Mistral key. The default API URL is `https://api.mistral.ai/v1`.
3. Open **Model mappings**, click **Fetch catalog**, then **Add mapping**. Select an upstream model, enter the request model name, and save. New mappings are enabled by default. Use the status switch in the list to disable or enable a mapping later.
4. Wait for confirmation that CPA's model list has synchronized. Configure your client with CPA's API URL and client API key, then select the request model you configured.

A fresh installation starts with empty credentials, catalog, mappings, and logs. Fetching the catalog updates upstream choices. Enabled mappings determine which models clients can use. When opening the console directly, connect with the management key for that panel.

## Calling a model

For example, configure the following mapping.

| Request model | Upstream model |
| --- | --- |
| `mistral-small` | `mistral-small-latest` |

Send a request to CPA's `/v1/chat/completions` with `model` set to `mistral-small`.

```json
{
  "model": "mistral-small",
  "messages": [{"role": "user", "content": "Hello"}],
  "stream": true
}
```

Request model names are used directly in CPA's model list and API calls. CPA selects among native credentials using its configured priority, weights and cooldown policy. Explicitly bound models are published only for that credential.

A reasoning-effort mapping can use `high=medium, low=none`. Leaving it empty forwards the requested effort. Supported values depend on the upstream model.

Each model mapping has an **Prune excess images** switch, off by default. Enabling it sets a default limit of 20 images per request. Batch pruning drops the oldest images in groups of 10 by default. Requests with 21 through 30 images omit the same first 10, so appending images can reuse the prompt prefix. At 31 images, the first 20 are omitted. The sliding window strategy drops just enough to meet the limit. The mappings table shows the settings, and previews and request logs list pruned image positions.

Open **Request editing** to configure input transformations. For example, `seed` maps to `random_seed` and `max_completion_tokens` maps to `max_tokens`, preserving an existing non-null native value. Custom rules run after builtin mappings, before model and reasoning mappings, credentials, and request channels. Both completion paths use the same rules; saved changes apply without restarting. Incoming headers are rule sources and are only forwarded when explicitly set or copied by a rule.

## Quotas, logs, and data

CPA native credential quota is available through the standard plugin quota provider: plan, Vibe/Studio monthly and weekly pools, balances, reset times and shared five-minute caching. Panel support varies; see [native quota and compatibility](docs/native-cpa.md).

| Item | Behavior |
| --- | --- |
| Debug details | Off by default. When enabled, full upstream requests and responses are stored and may contain prompts and model output. Authentication headers and the configured key are redacted. Up to 100 records and 256 MiB are retained. A record exceeding the storage limit is skipped. Disabling debug mode does not clear existing records. |
| Request channel | Choose Vibe, Studio / API, or the key's creation source. Vibe adds `metadata.call_source="vibe_code"`; Studio removes this field while preserving other metadata. Changes apply to new requests without restarting. Creation source and request channel are displayed separately. |
| Monthly and weekly quota | Displays Vibe and Studio / API monthly quotas plus the weekly (and other periodic) quotas returned by Mistral `windows`, including remaining allowance, usage percentage, reset time, pay-as-you-go status, and refresh status. The current request channel is highlighted. Keys in the same organization share the corresponding budget. |
| Unavailable quota | Displays the upstream status or error. A previous result retains its timestamp. Custom API URLs display quota lookup as unavailable. |
| Request details | Time, request model, upstream model, reasoning effort, result, masked credential, first-token time, total duration, and token usage. |
| Statistics | The default history page shows all history, with local-time hourly totals for a single day, with yesterday and custom ranges; the log page shows matching retained details. Missing fields display `—`; unavailable or uncertain history is explicitly marked. |
| Log retention | Defaults to at most 10,000 entries, 30 days, and 32 MiB, enforced together. Configure these in the log page’s second toolbar row. Clearing details and resetting statistics are separate operations. |
| Cache hit rate | Cached tokens divided by input tokens across requests that reported cache usage. |
| Average token speed | Output tokens from successful streaming requests divided by their combined generation time after the first token. Non-streaming requests display `—` for first-token time. |

Studio uses the upstream default billing route; Mistral determines the actual charged pool. Remote checks showed that a Studio-created key can charge Vibe with the Vibe marker, while a Vibe-created key still charged Vibe after removing it. The console displays a note for that configuration and distinguishes the selected channel from a confirmed billing result.

State is stored at `<auth-dir>/plugin-data/mistral-bridge-comum/state.json`, with request metadata in `requests.jsonl`, debug details in `debug-logs/`, and the historical ledger and retention settings in `telemetry/`. When CPA's `auth-dir` is unavailable, the fallback is `$HOME/.cli-proxy-api/plugin-data/mistral-bridge-comum`. Set `MISTRAL_BRIDGE_DATA_DIR` to use a different directory.

`state.json` contains upstream keys. The console displays masked values. Persist the plugin and data directories when using containers. To repeat first-time setup, stop CPA, back up and move this plugin's data directory, then start CPA again.

The proxy URL is stored in the same `state.json` as `proxy_url` and applies to new requests after saving. Click **Use CPA settings**, or clear the URL and save, to restore CPA's HTTP callbacks. Independent proxy mode retains the plugin's request logs and debug details, while upstream requests bypass CPA's `host.http` callbacks.

Each key is automatically registered as a native CPA credential. CPA owns credential selection, weights, priority, retries and upstream cooldown; the plugin uses only the selected auth. Same-name models can participate alongside other providers. See [native integration](docs/native-cpa.md).

The plugin embeds TPM/RPS limits for 23 models from the downloaded account snapshot. Admission limits and upstream 429 responses feed CPA native cooldown and failover for both normal and streaming requests. See [rate limits and testing](docs/rate-limits.md).

## Source layout

```text
cmd/mistral-bridge/    Shared-library entry point, C ABI exports and host adapter
internal/bridge/       Plugin logic and Go tests alongside their implementation
internal/bridge/data/  Embedded model limits and request field definitions
web/                  Console frontend, logo and Go embed entry point
docs/                 Technical design and feature documentation
scripts/              Release tooling, integration checks and resource generators
imgs/                 README screenshots
```

`build/`, `dist/` and `archives/` hold local artifacts and are ignored by Git. Build the shared library from `./cmd/mistral-bridge`; run tests and static checks from the repository root.

## Build from source

Use Go 1.26.11 and a C compiler for the target platform. On Linux amd64, run the following command.

```sh
CGO_ENABLED=1 GOAMD64=v1 CGO_CFLAGS="-O2 -g -march=x86-64" \
  go build -trimpath -buildvcs=false -buildmode=c-shared \
  -ldflags="-s -w -X github.com/RzMY/MistralBridge/internal/bridge.pluginVersion=0.5.18" \
  -o build/mistral-bridge-comum.so ./cmd/mistral-bridge
```

This fork’s release workflow builds only Ubuntu amd64 / arm64 packages. Other platforms can be built natively with the same commands. CPU baselines are amd64 v1 and ARMv8.0. The workflow contains the test and packaging commands. [Build workflow](.github/workflows/build.yml)

```sh
go test -race -count=1 ./...
go vet ./...
node --check web/app.js
python3 -m unittest discover -s scripts -p 'test_*.py' -v
```

## Automated builds and releases

A push to `main` runs checks, tests, Ubuntu amd64 / arm64 builds, and dynamic-library loading checks. The resulting `mistral-bridge-comum-dev-<commit>` Actions artifact is retained for 14 days.

Pushing a numeric version tag such as `v0.5.18` runs the same pipeline and creates a **Release draft** with generated notes after all checks pass. The tag sets the embedded plugin version. The draft includes two Ubuntu ZIPs and SHA-256 `checksums.txt`. Asset names follow `mistral-bridge-comum_<version>_<goos>_<goarch>.zip`, with the corresponding dynamic library at the ZIP root.

```sh
git tag v0.5.18
git push origin v0.5.18
```

Replace the example version with the version you intend to release. Reruns update existing drafts and attachments, while published releases are protected. Review and publish the draft when ready. The store discovers versions through GitHub's latest-release API. The workflow uses the repository's automatic `GITHUB_TOKEN`. [Plugin store requirements](https://github.com/router-for-me/CLIProxyAPI-Plugins-Store#release-requirements)

## Acknowledgements

Thanks to CPA for the plugin runtime, magpie for the Mistral protocol reference, and ClinePassBridge for management UI and documentation organization references. [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) · [magpie](https://github.com/yetone/magpie) · [ClinePassBridge](https://github.com/xiao-qiu-qiu/ClinePassBridge)

The project icon adds a bridge element to Mistral's pixel mark to identify this community plugin. The Mistral name and original mark belong to Mistral. [Brand assets](https://mistral.ai/brand/)

Per-credential proxy pools are available under **Proxy settings**. Bind a named proxy or direct connection in the credential editor. Credential overrides take precedence over the plugin default, then CPA global policy. Pool bindings synchronize to native CPA credentials; manual CPA proxy edits relinquish pool ownership and survive unrelated edits and restarts. See [proxy pools](docs/proxy-pool.md).
