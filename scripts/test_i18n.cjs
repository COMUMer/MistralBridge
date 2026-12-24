const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const { test } = require("node:test");
const vm = require("node:vm");
const { resolveLocale } = require("../web/i18n.js");
const catalog = require("../web/en.json");
const english = { ...catalog.messages, ...catalog.diagnostics };
const web = name => fs.readFileSync(path.join(__dirname, "../web", name), "utf8");

test("active panel, saved panel setting and browser preference take precedence in that order", () => {
  for (const saved of ['{"state":{"language":"en"},"version":0}', '{"language":"en"}', '"en"', "en-US"]) {
    assert.equal(resolveLocale("", saved, "zh-CN"), "en");
    assert.equal(resolveLocale("zh-TW", saved, "en"), "zh-CN");
  }
  assert.equal(resolveLocale("en", "zh-CN", "zh-CN"), "en");
  assert.equal(resolveLocale("", '"zh-Hant"', "en"), "zh-CN");
  for (const broken of ["", "{", "null", '{"unexpected":"en"}', '{"state":{"language":123}}']) {
    assert.equal(resolveLocale("", broken, "zh-HK"), "zh-CN");
  }
  assert.equal(resolveLocale("", "", "en-GB"), "en");
  assert.equal(resolveLocale("ru", "", "zh-CN"), "en");
});

test("every template label, accessible name and UI message has an English translation", () => {
  function covered(source) {
    if (/\p{Script=Han}/u.test(source)) assert.ok(Object.hasOwn(english, source), source);
  }
  const html = web("index.html").replace(/<(script|style|textarea)\b[^>]*>[\s\S]*?<\/\1>/gi, "");
  for (const match of html.matchAll(/>([^<>]+)</g)) covered(match[1].trim());
  for (const match of html.matchAll(/\b(?:aria-label|placeholder|title|alt)="([^"]+)"/g)) covered(match[1]);
  for (const file of ["app.js", "i18n.js", "charts.js", "json.js"]) {
    for (const match of web(file).matchAll(/\bt\(("(?:[^"\\]|\\.)*")/g)) covered(JSON.parse(match[1]));
  }
  const slots = text => [...new Set(text.match(/\{\d+\}/g) || [])].sort();
  for (const [source, entry] of Object.entries(english)) {
    for (const value of typeof entry === "string" ? [entry] : [entry.one, entry.other]) {
      assert.ok(value && !/\p{Script=Han}/u.test(value), source);
    }
    assert.deepEqual(slots(typeof entry === "string" ? entry : entry.other), slots(source), source);
  }
});

test("standalone storage changes retranslate messages, plurals and nested API errors", () => {
  const window = new EventTarget();
  window.parent = window;
  const document = {
    documentElement: {}, body: { querySelectorAll: () => [] },
    createTreeWalker: () => ({ nextNode: () => false })
  };
  let stored = "en", changes = 0;
  const api = vm.runInNewContext(web("i18n.js") + "\nBridgeI18n", {
    module: { exports: {} }, require: () => catalog, window, document, NodeFilter: { SHOW_TEXT: 4 },
    localStorage: { getItem: key => key === "cli-proxy-language" ? stored : null },
    navigator: { languages: ["zh-CN"] }
  });
  api.start(() => changes++);
  assert.equal(document.documentElement.lang, "en");
  assert.equal(api.t("{0} 个凭证", 1), "1 credential");
  assert.equal(api.t("{0} 个凭证", "2,000"), "2,000 credentials");
  const reason = "规则 2（用户名称 {0}）：来源：标头名称无效";
  assert.equal(api.systemMessage(reason), "Rule 2 (用户名称 {0}): Source: Invalid header name.");
  assert.equal(api.systemMessage("编辑"), "编辑");
  assert.equal(api.systemMessage("upstream diagnostic 用户数据"), "upstream diagnostic 用户数据");
  assert.equal(api.systemMessage("请提供 DSML 修复开关或模型列表"), "Provide a DSML repair switch or model list.");
  assert.equal(api.systemMessage("启用 DSML 修复时必须填写目标上游模型"), "Enter the target upstream model when enabling DSML repair.");
  assert.equal(api.systemMessage("DSML 修复模型名称过长（最多 200 字节）"), "DSML repair model names can be at most 200 bytes.");
  assert.equal(api.systemMessage("DSML 修复仅支持 DeepSeek 模型：mistral-large"), "DSML repair only supports DeepSeek models: mistral-large.");
  assert.equal(api.systemMessage("最多配置 64 个 DSML 修复模型"), "At most 64 DSML repair models can be configured.");
  assert.equal(api.t("代理池 · {0}", "编辑 {1}"), "Proxy pool · 编辑 {1}");

  stored = "zh-CN";
  window.dispatchEvent(Object.assign(new Event("storage"), { key: "unrelated" }));
  assert.equal(changes, 0);
  window.dispatchEvent(Object.assign(new Event("storage"), { key: "cli-proxy-language" }));
  assert.equal(document.documentElement.lang, "zh-CN");
  assert.equal(api.t("{0} 个凭证", 1), "1 个凭证");
  assert.equal(api.systemMessage(reason), reason);
  assert.equal(changes, 1);
});

