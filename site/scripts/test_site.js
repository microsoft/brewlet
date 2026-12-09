/* Copyright (c) Microsoft Corporation. Licensed under the MIT License. */
"use strict";

const assert = require("node:assert/strict");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const vm = require("node:vm");

const root = path.resolve(__dirname, "../..");
const html = fs.readFileSync(path.join(root, "site/index.html"), "utf8");
const schema = JSON.parse(fs.readFileSync(path.join(root, "conformance/launch.schema.json"), "utf8"));

test("specification Mermaid sequence diagram parses", async () => {
  const {default: mermaid} = await import("../notices/node_modules/mermaid/dist/mermaid.esm.min.mjs");
  const specification = fs.readFileSync(path.join(root, "specs/SPECIFICATION.md"), "utf8");
  const diagrams = [...specification.matchAll(/^```mermaid\s*\n(sequenceDiagram[\s\S]*?)^```/gm)];
  assert.ok(diagrams.length > 0, "specification contains no Mermaid sequence diagram");
  for (const [, diagram] of diagrams) await mermaid.parse(diagram);
});

async function diagramPage(sources, render, failViewerAt = -1) {
  let ready;
  const blobs = [];
  const errors = [];
  const revoked = [];
  const viewers = [];
  const blocks = sources.map(textContent => ({
    textContent,
    remove() { this.removed = true; },
    before(node) {
      if (node.tag === "figure") this.figure = node;
      else this.message = node;
    }
  }));
  const document = {
    readyState: "loading",
    querySelectorAll() { return blocks; },
    addEventListener(event, callback) { ready = callback; },
    createElement(tag) {
      return {
        tag, children: [], listeners: {},
        append(...children) { this.children.push(...children); },
        setAttribute(name, value) { this[name] = value; },
        addEventListener(event, callback) { this.listeners[event] = callback; },
        querySelector() { return {}; },
        remove() { this.removed = true; }
      };
    }
  };
  vm.runInNewContext(fs.readFileSync(path.join(root, "docs/javascripts/brewlet-mermaid.js"), "utf8"), {
    document, Blob,
    URL: {
      createObjectURL(blob) { blobs.push(blob); return `blob:diagram-${blobs.length}`; },
      revokeObjectURL(url) { revoked.push(url); }
    },
    mermaid: {initialize() {}, render},
    svgPanZoom() {
      if (blobs.length - 1 === failViewerAt) throw new Error("Cannot initialize viewer");
      const viewer = {
        zoom: 1, pan: {x: 0, y: 0},
        zoomIn() { this.zoom *= 2; },
        zoomOut() { this.zoom /= 2; },
        panBy({x, y}) { this.pan.x += x; this.pan.y += y; },
        resize() { return this; },
        fit() { this.zoom = 1; return this; },
        center() { this.pan = {x: 0, y: 0}; return this; },
        destroy() {}
      };
      viewers.push(viewer);
      return viewer;
    },
    ResizeObserver: class {
      observe() {}
      disconnect() {}
    },
    console: {error(...args) { errors.push(args); }}
  });
  await ready();
  return {blocks, blobs, errors, viewers, revoked};
}

test("interactive diagram controls zoom, pan, fit, and retain the original SVG link", async () => {
  const svg = '<svg xmlns="http://www.w3.org/2000/svg" width="100" height="200"></svg>';
  const {blocks, blobs, viewers} = await diagramPage(["first", "second"], async () => ({svg}));
  const [toolbar, viewport] = blocks[0].figure.children;
  const [zoomIn, zoomOut, fit, link] = toolbar.children;
  zoomIn.listeners.click();
  assert.equal(viewers[0].zoom, 2);
  assert.equal(viewers[1].zoom, 1);
  zoomOut.listeners.click();
  assert.equal(viewers[0].zoom, 1);
  let prevented = false;
  viewport.listeners.keydown({key: "ArrowRight", preventDefault() { prevented = true; }});
  assert.equal(prevented, true);
  assert.equal(viewers[0].pan.x, -50);
  fit.listeners.click();
  assert.deepEqual(viewers[0].pan, {x: 0, y: 0});
  viewport.listeners.keydown({key: "+", ctrlKey: true, preventDefault() { assert.fail("browser shortcut trapped"); }});
  viewport.listeners.keydown({key: "Tab", preventDefault() { assert.fail("focus navigation trapped"); }});
  assert.equal(viewers[0].zoom, 1);
  assert.equal(link.target, "_blank");
  assert.equal(link.rel, "noopener");
  assert.equal(link.href, "blob:diagram-1");
  assert.equal(blobs[0].type, "image/svg+xml");
  assert.equal(await blobs[0].text(), svg);
});

