// The source messages are Simplified Chinese. Only plugin-owned UI copy is translated.
const BridgeI18n = (() => {
  const catalog = typeof module === "object" && module.exports
    ? require("./en.json") : JSON.parse(document.getElementById("englishMessages").textContent);
  const english = { ...catalog.messages, ...catalog.diagnostics };
  const storageKey = "cli-proxy-language";
  let locale = "zh-CN";
  const renderText = new WeakMap();
  const attributes = new Map();

  function storedLanguage(raw) {
    if (!raw) return "";
    let value;
    try {
      const parsed = JSON.parse(raw);
      value = parsed?.state?.language ?? parsed?.language ?? parsed;
    } catch { value = raw; }
    return typeof value === "string" && /^[a-z]{2,3}([-_][a-z0-9]+)*$/i.test(value) ? value : "";
  }

  function resolveLocale(panel, stored, browser) {
    const language = panel || storedLanguage(stored) || browser || "zh-CN";
    return /^zh(?:[-_]|$)/i.test(language) ? "zh-CN" : "en";
  }

  function t(source, ...values) {
    let message = source;
    if (locale === "en" && Object.hasOwn(english, source)) {
      message = english[source];
      if (typeof message === "object") message = Number(values[0]) === 1 ? message.one : message.other;
    }
    if (!values.length) return message;
    return message.replace(/\{(\d+)\}/g, (_, index) => values[index]);
  }

  // The management API and older stored logs contain these formatted messages.
  // Keep unknown upstream errors and user-supplied names verbatim.
  function systemMessage(source, depth = 0) {
    if (typeof source !== "string" || locale !== "en" || depth > 8) return source;
    if (Object.hasOwn(catalog.diagnostics, source)) return t(source);
    for (const [pattern, message, causeIndex] of serverFormats) {
      const match = pattern.exec(source);
      if (!match) continue;
      const values = match.slice(1);
      if (causeIndex !== undefined) values[causeIndex] = systemMessage(values[causeIndex], depth + 1);
      return t(message, ...values);
    }
    return source;
  }
  const serverFormats = [
    [/^规则 (\d+)（(.*)）：([\s\S]*)$/u, "规则 {0}（{1}）：{2}", 2],
    [/^规则 (\d+)：([\s\S]*)$/u, "规则 {0}：{1}", 1],
    [/^来源：([\s\S]*)$/u, "来源：{0}", 0],
    [/^最多保存 (\d+) 条规则$/u, "最多保存 {0} 条规则"],
    [/^额度暂不可用（HTTP (\d+)）$/u, "额度暂不可用（HTTP {0}）"],
    [/^请求失败（HTTP (\d+)）$/u, "请求失败（HTTP {0}）"],
    [/^所选原始请求使用 (.+) 协议；字段规则作用于 CPA 转换后的 Chat 请求，请点击“导入执行器输入”运行预览$/u,
      "所选原始请求使用 {0} 协议；字段规则作用于 CPA 转换后的 Chat 请求，请点击“导入执行器输入”运行预览"],
    [/^CPA 凭证同步失败，请重试保存或同步；已保存的插件配置保留：([\s\S]*)$/u,
      "CPA 凭证同步失败，请重试保存或同步；已保存的插件配置保留：{0}", 0],
    [/^不支持的统计参数：([\s\S]*)$/u, "不支持的统计参数：{0}"],
    [/^统计存储不可用：([\s\S]*)$/u, "统计存储不可用：{0}", 0],
    [/^历史统计暂不可用：([\s\S]*)$/u, "历史统计暂不可用：{0}", 0],
    [/^请求编辑失败：([\s\S]*)$/u, "请求编辑失败：{0}", 0],
    [/^DSML 修复模型名称过长（最多 (\d+) 字节）$/u, "DSML 修复模型名称过长（最多 {0} 字节）"],
    [/^DSML 修复仅支持 DeepSeek 模型：([\s\S]*)$/u, "DSML 修复仅支持 DeepSeek 模型：{0}"],
    [/^最多配置 (\d+) 个 DSML 修复模型$/u, "最多配置 {0} 个 DSML 修复模型"]
  ];

  function bindText(node, render) {
    renderText.set(node, render);
    node.data = render();
  }

  // Replacing or clearing a message also discards its previous binding.
  function setText(element, message) {
    const node = element.ownerDocument.createTextNode("");
    element.replaceChildren(node);
    bindText(node, typeof message === "function" ? message : () => t(message));
  }

  function setAttribute(element, name, message) {
    if (!attributes.has(element)) attributes.set(element, new Map());
    attributes.get(element).set(name, message);
    element.setAttribute(name, t(message));
  }

  function templateBindings(root) {
    // Capture the template once, before inserting API data or editable values.
    const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
    while (walker.nextNode()) {
      const node = walker.currentNode;
      if (node.parentElement.closest("script, style, textarea, pre, code")) continue;
      const original = node.data, source = original.trim();
      if (Object.hasOwn(english, source)) bindText(node, () => original.replace(source, () => t(source)));
    }
    for (const element of root.querySelectorAll("[aria-label], [title], [placeholder], [alt]")) {
      for (const name of ["aria-label", "title", "placeholder", "alt"]) {
        const source = element.getAttribute(name);
        if (source && Object.hasOwn(english, source)) setAttribute(element, name, source);
      }
    }
  }

  function start(onChange) {
    let hostRoot;
    try { if (window.parent !== window) hostRoot = window.parent.document.documentElement; } catch {}
    function read() {
      let stored;
      try { stored = localStorage.getItem(storageKey); } catch {}
      return resolveLocale(hostRoot?.lang, stored, navigator.languages?.[0] || navigator.language);
    }
    locale = document.documentElement.lang = read();
    templateBindings(document.body);
    function sync() {
      const next = read();
      if (next === locale) return;
      locale = document.documentElement.lang = next;
      const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT);
      while (walker.nextNode()) {
        const node = walker.currentNode, render = renderText.get(node);
        if (render) node.data = render();
      }
      for (const [element, messages] of attributes) {
        for (const [name, message] of messages) element.setAttribute(name, t(message));
      }
      onChange();
    }
    if (hostRoot) {
      const observer = new MutationObserver(sync);
      observer.observe(hostRoot, { attributes: true, attributeFilter: ["lang"] });
      window.addEventListener("pagehide", event => { if (!event.persisted) observer.disconnect(); });
    }
    window.addEventListener("storage", event => { if (event.key === storageKey || event.key === null) sync(); });
    window.addEventListener("languagechange", sync);
    window.addEventListener("pageshow", sync);
  }

  return { get locale() { return locale; }, t, start, resolveLocale, systemMessage, setText, setAttribute };
})();
if (typeof module === "object" && module.exports) module.exports = BridgeI18n;
