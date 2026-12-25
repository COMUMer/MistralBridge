(() => {
  const { t, setText, systemMessage } = BridgeI18n;
  const $ = id => document.getElementById(id);
  const pluginID = "mistral-bridge-comum";
  const apiRoot = "/v0/management/plugins/" + pluginID;
  const sessionKeyName = "mistral-bridge-comum-management-key";
  const panelStorageKey = "cli-proxy-auth";
  const storagePrefixes = ["enc::v1::", "enc::v2::"];
  const storageSalt = "cli-proxy-api-webui::secure-storage";
  let sessionKeySuppressed = false;
  let managementKey = readSessionKey() || readPanelKey();
  let snapshot = { keys: [], catalog: [], models: [], debug_mode: false, proxy_url: "" };
  let range = "all";
  let page = 1;
  let totalPages = 1;
  let lastLogs, lastUsage, lastDebugRecords;
  let logsController;
  let usageController;
  let retentionSettings;
  let retentionEditing = false;
  let retentionSaving = false;
  let retentionLoadRevision = 0;
  let toastTimer;
  let searchTimer;
  let publishing = false;
  let debugExchange;
  let debugPane = "original_request";
  let requestEditBusy = false;
  let dsmlRepairDirty = false;
  let previewResultText = "";
  let previewResultMode = "tree";
  let previewInputRevision = 0;
  let previewRun = 0;
  let previewImportRun = 0;
  let previewSourceFormat = "";
  let previewDebugPage = 1;
  let previewDebugPages = 1;
  let previewDebugController;
  let previewDebugTimer;
  const jsonViews = new Map();
  const debugRequestNames = { original_request: "原始请求", executor_request: "执行器输入", upstream_request: "上游请求" };
  const previewInputs = {
    body: { input: "previewRequestBody", structured: "previewBodyStructured", tree: "previewBodyTree" },
    headers: { input: "previewRequestHeaders", structured: "previewHeadersStructured", tree: "previewHeadersTree" }
  };
  const ruleActions = { set: "设置值", copy: "复制字段", move: "移动字段", delete: "删除字段" };
  const selectedModels = new Set();
  const defaultImagePruning = { enabled: false, limit: 20, strategy: "batch", batch_size: 10 };
  const refreshingKeys = new Set();
  const switchingKeys = new Set();
  let refreshingAll = false;
      function readSessionKey() {
        if (sessionKeySuppressed) return "";
        try { return sessionStorage.getItem(sessionKeyName) || ""; }
        catch { return ""; }
      }

      function decodePanelStorage(value) {
        const prefix = storagePrefixes.find(candidate => value.startsWith(candidate));
        if (!prefix) return value;
        try {
          const binary = atob(value.slice(prefix.length));
          const bytes = Uint8Array.from(binary, character => character.charCodeAt(0));
          const keyMaterial = prefix === "enc::v1::"
            ? `${storageSalt}|${window.location.host}|${navigator.userAgent}`
            : `${storageSalt}|v2|${window.location.host}`;
          const salt = new TextEncoder().encode(keyMaterial);
          for (let index = 0; index < bytes.length; index += 1) bytes[index] ^= salt[index % salt.length];
          return new TextDecoder().decode(bytes);
        } catch { return ""; }
      }

      function readPanelKey() {
        try {
          if (window.self === window.top) return "";
          const stored = localStorage.getItem(panelStorageKey);
          if (!stored) return "";
          const parsed = JSON.parse(decodePanelStorage(stored));
          const state = parsed?.state || parsed || {};
          return typeof state.managementKey === "string" ? state.managementKey : "";
        } catch { return ""; }
      }

      function storeSessionKey(value) {
        try {
          sessionStorage.setItem(sessionKeyName, value);
          sessionKeySuppressed = false;
          return true;
        } catch { return false; }
      }

      function clearSessionKey() {
        sessionKeySuppressed = true;
        try { sessionStorage.removeItem(sessionKeyName); }
        catch {}
      }


  function escapeHTML(value) {
    return String(value ?? "").replace(/[&<>"']/g, character => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[character]);
  }
  const number = value => Number(value || 0).toLocaleString(BridgeI18n.locale);
  const duration = value => value == null ? "—" : `${(Number(value) / 1000).toFixed(2)} s`;
  const dateText = value => value ? new Date(value).toLocaleString(BridgeI18n.locale, { hourCycle: "h23" }) : "—";
  const quotaDateText = value => {
    if (!value) return "—";
    const date = new Date(value);
    if (Number.isNaN(date.getTime())) return "—";
    const options = { month: "2-digit", day: "2-digit" };
    if (Math.abs(date.getTime() - Date.now()) < 24 * 60 * 60 * 1000) Object.assign(options, { hour: "2-digit", minute: "2-digit", hourCycle: "h23" });
    return date.toLocaleString(BridgeI18n.locale, options);
  };
  function setError(element, message) {
    setText(element, () => systemMessage(message));
  }
  function notify(message, error = false) {
    if (error) setError($("toast"), message);
    else setText($("toast"), message);
    $("toast").className = `toast${error ? " error-text" : ""}`;
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => $("toast").classList.add("hidden"), error ? 6000 : 2800);
  }
  function showError(error) {
    if (error.name === "AbortError") return;
    setError($("pageError"), error.message);
    $("pageError").classList.remove("hidden");
  }
  async function request(path, options = {}, raw = false) {
    const headers = new Headers(options.headers);
    headers.set("Authorization", `Bearer ${managementKey}`);
    if (options.body) headers.set("Content-Type", "application/json");
    const response = await fetch(path, { ...options, headers });
    const responseText = await response.text();
    let data;
    try { data = JSON.parse(responseText); } catch { data = {}; }
    if (response.status === 401 || response.status === 403) {
      clearSessionKey(); managementKey = ""; showAuth();
    }
    if (!response.ok) { const error = new Error(data.error || data.message || `请求失败（HTTP ${response.status}）`); error.status = response.status; throw error; }
    return raw ? responseText : data;
  }
  const api = (path, options, raw) => request(`${apiRoot}${path}`, options, raw);
  const jsonOptions = (method, body) => ({ method, body: JSON.stringify(body) });
  async function busy(button, action) {
    if (button.disabled) return;
    button.disabled = true; button.setAttribute("aria-busy", "true");
    try { await action(); }
    catch (error) { if (error.name !== "AbortError") notify(error.message, true); }
    finally { button.disabled = false; button.removeAttribute("aria-busy"); }
  }
  function showAuth() {
    $("authGate").classList.remove("hidden"); $("app").classList.add("hidden");
  }
  async function connect() {
    try {
      await loadState();
      $("authGate").classList.add("hidden"); $("app").classList.remove("hidden");
    } catch (error) { setError($("authError"), error.message); showAuth(); return; }
    showView("usage");
  }
  async function loadState(sync = true) {
    applyState(await api(sync ? "/state" : "/state?sync=0"));
  }
  function applyState(data) {
    snapshot = data;
    snapshot.keys ||= []; snapshot.models ||= []; snapshot.catalog ||= [];
    snapshot.debug_mode = Boolean(snapshot.debug_mode);
    snapshot.proxy_url ||= "";
    snapshot.proxies ||= [];
    snapshot.request_edit ||= { builtin_enabled: true, auto_drop_incompatible: true, rules: [] };
    snapshot.request_edit.auto_drop_incompatible ??= true;
    snapshot.request_edit.rules ||= [];
    snapshot.dsml_repair ||= { enabled: false, models: [] };
    snapshot.dsml_repair.models ||= [];
    renderRequestEdit();
    renderDSMLRepair();
    renderProxy();
    $("debugModeToggle").setAttribute("aria-checked", String(snapshot.debug_mode));
    renderKeys(); renderModels();
    $("catalogOptions").innerHTML = snapshot.catalog.map(model => `<option value="${escapeHTML(model)}"></option>`).join("");
    renderMappingKeys();
    $("publishNotice").classList.toggle("hidden", snapshot.models_revision === snapshot.published_revision);
  }
  function renderMappingKeys() {
    const keyValue = $("mappingKey").value;
    $("mappingKey").innerHTML = `<option value="">${t("由 CPA 自动调度")}</option>` + snapshot.keys.map(key => `<option value="${escapeHTML(key.id)}">${escapeHTML(key.label)} · ${escapeHTML(key.masked)}</option>`).join("");
    $("mappingKey").value = keyValue;
  }
  function showView(name) {
    document.querySelectorAll("[data-page]").forEach(element => { element.hidden = element.dataset.page !== name; });
    document.querySelectorAll("[data-view]").forEach(element => {
      const selected = element.dataset.view === name;
      element.setAttribute("aria-selected", String(selected)); element.tabIndex = selected ? 0 : -1;
    });
    if (name === "requests") { loadLogs().catch(showError); loadRetention().catch(showError); }
    if (name === "keys") refreshQuotas(false);
    if (name === "usage") loadUsage().catch(showError);
  }
  function proxyAddress(value) {
 try { const url = new URL(value); if (url.username || url.password) { url.username="***";url.password=""; } return url.href.replace(/\/$/, ""); } catch { return value; }
 }
  function renderProxy() {
    $("proxyPoolList").innerHTML = (snapshot.proxies || []).length ? snapshot.proxies.map(proxy => {
      const used = snapshot.keys.filter(key => key.proxy_mode === "pool" && key.proxy_id === proxy.id).length;
      return `<div class="proxy-pool-row"><div><strong>${escapeHTML(proxy.name)}</strong><div class="sub mono">${escapeHTML(proxyAddress(proxy.url))}</div><div class="sub">${t("{0} 个凭证正在使用", used)}</div></div><div class="actions"><button class="btn small" type="button" data-edit-proxy="${escapeHTML(proxy.id)}">${t("编辑")}</button><button class="btn small btn-danger" type="button" data-delete-proxy="${escapeHTML(proxy.id)}">${t("删除")}</button></div></div>`;
    }).join("") : `<div class="empty">${t("尚未添加代理。添加后可在凭证中选择。")}</div>`;
    // Background quota refreshes must not overwrite an unsaved proxy edit.
    if (!$("proxyForm").contains(document.activeElement) && $("proxyUrl").dataset.dirty !== "true") {
      $("proxyUrl").value = snapshot.proxy_url;
    }
    $("proxyStatus").textContent = snapshot.proxy_url === "direct" ? t("默认直连") : snapshot.proxy_url ? t("默认代理已配置") : t("沿用 CPA 全局配置");
    $("proxyStatus").classList.toggle("success", Boolean(snapshot.proxy_url));
  }
  async function saveProxy(proxyUrl) {
    const controls = [...$("proxyForm").querySelectorAll("button, input")];
    controls.forEach(control => { control.disabled = true; });
    $("proxyForm").setAttribute("aria-busy", "true");
    $("proxyError").textContent = "";
    try {
      const result = await api("/proxy", jsonOptions("PATCH", { proxy_url: proxyUrl }));
      applyState(result);
      $("proxyUrl").value = snapshot.proxy_url;
      delete $("proxyUrl").dataset.dirty;
      notify(() => snapshot.proxy_url ? t("默认代理已保存，将应用于未配置独立代理的凭证") : t("已恢复沿用 CPA 的代理配置"));
    } catch (error) { setError($("proxyError"), error.message); }
    finally {
      controls.forEach(control => { control.disabled = false; });
      $("proxyForm").removeAttribute("aria-busy");
    }
  }
  function renderRequestEdit() {
    const config = snapshot.request_edit;
    const toggle = $("builtinMappingsToggle");
    toggle.setAttribute("aria-checked", String(config.builtin_enabled));
    toggle.querySelector("span:last-child").textContent = config.builtin_enabled ? t("已启用") : t("已关闭");
    const dropToggle = $("autoDropToggle");
    dropToggle.setAttribute("aria-checked", String(config.auto_drop_incompatible));
    dropToggle.querySelector("span:last-child").textContent = config.auto_drop_incompatible ? t("已启用") : t("已关闭");
    $("requestRuleCount").textContent = t("{0} 条规则 · {1} 条启用", config.rules.length, config.rules.filter(rule => rule.enabled).length);
    const fieldText = (scope, path) => `<div class="sub">${scope === "header" ? t("标头") : t("请求体")}</div><span class="mono">${escapeHTML(path)}</span>`;
    $("requestRuleRows").innerHTML = config.rules.length ? config.rules.map((rule, index) => {
      const source = rule.action === "set" ? `<span class="mono">${escapeHTML((rule.value_json || "").slice(0, 120))}</span>` : rule.action === "delete" ? "—" : fieldText(rule.source, rule.from);
      return `<tr><td><div class="rule-order"><span>${index + 1}</span><button class="btn small" type="button" data-rule-up="${escapeHTML(rule.id)}" aria-label="${escapeHTML(t("上移规则 {0}", rule.name))}" ${index === 0 ? "disabled" : ""}>↑</button><button class="btn small" type="button" data-rule-down="${escapeHTML(rule.id)}" aria-label="${escapeHTML(t("下移规则 {0}", rule.name))}" ${index === config.rules.length - 1 ? "disabled" : ""}>↓</button></div></td>
        <td class="rule-field"><strong>${escapeHTML(rule.name)}</strong><div class="sub">${t(ruleActions[rule.action])}${rule.action !== "delete" && !rule.overwrite ? t(" · 保留已有目标") : ""}</div></td><td class="rule-field">${source}</td><td class="rule-field">${fieldText(rule.target, rule.path)}</td>
        <td><button class="switch" type="button" role="switch" aria-checked="${rule.enabled}" data-rule-toggle="${escapeHTML(rule.id)}" aria-label="${escapeHTML(t("启用规则 {0}", rule.name))}"><span class="switch-track"></span><span>${rule.enabled ? t("已启用") : t("未启用")}</span></button></td>
        <td><div class="actions"><button class="btn small" type="button" data-rule-edit="${escapeHTML(rule.id)}">${t("编辑")}</button><button class="btn small btn-danger" type="button" data-rule-delete="${escapeHTML(rule.id)}">${t("删除")}</button></div></td></tr>`;
    }).join("") : `<tr><td colspan="6" class="empty"><strong>${t("还没有自定义规则")}</strong>${t("添加规则，设置、复制、移动或删除请求字段")}</td></tr>`;
    if (requestEditBusy) $("page-request-edit").querySelectorAll("button").forEach(button => { button.disabled = true; });
  }
  function renderDSMLRepair() {
    const config = snapshot.dsml_repair || { enabled: false, models: [] };
    const toggle = $("dsmlRepairToggle");
    if (!dsmlRepairDirty) {
      toggle.setAttribute("aria-checked", String(Boolean(config.enabled)));
      if (document.activeElement !== $("dsmlRepairModels")) {
        $("dsmlRepairModels").value = (config.models || []).join("\n");
      }
    }
    toggle.querySelector("span:last-child").textContent = toggle.getAttribute("aria-checked") === "true" ? t("已启用") : t("已关闭");
  }
  async function saveDSMLRepair() {
    $("dsmlRepairError").textContent = "";
    const models = $("dsmlRepairModels").value.split(/[\n,]+/).map(value => value.trim()).filter(Boolean);
    const enabled = $("dsmlRepairToggle").getAttribute("aria-checked") === "true";
    try {
      snapshot.dsml_repair = await api("/dsml-repair", jsonOptions("PATCH", { enabled, models }));
      dsmlRepairDirty = false;
      renderDSMLRepair();
      notify("DSML 修复设置已保存，新请求立即生效");
    } catch (error) { setError($("dsmlRepairError"), error.message); }
  }
  async function saveRequestEdit(change) {
    if (requestEditBusy) throw new Error("正在保存请求编辑配置，请稍后再试");
    requestEditBusy = true;
    const controls = [...document.querySelectorAll("#page-request-edit button, #requestRuleForm button, #requestRuleForm input, #requestRuleForm select, #requestRuleForm textarea")];
    controls.forEach(control => { control.disabled = true; });
    try {
      snapshot.request_edit = await api("/request-edit", jsonOptions("PATCH", change));
      invalidatePreviewResult();
      notify("请求编辑配置已保存，新请求立即生效");
    } finally {
      requestEditBusy = false;
      controls.forEach(control => { control.disabled = false; });
      renderRequestEdit(); updateRequestRuleFields();
    }
  }
  function updateRequestRuleFields() {
    const action = $("requestRuleAction").value;
    const source = action === "copy" || action === "move";
    $("requestRuleSourceFields").classList.toggle("hidden", !source);
    $("requestRuleFrom").required = source;
    $("requestRuleValueField").classList.toggle("hidden", action !== "set");
    $("requestRuleValue").required = action === "set";
    $("requestRuleOverwriteField").classList.toggle("hidden", action === "delete");
    $("requestRuleFromHint").textContent = $("requestRuleSource").value === "header" ? t("输入标头名称，例如 X-Client-Tag；大小写不敏感。") : t("JSON Pointer，例如 /metadata/project；支持 *。");
    $("requestRulePathHint").textContent = $("requestRuleTarget").value === "header" ? t("上游标头名称，例如 X-Request-Tag；大小写不敏感。") : t("JSON Pointer，例如 /temperature 或 /messages/*/content；复制或移动时，来源和目标的 * 数量须相同。");
    $("requestRuleValueHint").textContent = $("requestRuleTarget").value === "header" ? t("标头值填写 JSON 字符串或字符串数组，例如 \"example\" 或 [\"a\", \"b\"]。") : t("支持任意 JSON 值，例如 0.3、true、\"example\"、null 或 {\"key\":\"value\"}。");
  }
  function openRequestRule(rule = null) {
    $("requestRuleForm").reset();
    $("requestRuleId").value = rule?.id || "";
    $("requestRuleName").value = rule?.name || "";
    $("requestRuleAction").value = rule?.action || "set";
    $("requestRuleTarget").value = rule?.target || "body";
    $("requestRuleSource").value = rule?.source || "body";
    $("requestRuleFrom").value = rule?.from || "";
    $("requestRulePath").value = rule?.path || "";
    $("requestRuleValue").value = rule?.action === "set" ? rule.value_json : "";
    $("requestRuleOverwrite").checked = rule ? rule.overwrite : true;
    $("requestRuleEnabled").checked = rule ? rule.enabled : true;
    setText($("requestRuleDialogTitle"), rule ? "编辑请求规则" : "添加请求规则");
    $("requestRuleError").textContent = "";
    updateRequestRuleFields(); $("requestRuleDialog").showModal();
  }
  async function changeRequestRule(id, action) {
    const rules = [...snapshot.request_edit.rules];
    const index = rules.findIndex(rule => rule.id === id);
    if (index < 0) return;
    if (action === "toggle") rules[index] = { ...rules[index], enabled: !rules[index].enabled };
    if (action === "delete") rules.splice(index, 1);
    if (action === "up" && index > 0) [rules[index - 1], rules[index]] = [rules[index], rules[index - 1]];
    if (action === "down" && index < rules.length - 1) [rules[index + 1], rules[index]] = [rules[index], rules[index + 1]];
    await saveRequestEdit({ rules });
  }
  function invalidatePreviewResult() {
    previewRun++;
    previewResultText = "";
    jsonViews.delete("result");
    $("requestPreviewResult").classList.add("hidden");
    $("requestPreviewOutput").replaceChildren();
    $("requestPreviewText").textContent = "";
  }
  function previewInputChanged() {
    previewInputRevision++;
    invalidatePreviewResult();
    $("requestPreviewError").textContent = "";
    if ($("previewDebugSource").dataset.recordId) {
      setText($("previewDebugSource"), "已修改导入的请求，预览使用当前输入。");
      delete $("previewDebugSource").dataset.recordId;
    }
  }
  function setPreviewInputMode(name, mode) {
    const fields = previewInputs[name];
    if (mode === "tree") jsonViews.set(name, BridgeJSON.mount($(fields.tree), $(fields.input).value));
    $(fields.input).classList.toggle("hidden", mode === "tree");
    $(fields.structured).classList.toggle("hidden", mode !== "tree");
    document.querySelectorAll(`[data-json-input="${name}"]`).forEach(button => button.setAttribute("aria-pressed", String(button.dataset.jsonMode === mode)));
  }
  function setPreviewResultMode(mode) {
    previewResultMode = mode;
    $("requestPreviewOutput").classList.toggle("hidden", mode !== "tree");
    $("requestPreviewText").classList.toggle("hidden", mode !== "text");
    document.querySelectorAll("[data-json-output-mode]").forEach(button => button.setAttribute("aria-pressed", String(button.dataset.jsonOutputMode === mode)));
    $("requestPreviewResult").querySelectorAll("[data-json-expand], [data-json-collapse]").forEach(button => { button.disabled = mode !== "tree"; });
  }
  async function copyTextToClipboard(text) {
    if (navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text);
    } else {
      const input = document.createElement("textarea");
      input.value = text; input.style.position = "fixed"; input.style.opacity = "0";
      document.body.append(input); input.select(); document.execCommand("copy"); input.remove();
    }
  }
  async function loadPreviewDebugRecords() {
    previewDebugController?.abort();
    const controller = new AbortController(); previewDebugController = controller;
    const query = new URLSearchParams({ page: String(previewDebugPage), page_size: "10", search: $("previewDebugSearch").value.trim() });
    $("previewDebugError").textContent = "";
    $("previewDebugRows").setAttribute("aria-busy", "true");
    try {
      const data = await api(`/request-edit/debug-records?${query}`, { signal: controller.signal });
      if (controller.signal.aborted) return;
      lastDebugRecords = data;
      previewDebugPage = data.page; previewDebugPages = data.pages;
      renderDebugRecords(data);
    } catch (error) {
      if (error.name !== "AbortError") setError($("previewDebugError"), error.message);
    } finally {
      if (previewDebugController === controller) $("previewDebugRows").removeAttribute("aria-busy");
    }
  }
  function renderDebugRecords(data) {
    $("previewDebugCount").textContent = t("{0} 条调试记录", number(data.total));
    $("previewDebugPage").textContent = t("第 {0} 页，共 {1} 页", data.page, data.pages);
    $("previewDebugPrev").disabled = data.page <= 1; $("previewDebugNext").disabled = data.page >= data.pages;
    const kind = $("previewDebugKind").value;
    $("previewDebugRows").innerHTML = data.records.length ? data.records.map(record => {
      const available = kind === "original_request" ? record.original_available : kind === "executor_request" ? record.executor_available : true;
      return `<tr>
      <td>${escapeHTML(dateText(record.created_at))}<div class="sub mono">${escapeHTML(record.id)}</div></td><td class="rule-field">${escapeHTML(record.model)}<div class="sub mono">${escapeHTML(record.upstream_model || "—")}</div></td>
      <td>${escapeHTML(record.key_label || "—")}<div class="sub">${record.stream ? t("流式") : t("普通")}</div></td><td><span class="badge ${record.status === "error" ? "error" : "success"}">${record.status === "error" ? t("失败") : t("成功")}${record.http_status ? ` · ${Number(record.http_status)}` : ""}</span><div class="sub">${record.original_available ? t("已保存原始请求") : t("未保存原始请求")}</div></td>
      <td><button class="btn small" type="button" data-preview-import="${escapeHTML(record.id)}" data-preview-kind="${kind}" aria-label="${escapeHTML(t("导入调试请求 {0}", record.id))}" ${available ? "" : `disabled title="${t("此记录未保存所选来源，请切换导入内容")}"`}>${available ? t("导入") : t("来源不可用")}</button></td></tr>`;
    }).join("") : `<tr><td colspan="5" class="empty"><strong>${t("没有可导入的调试记录")}</strong>${t("调整搜索条件，或开启调试模式后发送请求，再刷新记录。")}</td></tr>`;
  }
  async function importPreviewDebugRecord(id, kind = "original_request") {
    const run = ++previewImportRun;
    const revision = previewInputRevision;
    const data = await api(`/request-edit/debug-record?id=${encodeURIComponent(id)}&kind=${encodeURIComponent(kind)}`);
    if (run !== previewImportRun) return;
    if (revision !== previewInputRevision) throw new Error("加载期间输入已修改，请重新导入以使用此记录");
    // Validate/format both values before changing either input. An expired,
    // malformed or oversized record must not erase a user's current work.
    const body = BridgeJSON.format(data.body_json);
    const headers = BridgeJSON.format(JSON.stringify(data.headers || {}));
    const source = data.source;
    $("previewRequestBody").value = body; $("previewRequestHeaders").value = headers;
    previewInputChanged();
    previewSourceFormat = data.format || "";
    for (const name of Object.keys(previewInputs)) setPreviewInputMode(name, "edit");
    setText($("previewDebugSource"), () => t("已导入 {0} · {1} · {2}（脱敏{3}{4}）", dateText(source.created_at), source.model || t("调试请求"), source.id, t(debugRequestNames[data.kind]), data.format ? ` · ${data.format}` : ""));
    $("previewDebugSource").dataset.recordId = source.id;
    $("importExecutorForPreview").dataset.recordId = source.id;
    $("importExecutorForPreview").classList.toggle("hidden", data.kind !== "original_request" || !data.format || data.format === "openai" || !source.executor_available);
    $("previewDebugDialog").close();
    $("debugDialog").close();
    $("requestPreviewPanel").open = true;
    showView("request-edit");
    notify(() => t("{0}已导入预览，可继续查看或编辑", t(debugRequestNames[data.kind])));
  }
  function logQuery() {
    const query = new URLSearchParams({ page: String(page), page_size: $("pageSize").value });
    for (const [id, name] of [["logSearch", "search"], ["logStatus", "status"], ["logModel", "model"], ["logKey", "key_id"], ["logThinking", "thinking"]]) {
      if ($(id).value.trim()) query.set(name, $(id).value.trim());
    }
    const now = new Date();
    if (range === "today") { const start = new Date(now); start.setHours(0, 0, 0, 0); query.set("from", start.toISOString()); }
    if (["24h", "7d", "30d"].includes(range)) {
      const days = { "24h": 1, "7d": 7, "30d": 30 }[range];
      query.set("from", new Date(now.getTime() - days * 86400000).toISOString());
    }
    if (range === "custom") {
      if (!$("rangeFrom").value || !$("rangeTo").value) throw new Error("请选择完整的起止时间");
      const from = new Date($("rangeFrom").value), to = new Date($("rangeTo").value);
      if (from > to) throw new Error("结束时间不能早于起始时间");
      query.set("from", from.toISOString()); query.set("to", new Date(to.getTime() + 60000).toISOString());
    }
    return query;
  }
  function setOptions(id, items, placeholder) {
    const value = $(id).value;
    $(id).innerHTML = `<option value="">${placeholder}</option>` + items.map(([key, label]) => `<option value="${escapeHTML(key)}">${escapeHTML(label)}</option>`).join("");
    if (items.some(([key]) => key === value)) $(id).value = value;
  }
  function droppedFieldsHTML(log) {
    if (!log.dropped_count) return "";
    const fields = Array.isArray(log.dropped_fields) ? log.dropped_fields : [];
    const items = fields.map(field => `<div class="dropped-field"><code>${escapeHTML(field.path)}</code><div class="sub">${escapeHTML(systemMessage(field.reason || "Mistral schema 不支持此字段"))}${field.truncated ? t(" · 内容已截断") : ""}</div><pre>${escapeHTML(field.value)}</pre></div>`).join("");
    const remaining = log.dropped_count > fields.length ? `<div class="sub">${t("另有 {0} 项未展示，明细已达到保留上限。", number(log.dropped_count - fields.length))}</div>` : "";
    return `<details class="log-dropped"><summary>${t("自动丢弃 {0} 项", number(log.dropped_count))}</summary>${items}${remaining}</details>`;
  }
  function imagePruningLogHTML(report) {
    if (!report) return "";
    const paths = report.paths.map(path => `<div><code>${escapeHTML(path)}</code></div>`).join("");
    const remaining = report.dropped - report.paths.length;
    return `<details class="log-dropped"><summary>${t("图片 {0} 张，保留 {1} 张", number(report.total), number(report.kept))}</summary><div class="sub">${t("已省略最早的 {0} 张", number(report.dropped))}</div>${paths}${remaining > 0 ? `<div class="sub">${t("另有 {0} 个位置未展示", number(remaining))}</div>` : ""}</details>`;
  }
  async function loadLogs() {
    const query = logQuery();
    logsController?.abort();
    const controller = new AbortController(); logsController = controller;
    const data = await api(`/logs?${query}`, { signal: controller.signal });
    if (controller.signal.aborted) return;
    lastLogs = data;
    $("pageError").classList.toggle("hidden", !data.storage_error);
    if (data.storage_error) setError($("pageError"), data.storage_error);
    page = data.page; totalPages = data.pages;
    renderLogs(data);
  }
  function renderLogs(data) {
    $("logCount").textContent = t("{0} 条", number(data.total));
    $("logRetention").textContent = t("已保留 {0} 条 · 最多 {1} 条{2}", number(data.retained), number(data.retention_limit), data.retained_from ? t(" · {0} 至 {1}", dateText(data.retained_from), dateText(data.retained_to)) : "");
    $("pageInfo").textContent = t("第 {0} 页，共 {1} 页", data.page, data.pages);
    $("prevPage").disabled = data.page <= 1; $("nextPage").disabled = data.page >= data.pages;
    const keys = new Map(Object.entries(data.keys || {}));
    snapshot.keys.forEach(key => keys.set(key.id, key.label));
    setOptions("logKey", [...keys], t("全部凭证"));
    setOptions("logModel", Object.keys(data.models || {}).sort().map(model => [model, model]), t("全部模型"));
    $("logRows").innerHTML = data.logs.length ? data.logs.map(log => `<tr>
      <td class="nowrap">${escapeHTML(new Date(log.created_at).toLocaleDateString(BridgeI18n.locale))}<div class="sub">${escapeHTML(new Date(log.created_at).toLocaleTimeString(BridgeI18n.locale, { hourCycle: "h23" }))}${log.stream ? t(" · 流式") : ""}</div></td>
      <td class="mono model-cell">${escapeHTML(log.model)}</td><td class="mono model-cell">${escapeHTML(log.upstream_model || "—")}</td>
      <td><span class="badge">${escapeHTML(log.thinking || t("默认"))}</span></td>
      <td><span class="badge ${log.status === "error" ? "error" : "success"}">${log.status === "error" ? t("失败") : t("成功")}${log.http_status ? ` · ${Number(log.http_status)}` : ""}</span>${log.error ? `<details class="log-error"><summary>${t("错误详情")}</summary>${escapeHTML(systemMessage(log.error))}</details>` : ""}${droppedFieldsHTML(log)}${imagePruningLogHTML(log.image_pruning)}</td>
      <td>${escapeHTML(log.key_label || "—")}<div class="sub mono">${escapeHTML(log.key_masked || "")}</div></td>
      <td class="nowrap">${duration(log.first_token_ms)}</td><td class="nowrap">${duration(log.duration_ms)}</td>
      <td class="nowrap">${log.usage_known || log.input_tokens || log.output_tokens ? `${number(log.total_tokens || (log.input_tokens || 0) + (log.output_tokens || 0))}<div class="sub">${t("输入 {0} · 输出 {1}", number(log.input_tokens), number(log.output_tokens))}</div><div class="sub">${t("缓存 {0}", log.cached_tokens == null ? "—" : number(log.cached_tokens))}</div>` : "—"}</td>
      <td>${log.debug_available ? `<button class="btn small" type="button" data-debug-log="${escapeHTML(log.id)}">${t("查看")}</button>` : "—"}</td>
    </tr>`).join("") : `<tr><td colspan="10" class="empty"><strong>${t("没有匹配的请求")}</strong>${t("调整筛选条件或稍后刷新")}</td></tr>`;
  }
  function usageQuery() {
    const query = BridgeCharts.range($("usageRange").value, new Date(), $("usageFrom").value, $("usageTo").value);
    for (const [id, name] of [["usageModel", "model"], ["usageUpstream", "upstream_model"], ["usageKey", "key_id"], ["usageThinking", "thinking"]]) {
      if ($(id).value) query.set(name, $(id).value);
    }
    return query;
  }
  function renderUsage(data) {
    const stats = data.stats;
    $("usageRequests").textContent = number(stats.requests);
    $("usageTokens").textContent = number(stats.total_tokens);
    $("usageCache").textContent = stats.cache_rate == null ? "—" : `${stats.cache_rate.toFixed(1)}%`;
    $("usageCacheSamples").textContent = t("{0} 条返回缓存用量", number(stats.cache_samples));
    $("usageSpeed").textContent = stats.token_rate == null ? "—" : `${stats.token_rate.toFixed(1)} t/s`;
    $("usageSpeedSamples").textContent = t("{0} 条有效流式样本", number(stats.speed_samples));
    $("usageTokens").title = t("{0} 条请求缺少用量 · 平均耗时 {1}", number(stats.unknown_usage), duration(stats.average_duration_ms));
    const reasons = { history_before_upgrade_unknown: t("升级前仅导入仍存在的日志"), legacy_history_may_be_missing: t("旧版运行或外部日志变更期间可能存在缺口"), invalid_legacy_records: t("部分旧日志损坏"), missing_request_time: t("部分请求缺少时间"), interrupted_journal_write: t("检测到中断写入"), storage_write_failed: t("曾发生存储写入失败"), unverified_legacy_records: t("部分旧日志无法确认是否已累计，未自动补计") };
    $("usageRequests").title = t("统计周期始于 {0}；包含可恢复的旧日志。{1}", dateText(data.started_at), data.incomplete ? t("历史可能不完整：") + (data.incomplete_reasons || []).map(reason => reasons[reason] || reason).join(BridgeI18n.locale === "en" ? " " : "；") : t("本统计周期未检测到历史缺口。"));
    setOptions("usageModel", Object.keys(data.models || {}).sort().map(model => [model, model]), t("全部请求模型"));
    setOptions("usageUpstream", Object.keys(data.upstream_models || {}).sort().map(model => [model, model]), t("全部上游模型"));
    setOptions("usageKey", Object.entries(data.keys || {}).map(([id, label]) => [id, label || id]), t("全部凭证（含历史）"));
    const series = data.series || [];
    $("tokenChartHeading").textContent = data.granularity === "hour" ? t("分时 Token") : t("Token 用量");
    $("usageTimeHeading").textContent = data.granularity === "hour" ? t("时间") : t("日期");
    $("usageTimeHeading").title = data.timezone;
    const ratio = value => value == null ? "—" : `${value.toFixed(1)}%`;
    const speed = value => value == null ? "—" : `${value.toFixed(1)} t/s`;
    const metrics = row => `<td>${number(row.requests)}</td><td>${number(row.total_tokens)}</td><td>${ratio(row.cache_rate)}</td><td>${speed(row.token_rate)}</td><td>${duration(row.average_first_token_ms)}</td><td>${duration(row.average_duration_ms)}</td>`;
    const detailRows = BridgeCharts.detailRows(series, data.server_time);
    $("usageDays").innerHTML = detailRows.map(row => `<tr><td>${escapeHTML(row.label)}</td>${metrics(row)}</tr>`).join("") || `<tr><td colspan="7" class="empty">${t("没有匹配的历史统计")}</td></tr>`;
    if (data.undistributed?.requests) $("usageDays").insertAdjacentHTML("beforeend", `<tr><td>${t("未分时历史")}</td>${metrics(data.undistributed)}</tr>`);
    $("usageRequests").title += t(" 时区：{0}。{1}", data.timezone, data.timeline_partial ? t("部分历史缺少分时数据，图表仅显示可恢复部分。") : "");
    const options = { series: true, granularity: data.granularity, timezone: data.timezone };
    BridgeCharts.render($("requestChart"), series, { ...options, metric: "requests" });
    BridgeCharts.render($("tokenChart"), series, { ...options, metric: "tokens" });
  }
  function renderRetention() {
    $("retentionDisplay").hidden = retentionEditing;
    $("editRetention").hidden = retentionEditing;
    $("editRetention").disabled = !retentionSettings;
    $("editRetention").setAttribute("aria-expanded", String(retentionEditing));
    $("retentionEditor").hidden = !retentionEditing;
    if (retentionSettings) {
      $("retentionSummary").textContent = [t("{0} 条", number(retentionSettings.max_entries)), t("{0} 天", number(retentionSettings.max_days)), `${number(retentionSettings.max_bytes / 1048576)} MiB`].join(" · ");
    }
    if (!retentionEditing && retentionSettings) {
      $("retentionEntries").value = retentionSettings.max_entries;
      $("retentionDays").value = retentionSettings.max_days;
      $("retentionMiB").value = retentionSettings.max_bytes / 1048576;
    }
  }
  async function loadRetention() {
    const supported = Boolean(snapshot.capabilities?.historical_stats);
    $("retentionForm").hidden = !supported;
    if (!supported || retentionSaving) return;
    const revision = ++retentionLoadRevision;
    try {
      const settings = await api("/telemetry/settings");
      if (revision !== retentionLoadRevision) return;
      retentionSettings = settings;
      renderRetention();
    } catch (error) {
      if (revision !== retentionLoadRevision) return;
      if (!retentionSettings) setText($("retentionSummary"), "读取失败");
      throw error;
    }
  }

  async function loadUsage() {
    usageController?.abort();
    const controller = new AbortController(); usageController = controller;

    try {
      if (!snapshot.capabilities?.time_series_stats) throw Object.assign(new Error("旧版不支持历史统计"), { status: 404 });
      const query = usageQuery();
      const data = await api(`/stats?${query}`, { signal: controller.signal });
      if (controller.signal.aborted) return;
      lastUsage = data;
      renderUsage(data);
      $("pageError").classList.add("hidden");
    } catch (error) {
      if (error.name === "AbortError") return;
      lastUsage = null;
      for (const id of ["usageRequests", "usageTokens", "usageCache", "usageSpeed"]) $(id).textContent = "—";
      for (const id of ["usageCacheSamples", "usageSpeedSamples", "usageDays", "requestChart", "tokenChart"]) $(id).textContent = "";
      $("usageRequests").removeAttribute("title");
      $("usageTokens").removeAttribute("title");
      error.message = error.status === 404 ? "当前插件版本不支持历史统计，请切换到请求日志页。" : `历史统计暂不可用：${error.message}`;
      throw error;
    }
  }
  function formatDebugBody(body) {
    if (!body) return t("（空响应体）");
    try { return BridgeJSON.format(body); }
    catch { return body; }
  }
  function debugText() {
    if (!debugExchange) return "";
    if (debugPane !== "response") {
      const request = debugExchange[debugPane];
      if (!request) return t("此记录未保存此请求来源。旧版记录不能恢复原始请求；开启调试模式后发送新请求即可记录。");
      const headers = Object.entries(request.headers || {}).map(([name, values]) => `${name}: ${values.join(", ")}`).join("\n");
      const label = debugPane === "request" ? t("实际上游请求") : debugPane === "original_request" ? t("原始请求（CPA 协议转换与插件编辑前）") : t("执行器输入（CPA 转换后，插件编辑前）");
      return [label + (request.format ? ` · ${request.format}` : ""), `${request.method || ""} ${request.url || ""}`.trim(), headers, formatDebugBody(request.body)].filter(Boolean).join("\n\n");
    }
    const response = debugExchange.response || {};
    const headers = Object.entries(response.headers || {}).map(([name, values]) => `${name}: ${values.join(", ")}`).join("\n");
    const state = response.complete ? t("响应完整") : t("响应不完整");
    const lines = [`HTTP ${response.status_code || "—"} · ${state}`, headers, formatDebugBody(response.body)];
    if (response.error) lines.splice(2, 0, t("读取错误：{0}", systemMessage(response.error)));
    return lines.filter(Boolean).join("\n\n");
  }
  function renderDebugPane() {
    document.querySelectorAll("[data-debug-pane]").forEach(button => button.setAttribute("aria-pressed", String(button.dataset.debugPane === debugPane)));
    $("debugOutput").textContent = debugText();
    const field = debugPane === "response" ? "original_request" : debugPane;
    $("importOpenDebug").disabled = !debugExchange?.[field]?.body;
    $("importOpenDebug").textContent = field === "original_request" ? t("导入原始请求预览") : field === "executor_request" ? t("导入执行器输入预览") : t("导入上游请求预览");
  }
  async function openDebugLog(id) {
    debugExchange = await api(`/logs/debug?id=${encodeURIComponent(id)}`);
    debugPane = debugExchange.original_request ? "original_request" : "request";
    setText($("debugSummary"), () => `${dateText(debugExchange.created_at)} · ${duration(debugExchange.duration_ms)} · ${debugExchange.id}`);
    renderDebugPane();
    $("debugDialog").showModal();
  }
  async function copyDebugText() {
    const text = debugText();
    await copyTextToClipboard(text);
    notify("调试内容已复制");
  }
  function quotaWindowLabel(name) {
    if (name === "week") return t("周度");
    if (name === "5h") return t("5 小时");
    if (name === "day") return t("日度");
    return name;
  }
  function quotaPeriodName(name) {
    if (name === "month") return t("月度");
    return quotaWindowLabel(name);
  }
  function renderQuotaWindow(window, currency) {
    if (!window) return "";
    const used = Number(window.used || 0);
    const limit = Number(window.limit || 0);
    const remaining = Number(window.remaining || 0);
    const usedPercent = Number(window.used_percent || 0);
    const hasLimit = window.has_limit === true || limit > 0;
    const percentText = `${usedPercent.toFixed(1)}%`;
    const remainingPercent = Math.max(0, Math.min(100, 100 - usedPercent));
    const track = `<div class="quota-track"><div class="quota-fill ${usedPercent >= 90 ? "low" : ""}" style="width:${remainingPercent}%"></div></div>`;
    if (!hasLimit) {
      return `<div class="quota-window">
        <div class="quota-window-head"><span>${escapeHTML(quotaWindowLabel(window.name))}</span><span class="quota-window-value">${escapeHTML(percentText)}</span></div>
        ${track}
        <div class="sub">${escapeHTML(t("重置 {0}", quotaDateText(window.reset_at)))}</div>
      </div>`;
    }
    const usage = t("已用 {0} / {1} {2} · {3}%", used.toFixed(2), limit.toFixed(2), currency, usedPercent.toFixed(1));
    return `<div class="quota-window" title="${escapeHTML(usage)}">
      <div class="quota-window-head"><span>${escapeHTML(quotaWindowLabel(window.name))}</span><span class="quota-window-value">${escapeHTML(`${remaining.toFixed(2)} ${currency}`)}</span></div>
      ${track}
      <div class="sub">${escapeHTML(t("{0} · 重置 {1}", percentText, quotaDateText(window.reset_at)))}</div>
    </div>`;
  }
  function quotaCheckMessage(check) {
    if (!check) return t("额度检测失败");
    if (!check.available) return systemMessage(check.error || "") || t("尚未获取额度");
    const poolName = check.channel === "vibe" ? "Vibe" : "Studio / API";
    const currency = check.currency || "";
    const periods = Array.isArray(check.periods) ? check.periods : [];
    const periodReset = period => period.reset_at ? quotaDateText(period.reset_at) : "";
    if (check.over_limit) {
      const exhausted = periods.filter(period => period.exhausted).map(period => {
        const label = quotaPeriodName(period.name), percent = Number(period.used_percent || 0).toFixed(1), reset = periodReset(period);
        return reset ? t("{0}已用 {1}% · 重置 {2}", label, percent, reset) : t("{0} 已用 {1}%", label, percent);
      });
      let message = t("{0} 额度已超限：{1}", poolName, exhausted.join(BridgeI18n.locale === "en" ? ", " : "、"));
      if (check.pay_as_you_go) message += t("；已开启按量付费，超限后可能继续计费");
      return message;
    }
    const remaining = periods.map(period => {
      const label = quotaPeriodName(period.name), reset = periodReset(period);
      if (period.has_limit) {
        const amount = Number(period.remaining || 0).toFixed(2);
        return reset ? t("{0}剩余 {1} {2} · 重置 {3}", label, amount, currency, reset) : t("{0}剩余 {1} {2}", label, amount, currency);
      }
      const percent = Number(period.used_percent || 0).toFixed(1);
      return reset ? t("{0}已用 {1}% · 重置 {2}", label, percent, reset) : t("{0}已用 {1}%", label, percent);
    }).join(" · ");
    return t("{0} 额度可用：{1}", poolName, remaining);
  }
  function preferredKeyChannel(key) {
    if (key.channel === "vibe" || key.channel === "studio") return key.channel;
    const source = key.source || key.quota?.kind;
    return source === "chat" ? "vibe" : source === "api" ? "studio" : "";
  }
  function activeKeyChannel(key) {
    if (key.active_channel === "vibe" || key.active_channel === "studio") return key.active_channel;
    return preferredKeyChannel(key);
  }
  function keyPoolQuota(key, channel) {
    const kind = channel === "vibe" ? "chat" : "api";
    return key.quotas?.[channel] || (key.quota?.kind === kind ? key.quota : null);
  }
  function quotaIsUSD(quota) {
    return String(quota?.currency || "USD").toUpperCase() === "USD";
  }
  function monthRemainingUSD(quota) {
    if (!quota?.available || quota.has_limit === false || !quotaIsUSD(quota)) return 0;
    return Math.max(0, Number(quota.remaining || 0));
  }
  function weekRemainingUSD(quota) {
    if (!quota?.available || !quotaIsUSD(quota)) return 0;
    const week = (quota.windows || []).find(window => String(window?.name || "").toLowerCase() === "week");
    if (!week) return 0;
    if (week.has_limit === true || Number(week.limit || 0) > 0) {
      return Math.max(0, Number(week.remaining || 0));
    }
    const monthlyLimit = Number(quota.limit || 0);
    if (quota.has_limit === false || !(monthlyLimit > 0)) return 0;
    const used = Math.max(0, Math.min(100, Number(week.used_percent || 0)));
    return (monthlyLimit / 3) * (1 - used / 100);
  }
  function renderQuotaSummary() {
    let monthly = 0, weekly = 0;
    for (const key of snapshot.keys) {
      for (const channel of ["vibe", "studio"]) {
        const quota = keyPoolQuota(key, channel);
        monthly += monthRemainingUSD(quota);
        weekly += weekRemainingUSD(quota);
      }
    }
    const format = value => `${Number(value || 0).toLocaleString(BridgeI18n.locale, { minimumFractionDigits: 2, maximumFractionDigits: 2 })} USD`;
    $("quotaMonthlyTotal").textContent = format(monthly);
    $("quotaWeeklyTotal").textContent = format(weekly);
  }
  function renderKeyQuota(key, channel) {
    const channelName = channel === "vibe" ? "Vibe" : "Studio / API";
    const quotaName = channel === "vibe" ? "Vibe" : "Studio";
    const quota = keyPoolQuota(key, channel);
    const available = quota?.available;
    const active = activeKeyChannel(key) === channel;
    const currency = quota?.currency || "";
    const hasLimit = quota?.has_limit !== false;
    const remaining = available ? (hasLimit ? `${quota.remaining.toFixed(2)} ${currency}` : `${Number(quota.used_percent || 0).toFixed(1)}%`) : "—";
    const percent = available ? Math.max(0, Math.min(100, 100 - quota.used_percent)) : 0;
    const error = systemMessage(quota?.error);
    const usage = available
      ? hasLimit ? t("{0} · 重置 {1}", `${Number(quota.used_percent || 0).toFixed(1)}%`, quotaDateText(quota?.reset_at)) : t("重置 {0}", quotaDateText(quota?.reset_at))
      : error || t("尚未获取额度");
    const details = [t("点击切换至 {0} 渠道", channelName)];
    if (quota?.plan) details.push(t("{0} · 重置 {1}", quota.plan, dateText(quota.reset_at)));
    if (available) details.push(hasLimit ? t("已用 {0} / {1} {2} · {3}%", quota.used.toFixed(2), quota.limit.toFixed(2), currency, quota.used_percent.toFixed(1)) : t("{0}已用 {1}%", t("月度"), Number(quota.used_percent || 0).toFixed(1)));
    if (available) details.push(t(quota.pay_as_you_go ? "已开启超额按量付费" : "按套餐额度使用"));
    if (quota?.updated_at) details.push(t("更新于 {0}", dateText(quota.updated_at)));
    const windows = (quota?.windows || []).map(window => renderQuotaWindow(window, currency)).join("");
    return `<div class="quota-pool ${active ? "active" : ""}" role="button" tabindex="0"
        aria-label="${escapeHTML(t("{0}：切换至 {1} 渠道", key.label, channelName))}" aria-pressed="${active}" aria-disabled="${switchingKeys.has(key.id)}"
        data-channel-key="${escapeHTML(key.id)}" data-channel="${channel}" title="${escapeHTML(details.join("\n"))}">
      <div class="quota-title"><span>${t("{0} 月度", quotaName)}</span></div>
      <div class="quota-value">${escapeHTML(remaining)}</div>
      <div class="quota-track"><div class="quota-fill ${quota?.used_percent >= 90 ? "low" : ""}" style="width:${percent}%"></div></div>
      <div class="sub">${escapeHTML(usage)}</div>
      ${available && error ? `<div class="sub error-text">${escapeHTML(t("{0}，显示上次结果", error))}</div>` : ""}
      ${windows ? `<div class="quota-windows">${windows}</div>` : ""}</div>`;
  }
  async function switchKeyChannel(id, channel) {
    if (switchingKeys.has(id) || snapshot.keys.find(key => key.id === id)?.channel === channel) return;
    const focused = document.activeElement;
    const restoreFocus = focused?.classList.contains("quota-pool") && focused.dataset.channelKey === id && focused.dataset.channel === channel;
    switchingKeys.add(id); renderKeys();
    try {
      const updated = await api("/keys/channel", jsonOptions("PATCH", { id, channel }));
      const index = snapshot.keys.findIndex(key => key.id === id);
      if (index >= 0) snapshot.keys[index] = updated;
      const active = activeKeyChannel(updated);
      const preferred = preferredKeyChannel(updated);
      if (preferred && active && active !== preferred) notify(() => preferred === "vibe" ? t("Vibe 额度已用尽或无额度，已自动切换到 Studio。") : t("Studio 额度已用尽或无额度，已自动切换到 Vibe。"));
      else notify(() => channel === "auto" ? t("已恢复按 Key 来源选择渠道，新请求生效") : t("已切换至 {0} 请求渠道，新请求生效", channel === "vibe" ? "Vibe" : "Studio / API"));
    } catch (error) { notify(error.message, true); }
    finally {
      switchingKeys.delete(id); renderKeys();
      if (restoreFocus) [...$("keyList").querySelectorAll(".quota-pool")].find(card => card.dataset.channelKey === id && card.dataset.channel === channel)?.focus();
    }
  }
  function proxyLabel(key) {
    const label = key.proxy_label || "CPA 全局配置";
    const prefix = "代理池 · ";
    return label.startsWith(prefix) ? t("代理池 · {0}", label.slice(prefix.length)) : t(label);
  }
  function renderKeys() {
    renderQuotaSummary();
    const query = $("keySearch").value.trim().toLowerCase();
    const created = value => { const time = new Date(value || 0).getTime(); return Number.isFinite(time) ? time : 0; };
    const keys = [...snapshot.keys]
      .sort((a, b) => created(b.created_at) - created(a.created_at) || (b.priority || 0) - (a.priority || 0))
      .filter(key => `${key.label} ${key.masked} ${key.base_url}`.toLowerCase().includes(query));
    $("keyCount").textContent = t("{0} 个凭证", keys.length);
    $("refreshQuotas").disabled = refreshingAll;
    setText($("refreshQuotas"), refreshingAll ? "刷新中…" : "↻ 刷新额度");
    $("keyList").innerHTML = keys.length ? keys.map(key => {
      const source = key.source || key.quota?.kind;
      const preferred = preferredKeyChannel(key);
      const sourceName = source === "chat" ? "Vibe Key" : source === "api" ? "Studio Key" : source ? t("其他来源（{0}）", source) : t("待查询");
      const active = activeKeyChannel(key);
      const autoFallback = preferred !== "" && active !== "" && active !== preferred;
      const channelNote = key.enabled
        ? autoFallback
          ? (preferred === "vibe" ? t("Vibe 额度已用尽或无额度，已自动切换到 Studio。") : t("Studio 额度已用尽或无额度，已自动切换到 Vibe。"))
          : active === "studio" && source === "chat" ? t("Studio 渠道使用上游默认计费；Vibe 来源 Key 仍可能扣 Vibe 池。") : ""
        : "";
      const refreshing = refreshingAll || refreshingKeys.has(key.id);
      const defaultUrl = "https://api.mistral.ai/v1";
      const url = key.base_url || defaultUrl;
      const showUrl = url.replace(/\/+$/, "") !== defaultUrl;
      const statusText = key.enabled ? t("已启用") : key.auto_disabled ? t("额度自动停用") : t("已停用");
      const priority = Number(key.priority || 0);
      const proxyText = proxyLabel(key);
      const meta = [];
      if (priority !== 0) meta.push(`<span class="badge">${t("优先级 {0}", priority)}</span>`);
      if (proxyText !== t("CPA 全局配置")) meta.push(`<span class="badge" title="${escapeHTML(t(key.proxy_address || ""))}">${escapeHTML(proxyText)}</span>`);
      const showSource = key.enabled && (key.channel || "auto") === "auto";
      return `<article class="key-card${key.enabled ? "" : " disabled"}">
        <div class="key-head"><div class="key-name">${escapeHTML(key.label)}${key.enabled ? "" : `<span class="badge error">${statusText}</span>`}</div><button class="switch" role="switch" aria-checked="${key.enabled}" aria-label="${escapeHTML(statusText)}" data-toggle-key="${escapeHTML(key.id)}" type="button"><span class="switch-track"></span></button></div>
        <div class="key-ident"><span class="sub mono">${escapeHTML(key.masked)}</span>${showUrl ? `<span class="sub mono key-url" title="${escapeHTML(url)}">${escapeHTML(url)}</span>` : ""}</div>
        ${meta.length ? `<div class="key-meta">${meta.join("")}</div>` : ""}
        <div class="key-quotas">${renderKeyQuota(key, "vibe")}${renderKeyQuota(key, "studio")}</div>
        <div class="key-channel">${showSource ? `<div class="sub channel-summary"><span>${t("创建来源：{0}", escapeHTML(sourceName))}</span></div>` : ""}${channelNote ? `<div class="sub channel-note">${channelNote}</div>` : ""}<div class="segments" role="group" aria-label="${escapeHTML(t("{0} 的使用渠道", key.label))}" title="${escapeHTML(t("Vibe 或 Studio 额度用尽时会自动切换到另一边；两边都没有额度时自动停用凭证。"))}">${[["auto", t("按来源")], ["vibe", "Vibe"], ["studio", "Studio / API"]].map(([channel, label]) => `<button type="button" data-channel-key="${escapeHTML(key.id)}" data-channel="${channel}" aria-pressed="${(key.channel || "auto") === channel}" title="${label}" ${switchingKeys.has(key.id) ? "disabled" : ""}>${label}</button>`).join("")}</div></div>
        <div class="key-actions"><button class="btn small" data-quota-check="${escapeHTML(key.id)}" type="button" title="${escapeHTML(t("检测额度是否超限"))}" ${refreshing ? "disabled" : ""}>${t("测额度")}</button><button class="btn small" data-edit-key="${escapeHTML(key.id)}" type="button">${t("编辑")}</button><details class="key-more-menu"><summary class="btn small key-more-toggle" aria-label="${escapeHTML(t("更多操作"))}" title="${escapeHTML(t("更多操作"))}">⋯</summary><div class="key-more-items"><button class="btn small" data-quota-key="${escapeHTML(key.id)}" type="button" ${refreshing ? "disabled" : ""}>${refreshing ? t("刷新中…") : t("刷新额度")}</button><button class="btn small" data-test-key="${escapeHTML(key.id)}" type="button">${t("测试连接")}</button><button class="btn small btn-danger" data-delete-key="${escapeHTML(key.id)}" type="button">${t("删除")}</button></div></details></div>
      </article>`;
    }).join("") : `<div class="panel empty"><strong>${t("暂无匹配凭证")}</strong>${t("添加 Mistral API Key 后即可配置模型。")}</div>`;
  }
  function mergeQuotaKey(updated) {
    const index = snapshot.keys.findIndex(key => key.id === updated.id);
    if (index < 0) return;
    // A slow quota response must not undo a channel switch or credential edit.
    const current = snapshot.keys[index];
    snapshot.keys[index] = { ...current, source: updated.source, active_channel: updated.active_channel, enabled: updated.enabled, auto_disabled: updated.auto_disabled, quotas: updated.quotas, quota: updated.quota };
  }
  async function refreshKeyQuota(id, force) {
    if (!id || refreshingAll || refreshingKeys.has(id)) return;
    refreshingKeys.add(id); renderKeys();
    try {
      mergeQuotaKey(await api("/keys/quota", jsonOptions("POST", { id, force })));
    } catch (error) { notify(error.message, true); }
    finally { refreshingKeys.delete(id); renderKeys(); }
  }
  async function refreshQuotas(force) {
    if (refreshingAll || !snapshot.keys.length) return;
    const stale = snapshot.keys.some(key => force || !key.quotas || Date.now() - new Date(key.quotas.updated_at).getTime() >= 300000);
    if (!stale) return;
    refreshingAll = true; renderKeys();
    try {
      const response = await api("/keys/quota/refresh", jsonOptions("POST", { force }));
      for (const updated of response.keys || []) mergeQuotaKey(updated);
      if (Array.isArray(response.errors) && response.errors.length) notify("部分凭证的额度刷新失败", true);
    } catch (error) { notify(error.message, true); }
    finally { refreshingAll = false; renderKeys(); }
  }
  function openPoolProxy(proxy = null) {
    $("poolProxyForm").reset(); $("poolProxyId").value = proxy?.id || "";
    $("poolProxyName").value = proxy?.name || ""; $("poolProxyUrl").value = proxy?.url || "";
    setText($("poolProxyTitle"), proxy ? "编辑代理" : "添加代理");
    $("poolProxyError").textContent = ""; $("poolProxyDialog").showModal();
  }
  function renderKeyProxyOptions(nativeProxy, value) {
    $("keyProxy").innerHTML = `<option value="inherit">${t("默认代理 / CPA 全局配置")}</option><option value="direct">${t("独立直连")}</option>` + (nativeProxy ? `<option value="native">${t("保留 CPA 独立代理")}</option>` : "") + snapshot.proxies.map(proxy => `<option value="pool:${escapeHTML(proxy.id)}">${t("代理池 · {0}", escapeHTML(proxy.name))}</option>`).join("");
    $("keyProxy").value = value;
  }
  function openKey(key = null) {
    $("keyForm").reset(); $("keyId").value = key?.id || "";
    $("keyLabel").value = key?.label || "";
    $("baseUrl").value = key?.base_url || "https://api.mistral.ai/v1";
    $("keyPriority").value = key?.priority || 0;
    $("keyChannel").value = key?.channel || "auto";
    renderKeyProxyOptions(key?.proxy_mode === "native", key?.proxy_mode === "pool" ? `pool:${key.proxy_id}` : key?.proxy_mode || "inherit");
    $("keyProxy").dataset.initial = $("keyProxy").value;
    setText($("keyProxyHint"), () => key ? t("当前：{0}{1}。修改选择会同步至 CPA。", proxyLabel(key), key.proxy_address ? " · " + t(key.proxy_address) : "") : t("选择代理池后同步至 CPA 原生凭证。"));
    $("apiSecret").required = !key;
    BridgeI18n.setAttribute($("apiSecret"), "placeholder", key ? "留空保留当前密钥" : "粘贴 API Key");
    setText($("keyDialogTitle"), key ? "编辑凭证" : "添加凭证");
    setText($("secretHint"), key ? "更换密钥后会重新获取额度。" : "保存后仅显示密钥尾号。");
    $("keyError").textContent = ""; $("keyDialog").showModal();
  }
  function visibleModels() {
    const query = $("modelSearch").value.trim().toLowerCase(), status = $("modelStatus").value;
    return snapshot.models.filter(model => `${model.client_model} ${model.upstream_model}`.toLowerCase().includes(query) && (!status || model.enabled === (status === "enabled")));
  }
  function imagePruningCell(saved) {
    const config = saved || defaultImagePruning;
    const batch = config.strategy === "batch";
    const parameters = t("上限 {0} 张", number(config.limit)) + (batch ? t(" · 每批 {0} 张", number(config.batch_size)) : "");
    return `${config.enabled ? t("已启用") : t("已关闭")} · ${batch ? t("批量裁剪") : t("滑动窗口")}<div class="sub">${parameters}</div>`;
  }
  function renderModels() {
    const rows = visibleModels(), existing = new Set(snapshot.models.map(model => model.id));
    for (const id of selectedModels) if (!existing.has(id)) selectedModels.delete(id);
    $("modelCount").textContent = t("{0} 个已启用 · {1} 个映射", snapshot.models.filter(model => model.enabled).length, rows.length);
    $("modelRows").innerHTML = rows.length ? rows.map(model => {
      const key = snapshot.keys.find(item => item.id === model.key_id);
      return `<tr><td><input type="checkbox" data-select-model="${escapeHTML(model.id)}" aria-label="${escapeHTML(t("选择 {0}", model.client_model))}" ${selectedModels.has(model.id) ? "checked" : ""}></td><td class="mono model-cell">${escapeHTML(model.client_model)}</td><td class="mono model-cell">${escapeHTML(model.upstream_model)}</td><td class="mono">${escapeHTML(model.thinking_map || t("自动传递"))}</td><td class="nowrap">${imagePruningCell(model.image_pruning)}</td><td>${escapeHTML(key?.label || t("自动选择"))}</td><td><button class="switch" role="switch" aria-label="${escapeHTML(t("启用 {0}", model.client_model))}" aria-checked="${model.enabled}" data-toggle-model="${escapeHTML(model.id)}" type="button"><span class="switch-track"></span>${model.enabled ? t("已启用") : t("未启用")}</button></td><td><div class="actions"><button class="btn small" data-edit-model="${escapeHTML(model.id)}" type="button">${t("编辑")}</button><button class="btn small btn-danger" data-delete-model="${escapeHTML(model.id)}" type="button">${t("删除")}</button></div></td></tr>`;
    }).join("") : `<tr><td colspan="8" class="empty"><strong>${t("暂无匹配映射")}</strong>${t("拉取上游目录后，添加需要使用的模型。")}</td></tr>`;
    $("catalogHint").textContent = t("目录中有 {0} 个模型。拉取目录后，添加需要使用的映射，客户端使用“请求模型”名称。", snapshot.catalog.length);
    updateSelection();
  }
  function updateSelection() {
    const rows = visibleModels(), selected = rows.filter(model => selectedModels.has(model.id)).length;
    $("selectModels").checked = rows.length > 0 && selected === rows.length;
    $("selectModels").indeterminate = selected > 0 && selected < rows.length;
    $("selectionCount").textContent = t("已选 {0} 项", selectedModels.size);
    $("enableSelected").disabled = selectedModels.size === 0;
    $("disableSelected").disabled = selectedModels.size === 0;
  }
  async function publishModels() {
    if (snapshot.models_revision === snapshot.published_revision) return;
    if (publishing) return;
    publishing = true;
    $("publishNotice").classList.remove("hidden"); setText($("publishText"), "正在同步模型到 CPA…"); $("retryPublish").disabled = true;
    try {
      let requestedRevision = snapshot.models_revision;
      await request(`${apiRoot}/config`, jsonOptions("PATCH", { models_revision: requestedRevision }));
      for (let attempt = 0; attempt < 15; attempt++) {
        await new Promise(resolve => setTimeout(resolve, 400));
        await loadState(false);
        if (snapshot.models_revision === snapshot.published_revision) { notify("模型列表已同步到 CPA"); return; }
        if (snapshot.models_revision !== requestedRevision) {
          requestedRevision = snapshot.models_revision;
          await request(`${apiRoot}/config`, jsonOptions("PATCH", { models_revision: requestedRevision }));
        }
      }
      throw new Error("映射已保存，CPA 模型列表尚未完成同步，请点击重新同步");
    } catch (error) { setError($("publishText"), error.message); $("publishNotice").classList.remove("hidden"); }
    finally { publishing = false; $("retryPublish").disabled = false; }
  }
  async function modelMutation(path, options) {
    applyState(await api(path, options)); await publishModels();
  }
  function openMapping(model = null) {
    $("modelForm").reset(); $("mappingId").value = model?.id || "";
    $("upstreamModel").value = model?.upstream_model || ""; $("clientModel").value = model?.client_model || "";
    $("thinkingMap").value = model?.thinking_map || ""; $("mappingKey").value = model?.key_id || "";
    const pruning = model?.image_pruning || defaultImagePruning;
    $("imagePruningLimit").value = pruning.limit;
    $("imagePruningStrategy").value = pruning.strategy;
    $("imagePruningBatch").value = pruning.batch_size;
    $("imagePruningToggle").setAttribute("aria-checked", String(pruning.enabled));
    updateImagePruningFields();
    setText($("modelDialogTitle"), model ? "编辑模型映射" : "添加模型映射");
    $("modelError").textContent = ""; $("modelDialog").showModal();
  }
  function updateImagePruningFields() {
    const toggle = $("imagePruningToggle");
    const enabled = toggle.getAttribute("aria-checked") === "true";
    const batch = $("imagePruningStrategy").value === "batch";
    toggle.lastElementChild.textContent = enabled ? t("已启用") : t("已关闭");
    $("imagePruningFields").hidden = !enabled;
    $("imagePruningLimit").disabled = !enabled;
    $("imagePruningStrategy").disabled = !enabled;
    $("imagePruningBatchField").hidden = !batch;
    $("imagePruningBatch").disabled = !enabled || !batch;
    $("imagePruningBatch").max = $("imagePruningLimit").value;
    $("imagePruningHint").textContent = batch ? t("超限时整批省略最早的图片，后续追加图片可沿用同一段历史前缀。") : t("超限时逐张省略最早的图片，始终保留上限内最新的图片。");
  }
  $("imagePruningToggle").addEventListener("click", event => {
    const toggle = event.currentTarget;
    toggle.setAttribute("aria-checked", String(toggle.getAttribute("aria-checked") !== "true"));
    updateImagePruningFields();
  });
  $("imagePruningStrategy").addEventListener("change", updateImagePruningFields);
  $("imagePruningLimit").addEventListener("input", updateImagePruningFields);
  $("proxyUrl").addEventListener("input", () => { $("proxyUrl").dataset.dirty = "true"; $("proxyError").textContent = ""; });
  $("proxyForm").addEventListener("submit", event => {
    event.preventDefault();
    if ($("proxyForm").getAttribute("aria-busy") !== "true") saveProxy($("proxyUrl").value.trim());
  });
  $("resetProxy").addEventListener("click", () => saveProxy(""));
  $("builtinMappingsToggle").addEventListener("click", event => busy(event.currentTarget, () => saveRequestEdit({ builtin_enabled: !snapshot.request_edit.builtin_enabled })));
  $("autoDropToggle").addEventListener("click", event => busy(event.currentTarget, () => saveRequestEdit({ auto_drop_incompatible: !snapshot.request_edit.auto_drop_incompatible })));
  $("dsmlRepairToggle").addEventListener("click", event => {
    const toggle = event.currentTarget;
    toggle.setAttribute("aria-checked", String(toggle.getAttribute("aria-checked") !== "true"));
    toggle.querySelector("span:last-child").textContent = toggle.getAttribute("aria-checked") === "true" ? t("已启用") : t("已关闭");
    dsmlRepairDirty = true;
    $("dsmlRepairError").textContent = "";
  });
  $("dsmlRepairModels").addEventListener("input", () => { dsmlRepairDirty = true; $("dsmlRepairError").textContent = ""; });
  $("saveDSMLRepair").addEventListener("click", event => busy(event.currentTarget, saveDSMLRepair));
  $("addRequestRule").addEventListener("click", () => openRequestRule());
  ["requestRuleAction", "requestRuleSource", "requestRuleTarget"].forEach(id => $(id).addEventListener("change", updateRequestRuleFields));
  $("requestRuleForm").addEventListener("submit", async event => {
    event.preventDefault();
    if (requestEditBusy) return;
    $("requestRuleError").textContent = "";
    const id = $("requestRuleId").value;
    const rule = { id, name: $("requestRuleName").value.trim(), enabled: $("requestRuleEnabled").checked, action: $("requestRuleAction").value, target: $("requestRuleTarget").value, path: $("requestRulePath").value.trim(), overwrite: $("requestRuleOverwrite").checked };
    try {
      if (rule.action === "set") {
        rule.value_json = $("requestRuleValue").value.trim();
        try { JSON.parse(rule.value_json); }
        catch { throw new Error("设置值不是合法 JSON；字符串请使用双引号"); }
      }
      if (rule.action === "copy" || rule.action === "move") { rule.source = $("requestRuleSource").value; rule.from = $("requestRuleFrom").value.trim(); }
      const rules = [...snapshot.request_edit.rules];
      const index = rules.findIndex(item => item.id === id);
      if (id && index < 0) throw new Error("此规则已被删除，请重新添加");
      if (index < 0) rules.push(rule); else rules[index] = rule;
      await saveRequestEdit({ rules }); $("requestRuleDialog").close();
    } catch (error) { setError($("requestRuleError"), error.message); }
  });
  $("requestPreviewForm").addEventListener("submit", event => {
    event.preventDefault();
    busy(event.currentTarget.querySelector('[type="submit"]'), async () => {
      $("requestPreviewError").textContent = ""; invalidatePreviewResult();
      const run = previewRun;
      try {
        const body = BridgeJSON.compact($("previewRequestBody").value), headers = BridgeJSON.compact($("previewRequestHeaders").value);
        const result = await api("/request-edit/preview", { method: "POST", body: `{"body":${body},"headers":${headers},"source_format":${JSON.stringify(previewSourceFormat)}}` }, true);
        if (run !== previewRun) return;
        previewResultText = BridgeJSON.format(result);
        jsonViews.set("result", BridgeJSON.mount($("requestPreviewOutput"), previewResultText));
        $("requestPreviewText").textContent = previewResultText;
        setPreviewResultMode(previewResultMode);
        $("requestPreviewResult").classList.remove("hidden");
      } catch (error) { if (run === previewRun) setText($("requestPreviewError"), () => error instanceof SyntaxError ? t("输入请求体或标头不是合法 JSON") : systemMessage(error.message)); }
    });
  });
  Object.values(previewInputs).forEach(fields => $(fields.input).addEventListener("input", previewInputChanged));
  $("choosePreviewDebug").addEventListener("click", () => { $("previewDebugDialog").showModal(); loadPreviewDebugRecords(); });
  $("refreshPreviewDebug").addEventListener("click", () => loadPreviewDebugRecords());
  $("previewDebugKind").addEventListener("change", () => loadPreviewDebugRecords());
  $("previewDebugSearch").addEventListener("input", () => { clearTimeout(previewDebugTimer); previewDebugTimer = setTimeout(() => { previewDebugPage = 1; loadPreviewDebugRecords(); }, 250); });
  $("previewDebugPrev").addEventListener("click", () => { if (previewDebugPage > 1) { previewDebugPage--; loadPreviewDebugRecords(); } });
  $("previewDebugNext").addEventListener("click", () => { if (previewDebugPage < previewDebugPages) { previewDebugPage++; loadPreviewDebugRecords(); } });
  $("previewDebugDialog").addEventListener("close", () => { clearTimeout(previewDebugTimer); previewDebugController?.abort(); });
  $("importOpenDebug").addEventListener("click", event => busy(event.currentTarget, () => importPreviewDebugRecord(debugExchange.id, debugPane === "request" ? "upstream_request" : debugPane === "response" ? "original_request" : debugPane)));
  $("importExecutorForPreview").addEventListener("click", event => busy(event.currentTarget, () => importPreviewDebugRecord(event.currentTarget.dataset.recordId, "executor_request")));
  $("copyPreviewResult").addEventListener("click", event => busy(event.currentTarget, async () => { await copyTextToClipboard(previewResultText); notify("预览 JSON 已复制"); }));
  $("authForm").addEventListener("submit", async event => {
    event.preventDefault();
    const form = event.currentTarget;
    await busy(form.querySelector('[type="submit"]'), async () => {
      managementKey = $("managementKey").value.trim(); storeSessionKey(managementKey); await connect();
    });
  });
  $("addPoolProxy").addEventListener("click", () => openPoolProxy());
  $("poolProxyForm").addEventListener("submit", async event => {
    event.preventDefault(); const form=event.currentTarget,id=$("poolProxyId").value;
    await busy(form.querySelector('[type="submit"]'), async () => {
      $("poolProxyError").textContent="";
      try { await api("/proxies",jsonOptions(id ? "PATCH" : "POST",{id,name:$("poolProxyName").value.trim(),url:$("poolProxyUrl").value.trim()})); }
      catch(error) {setError($("poolProxyError"), error.message);return;}
      $("poolProxyDialog").close();await loadState(false);notify("代理已保存");
    });
  });
  $("keyForm").addEventListener("submit", async event => {
    event.preventDefault();
    const form = event.currentTarget, id = $("keyId").value;
    const old = snapshot.keys.find(key => key.id === id);
    const input = { id, label: $("keyLabel").value.trim(), secret: $("apiSecret").value.trim(), base_url: $("baseUrl").value.trim(), priority: Number($("keyPriority").value), channel: $("keyChannel").value, enabled: old ? old.enabled : true };
    const proxyChoice=$("keyProxy").value;
    if (proxyChoice !== $("keyProxy").dataset.initial || !id) {
      if (proxyChoice.startsWith("pool:")) { input.proxy_mode="pool";input.proxy_id=proxyChoice.slice(5); }
      else if (proxyChoice !== "native") { input.proxy_mode=proxyChoice;input.proxy_id=""; }
    }
    await busy(form.querySelector('[type="submit"]'), async () => {
      $("keyError").textContent = "";
      let key;
      try { key = await api("/keys", jsonOptions(id ? "PATCH" : "POST", input)); }
      catch (error) { setError($("keyError"), error.message); return; }
      form.reset(); $("keyDialog").close(); notify(id ? "凭证已更新" : "凭证已添加");
      await loadState(false); refreshKeyQuota(key.id, false);
    });
  });
  $("modelForm").addEventListener("submit", async event => {
    event.preventDefault();
    const form = event.currentTarget;
    const model = { id: $("mappingId").value, client_model: $("clientModel").value.trim(), upstream_model: $("upstreamModel").value.trim(), thinking_map: $("thinkingMap").value.trim(), key_id: $("mappingKey").value };
    const pruning = { enabled: $("imagePruningToggle").getAttribute("aria-checked") === "true" };
    if (pruning.enabled) {
      pruning.limit = $("imagePruningLimit").valueAsNumber;
      pruning.strategy = $("imagePruningStrategy").value;
      if (pruning.strategy === "batch") pruning.batch_size = $("imagePruningBatch").valueAsNumber;
    }
    model.image_pruning = pruning;
    await busy(form.querySelector('[type="submit"]'), async () => {
      $("modelError").textContent = "";
      let response;
      try { response = await api("/models", jsonOptions("POST", model)); }
      catch (error) { setError($("modelError"), error.message); return; }
      applyState(response);
      $("modelDialog").close(); invalidatePreviewResult();
      if (snapshot.models_revision === snapshot.published_revision) notify("模型映射已保存");
      else await publishModels();
    });
  });
  $("batchKeyForm").addEventListener("submit", async event => {
    event.preventDefault();
    const form = event.currentTarget;
    if (!$("batchSecrets").value.trim()) { setError($("batchKeyError"), "请输入至少一个 API Key"); return; }
    await busy(form.querySelector('[type="submit"]'), async () => {
      $("batchKeyError").textContent = "";
      let result;
      try { result = await api("/keys/batch", jsonOptions("POST", { keys: $("batchSecrets").value })); }
      catch (error) { setError($("batchKeyError"), error.message); return; }
      form.reset(); $("batchKeyDialog").close();
      await loadState(false);
      let message = t("已添加 {0} 个凭证", Number(result.added || 0));
      if (result.skipped) message += t("，跳过 {0} 个重复项", Number(result.skipped));
      notify(message);
    });
  });
  $("addKey").addEventListener("click", () => openKey());
  $("batchAddKeys").addEventListener("click", () => {
    $("batchKeyForm").reset(); $("batchKeyError").textContent = "";
    $("batchKeyDialog").showModal(); $("batchSecrets").focus();
  });
  $("addModel").addEventListener("click", () => openMapping());
  $("debugModeToggle").addEventListener("click", event => {
    const enabled = !snapshot.debug_mode;
    if (enabled && !confirm(t("调试模式会保存原始请求、执行器输入及完整的上游请求和响应，其中可能包含提示词及模型输出。认证信息会脱敏，最多保留最近 100 条或 256 MiB。继续启用？"))) return;
    busy(event.currentTarget, async () => {
      await api("/debug", jsonOptions("PATCH", { enabled }));
      await loadState(false); await loadLogs();
      notify(enabled ? "调试模式已启用" : "调试模式已关闭");
    });
  });
  $("clearDebugLogs").addEventListener("click", event => {
    if (!confirm(t("清除已保存的全部调试明细？普通请求日志会保留。"))) return;
    busy(event.currentTarget, async () => {
      await api("/debug", { method: "DELETE" });
      await loadLogs();
      notify("调试明细已清除");
    });
  });
  $("copyDebug").addEventListener("click", event => busy(event.currentTarget, copyDebugText));
  $("keySearch").addEventListener("input", renderKeys);
  $("modelSearch").addEventListener("input", renderModels);
  $("modelStatus").addEventListener("change", renderModels);
  $("refreshQuotas").addEventListener("click", event => busy(event.currentTarget, () => refreshQuotas(true)));
  async function toggleAllKeys(enabled) {
    const ids = snapshot.keys.map(key => key.id);
    if (!ids.length) return;
    if (!enabled && !confirm(t("停用全部 {0} 个凭证？", ids.length))) return;
    applyState(await api("/keys/toggle", jsonOptions("PATCH", { ids, enabled })));
    notify(enabled ? "已启用全部凭证" : "已停用全部凭证");
  }
  $("enableAllKeys").addEventListener("click", event => busy(event.currentTarget, () => toggleAllKeys(true)));
  $("disableAllKeys").addEventListener("click", event => busy(event.currentTarget, () => toggleAllKeys(false)));
  $("refreshLogs").addEventListener("click", event => busy(event.currentTarget, loadLogs));
  $("retryPublish").addEventListener("click", publishModels);
  $("syncModels").addEventListener("click", event => busy(event.currentTarget, async () => {
    const key = [...snapshot.keys].filter(item => item.enabled).sort((a, b) => (b.priority || 0) - (a.priority || 0))[0];
    if (!key) { showView("keys"); openKey(); return; }
    const response = await api("/models/sync", jsonOptions("POST", { key_id: key.id }));
    applyState(response);
    notify(() => t("已拉取 {0} 个上游模型", snapshot.catalog.length));
  }));
  $("selectModels").addEventListener("change", event => {
    visibleModels().forEach(model => event.currentTarget.checked ? selectedModels.add(model.id) : selectedModels.delete(model.id)); renderModels();
  });
  for (const [id, enabled] of [["enableSelected", true], ["disableSelected", false]]) {
    $(id).addEventListener("click", event => busy(event.currentTarget, () => modelMutation("/models", jsonOptions("PATCH", { ids: [...selectedModels], enabled }))));
  }
  $("refreshUsage").addEventListener("click", () => loadUsage().catch(showError));
  $("applyUsageRange").addEventListener("click", () => loadUsage().catch(showError));
  $("usageRange").addEventListener("change", () => { $("usageCustom").classList.toggle("hidden", $("usageRange").value !== "custom"); if ($("usageRange").value !== "custom") loadUsage().catch(showError); });
  ["usageModel", "usageUpstream", "usageKey", "usageThinking"].forEach(id => $(id).addEventListener("change", () => loadUsage().catch(showError)));
  $("editRetention").addEventListener("click", () => {
    if (!retentionSettings) return;
    renderRetention();
    retentionEditing = true;
    renderRetention();
    $("retentionEntries").focus(); $("retentionEntries").select();
  });
  function cancelRetentionEdit() {
    if (retentionSaving) return;
    retentionEditing = false;
    renderRetention();
    $("editRetention").focus();
  }
  $("cancelRetention").addEventListener("click", cancelRetentionEdit);
  $("retentionForm").addEventListener("keydown", event => {
    if (event.key === "Escape" && retentionEditing) { event.preventDefault(); cancelRetentionEdit(); }
  });
  $("retentionForm").addEventListener("submit", event => {
    event.preventDefault();
    if (!retentionEditing || retentionSaving) return;
    const form = event.currentTarget;
    const change = { max_entries: Number($("retentionEntries").value), max_days: Number($("retentionDays").value), max_bytes: Math.round(Number($("retentionMiB").value) * 1048576) };
    busy(form.querySelector('[type="submit"]'), async () => {
      retentionSaving = true; retentionLoadRevision++;
      const controls = [...form.querySelectorAll('input, #cancelRetention')];
      controls.forEach(control => { control.disabled = true; });
      form.setAttribute("aria-busy", "true");
      try {
        retentionSettings = await api("/telemetry/settings", jsonOptions("PATCH", change));
        retentionEditing = false;
        renderRetention();
        $("editRetention").focus();
        notify("保留设置已保存");
      } finally {
        retentionSaving = false;
        controls.forEach(control => { control.disabled = false; });
        form.removeAttribute("aria-busy");
      }
      await loadLogs();
    });
  });
  $("clearRequestLogs").addEventListener("click", event => {
    if (!confirm(t("清空请求日志及调试明细？历史用量统计会保留。"))) return;
    busy(event.currentTarget, async () => { await api("/logs", { method: "DELETE" }); await loadLogs(); notify("请求与调试明细已清空"); });
  });
  $("resetUsage").addEventListener("click", event => {
    if (!confirm(t("永久删除全部历史用量统计并开始新的统计周期？保留的旧请求明细不会重新累计。"))) return;
    busy(event.currentTarget, async () => { await api("/stats", { method: "DELETE" }); await loadUsage(); notify("已开始新的统计周期"); });
  });
  const reloadFirstPage = () => { page = 1; loadLogs().catch(showError); };
  $("logSearch").addEventListener("input", () => { clearTimeout(searchTimer); searchTimer = setTimeout(reloadFirstPage, 250); });
  ["logStatus", "logModel", "logKey", "logThinking", "pageSize"].forEach(id => $(id).addEventListener("change", reloadFirstPage));
  $("applyRange").addEventListener("click", reloadFirstPage);
  $("prevPage").addEventListener("click", () => { if (page > 1) { page--; loadLogs().catch(showError); } });
  $("nextPage").addEventListener("click", () => { if (page < totalPages) { page++; loadLogs().catch(showError); } });
  document.querySelector(".plugin-nav").addEventListener("keydown", event => {
    if (!["ArrowLeft", "ArrowRight", "Home", "End"].includes(event.key)) return;
    event.preventDefault();
    const tabs = [...document.querySelectorAll("[data-view]")];
    let index = tabs.indexOf(document.activeElement);
    if (event.key === "Home") index = 0;
    else if (event.key === "End") index = tabs.length - 1;
    else index = (index + (event.key === "ArrowRight" ? 1 : -1) + tabs.length) % tabs.length;
    tabs[index].focus(); showView(tabs[index].dataset.view);
  });
  document.body.addEventListener("change", event => {
    const checkbox = event.target.closest("[data-select-model]");
    if (checkbox) { checkbox.checked ? selectedModels.add(checkbox.dataset.selectModel) : selectedModels.delete(checkbox.dataset.selectModel); updateSelection(); }
  });
  $("keyList").addEventListener("keydown", event => {
    const card = event.target.closest(".quota-pool[data-channel-key]");
    if (!card || (event.key !== "Enter" && event.key !== " ")) return;
    event.preventDefault();
    if (card.getAttribute("aria-disabled") !== "true") switchKeyChannel(card.dataset.channelKey, card.dataset.channel);
  });
  document.body.addEventListener("click", event => {
    const button = event.target.closest("button, .quota-pool[data-channel-key]");
    if (!button || button.disabled || button.getAttribute("aria-disabled") === "true") return;
    const data = button.dataset;
    const openMenu = button.closest(".key-more-menu");
    if (openMenu) openMenu.removeAttribute("open");
    if (data.close) $(data.close).close();
    if (data.view) showView(data.view);
    if (data.debugLog) busy(button, () => openDebugLog(data.debugLog));
    if (data.debugPane) { debugPane = data.debugPane; renderDebugPane(); }
    if (data.range) {
      range = data.range;
      document.querySelectorAll("[data-range]").forEach(item => item.setAttribute("aria-pressed", String(item.dataset.range === range)));
      $("customRange").classList.toggle("hidden", range !== "custom");
      if (range !== "custom") reloadFirstPage();
    }
    if (data.editProxy) openPoolProxy(snapshot.proxies.find(proxy => proxy.id === data.editProxy));
    if (data.deleteProxy && confirm(t("删除此代理？仍被绑定的代理需要先解除绑定。"))) busy(button,async () => {await api("/proxies",jsonOptions("DELETE",{id:data.deleteProxy}));await loadState(false);notify("代理已删除");});
    if (data.editKey) openKey(snapshot.keys.find(key => key.id === data.editKey));
    if (data.quotaKey) refreshKeyQuota(data.quotaKey, true);
    if (data.quotaCheck) busy(button, async () => {
      const result = await api("/keys/quota/check", jsonOptions("POST", { id: data.quotaCheck }));
      if (result.key) mergeQuotaKey(result.key);
      renderKeys();
      notify(quotaCheckMessage(result.check), !result.check.usable);
    });
    if (data.channelKey) switchKeyChannel(data.channelKey, data.channel);
    if (data.testKey) busy(button, async () => { const result = await api("/keys/test", jsonOptions("POST", { id: data.testKey })); notify(() => t("连接成功，可用 {0} 个模型", result.model_count)); });
    if (data.toggleKey) busy(button, async () => {
      const key = snapshot.keys.find(key => key.id === data.toggleKey);
      applyState(await api("/keys/toggle", jsonOptions("PATCH", { id: key.id, enabled: !key.enabled })));
    });
    if (data.deleteKey && confirm(t("删除此凭证？绑定它的模型将改为自动选择凭证。"))) busy(button, async () => { applyState(await api("/keys/delete", jsonOptions("DELETE", { id: data.deleteKey }))); notify("凭证已删除"); });
    if (data.editModel) openMapping(snapshot.models.find(model => model.id === data.editModel));
    if (data.toggleModel) busy(button, () => {
      const model = snapshot.models.find(item => item.id === data.toggleModel);
      return modelMutation("/models", jsonOptions("PATCH", { ids: [model.id], enabled: !model.enabled }));
    });
    if (data.deleteModel && confirm(t("删除此模型映射并从 CPA 模型列表移除？"))) busy(button, () => modelMutation("/models/delete", jsonOptions("DELETE", { id: data.deleteModel })));
    if (data.ruleEdit) openRequestRule(snapshot.request_edit.rules.find(rule => rule.id === data.ruleEdit));
    if (data.ruleToggle) busy(button, () => changeRequestRule(data.ruleToggle, "toggle"));
    if (data.ruleUp) busy(button, () => changeRequestRule(data.ruleUp, "up"));
    if (data.ruleDown) busy(button, () => changeRequestRule(data.ruleDown, "down"));
    if (data.ruleDelete && confirm(t("删除此请求编辑规则？"))) busy(button, () => changeRequestRule(data.ruleDelete, "delete"));
    if (data.previewImport) busy(button, async () => {
      $("previewDebugError").textContent = "";
      try { await importPreviewDebugRecord(data.previewImport, data.previewKind); }
      catch (error) { setError($("previewDebugError"), error.message); }
    });
    if (data.jsonInput) {
      try { setPreviewInputMode(data.jsonInput, data.jsonMode); $("requestPreviewError").textContent = ""; }
      catch (error) { setText($("requestPreviewError"), () => error instanceof SyntaxError ? t("请先修正输入 JSON，再切换折叠视图") : systemMessage(error.message)); }
    }
    if (data.formatJson) {
      try {
        const fields = previewInputs[data.formatJson];
        $(fields.input).value = BridgeJSON.format($(fields.input).value);
        if (!$(fields.structured).classList.contains("hidden")) setPreviewInputMode(data.formatJson, "tree");
        $("requestPreviewError").textContent = "";
      } catch (error) { setText($("requestPreviewError"), () => error instanceof SyntaxError ? t("输入 JSON 无效，无法格式化") : systemMessage(error.message)); }
    }
    if (data.jsonOutputMode) setPreviewResultMode(data.jsonOutputMode);
    if (data.jsonExpand) jsonViews.get(data.jsonExpand)?.expandAll();
    if (data.jsonCollapse) jsonViews.get(data.jsonCollapse)?.collapseAll();
  });
  document.addEventListener("click", event => {
    if (event.target.closest(".key-more-menu")) return;
    document.querySelectorAll(".key-more-menu[open]").forEach(menu => menu.removeAttribute("open"));
  });
  document.addEventListener("keydown", event => {
    if (event.key !== "Escape") return;
    document.querySelectorAll(".key-more-menu[open]").forEach(menu => menu.removeAttribute("open"));
  });
  BridgeI18n.start(() => {
    if (snapshot.request_edit) {
      renderRequestEdit(); renderDSMLRepair(); renderProxy(); renderKeys(); renderModels(); renderMappingKeys();
    }
    if (lastUsage) renderUsage(lastUsage);
    if (lastLogs) {
      const expanded = Array.from($("logRows").querySelectorAll("details"), item => item.open);
      renderLogs(lastLogs);
      $("logRows").querySelectorAll("details").forEach((item, index) => { item.open = expanded[index]; });
    }
    if (retentionSettings) renderRetention();
    if (lastDebugRecords) renderDebugRecords(lastDebugRecords);
    if ($("keyDialog").open) renderKeyProxyOptions($("keyProxy").dataset.initial === "native", $("keyProxy").value);
    if ($("requestRuleDialog").open) updateRequestRuleFields();
    if ($("modelDialog").open) updateImagePruningFields();
    if ($("debugDialog").open) renderDebugPane();
  });
  if (managementKey) connect(); else showAuth();
})();
