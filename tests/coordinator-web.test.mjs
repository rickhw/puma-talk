import test from "node:test";
import assert from "node:assert/strict";
import { readFile } from "node:fs/promises";
import vm from "node:vm";
const source = await readFile(
  new URL("../web/app.js", import.meta.url),
  "utf8",
);
function context() {
  const nodes = new Map([
    ["#close-dialog", {}],
    ["#enrollment", { open: false }],
    ["#notice", {}],
  ]);
  const calls = [];
  const c = vm.createContext({
    document: {
      querySelector: (q) => nodes.get(q),
      querySelectorAll: () => [],
      hidden: true,
    },
    window: { addEventListener() {} },
    location: {
      origin: "https://archive.example.org",
      href: "https://archive.example.org/interviews/stable-slug/",
      pathname: "/interviews/stable-slug/",
      search: "",
      hash: "",
    },
    history: {
      replaceState(...v) {
        calls.push(v);
      },
    },
    URL,
    URLSearchParams,
    Intl,
    console,
    setTimeout,
    clearTimeout,
    setInterval() {},
    fetch: async () => ({
      ok: true,
      status: 200,
      json: async () => ({ user: {}, authenticated: false }),
    }),
  });
  vm.runInContext(source.replace(/\nstart\(\);/, "\n"), c);
  return { c, nodes, calls };
}
test("new reader escapes source text and rejects executable source URLs", () => {
  const { c } = context();
  assert.equal(
    vm.runInContext(`esc('<script>"&')`, c),
    "&lt;script&gt;&quot;&amp;",
  );
  assert.equal(vm.runInContext(`safeURL('javascript:alert(1)')`, c), "#");
  const html = vm.runInContext(
    `card({id:'4dIMaWvxlug',slug:'stable-slug',title:'<img src=x onerror=alert(1)>',status:'complete',keywords:['<script>'],article:{lead:'<script>'},statistics:{views:null}})`,
    c,
  );
  assert.ok(!html.includes("<script>"));
  assert.ok(!html.includes("<img src=x"));
  assert.match(html, /href="\/interviews\/stable-slug\/"/);
});
test("timestamp seeks reuse the existing player and preserve the fixed article URL", () => {
  const { c, nodes, calls } = context();
  const seeks = [];
  c.seekTest = (...args) => seeks.push(args);
  vm.runInContext(
    `ytPlayer={seekTo:(...a)=>seekTest(...a),playVideo:()=>{}};currentVideo={id:'4dIMaWvxlug'};seek(63.2);seek(9)`,
    c,
  );
  assert.deepEqual(seeks, [
    [63.2, true],
    [9, true],
  ]);
  assert.equal(calls.length, 2);
  assert.equal(calls[0][2].pathname, "/interviews/stable-slug/");
  assert.equal(calls[0][2].searchParams.get("t"), "63.2");
  assert.equal(nodes.has("#player"), false);
});
test("direct links cannot expose management views to readers", async () => {
  const { c, nodes } = context();
  nodes.set("#view", {});
  vm.runInContext(`location.pathname='/';location.hash='#nodes'`, c);
  await vm.runInContext("render()", c);
  assert.match(nodes.get("#view").innerHTML, /此頁限管理員/);
  assert.ok(!nodes.get("#view").innerHTML.includes("產生註冊碼"));
});