test("a failed diagram keeps its source and does not prevent other previews", async () => {
  const {blocks, errors} = await diagramPage(["invalid", "valid"], async (id, source) => {
    if (source === "invalid") throw new Error("Invalid diagram");
    return {svg: "<svg></svg>"};
  });
  assert.equal(blocks[0].textContent, "invalid");
  assert.equal(blocks[0].message.role, "alert");
  assert.match(blocks[0].message.textContent, /Could not render/);
  assert.ok(blocks[1].figure);
  assert.equal(errors.length, 1);
});

test("viewer initialization failure removes the partial viewer and restores source access", async () => {
  const {blocks, revoked} = await diagramPage(["first", "second"], async () => ({svg: "<svg></svg>"}), 0);
  assert.equal(blocks[0].figure.removed, true);
  assert.equal(blocks[0].removed, undefined);
  assert.equal(blocks[0].message.role, "alert");
  assert.deepEqual(revoked, ["blob:diagram-1"]);
  assert.equal(blocks[1].removed, true);
});

function element(id = "", dataset = {}) {
  const listeners = {};
  return {
    id, dataset, textContent: "",
    addEventListener(type, listener) { listeners[type] = listener; },
    click() { listeners.click(); },
    setAttribute() {},
    removeAttribute() {},
    toggleAttribute() {},
    replaceChildren() {},
    focus() {}
  };
}

function landingPage() {
  const tabs = [...html.matchAll(/<button\b([^>]*)>/g)].flatMap(([, attributes]) => {
    const language = attributes.match(/\bdata-language="([^"]+)"/);
    if (!language) return [];
    const id = attributes.match(/\bid="([^"]+)"/);
    assert.ok(id, `missing ID for ${language[1]} tab`);
    return [element(id[1], {language: language[1]})];
  });
  const elements = Object.fromEntries(
    ["site-nav", "example-panel", "launch-code", "package-code", "example-note", "copy-status"]
      .map(id => [id, element(id)])
  );
  elements["launch-code"].dataset.lang = "json";
  elements["package-code"].dataset.lang = "shell";
  const navigation = element();
  const menu = element();
  const document = {
    querySelector(selector) { return selector === ".navigation" ? navigation : menu; },
    querySelectorAll(selector) { return selector === "[data-language]" ? tabs : []; },
    getElementById(id) { return elements[id]; },
    addEventListener() {},
    createDocumentFragment() { return {append() {}}; },
    createElement() { return {}; },
    createTextNode(text) { return {textContent: text}; }
  };
  vm.runInNewContext(fs.readFileSync(path.join(root, "site/assets/js/site.js"), "utf8"), {
    document, navigator: {}
  });
  return {
    tabs,
    launch(language) {
      const tab = tabs.find(item => item.dataset.language === language);
      assert.ok(tab, `missing ${language} tab`);
      tab.click();
      return JSON.parse(elements["launch-code"].textContent);
    }
  };
}

test("language tabs produce supported launch descriptors", () => {
  const page = landingPage();
  const fields = schema.properties.process.properties;
  assert.ok(page.tabs.length > 0);
  for (const tab of page.tabs) {
    const launch = page.launch(tab.dataset.language);
    assert.equal(launch.schemaVersion, schema.properties.schemaVersion.const);
    assert.deepEqual(Object.keys(launch.process).filter(key => !Object.hasOwn(fields, key)), [],
      `${tab.dataset.language} has unsupported launch fields`);
    for (const field of ["command", "args"]) {
      if (field in launch.process) {
        assert.ok(Array.isArray(launch.process[field]));
        assert.ok(launch.process[field].every(value => typeof value === "string"));
      }
    }
  }
});

test("examples compose with their documented runtime entrypoints", () => {
  const page = landingPage();
  for (const [language, entrypoint, expected] of [
    ["python", ["/usr/bin/python3.13"], ["/usr/bin/python3.13", "/app/src/main.py"]],
    ["node", ["/nodejs/bin/node"], ["/nodejs/bin/node", "/app/src/server.js"]],
    ["java", ["/usr/jdk/bin/java"], ["/usr/jdk/bin/java", "-jar", "/app/app.jar"]]
  ]) {
    const {process} = page.launch(language);
    assert.deepEqual([...entrypoint, ...(process.command || []), ...(process.args || [])], expected);
  }
});

test("the initial example matches the Python tab", () => {
  const initial = html.match(/<code id="launch-code"[^>]*>([\s\S]*?)<\/code>/);
  assert.ok(initial);
  assert.deepEqual(JSON.parse(initial[1]), landingPage().launch("python"));
});
