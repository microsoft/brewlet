/* Copyright (c) Microsoft Corporation. Licensed under the MIT License. */
"use strict";
(() => {
  async function renderDiagrams() {
    const blocks = document.querySelectorAll("pre.brewlet-mermaid");
    if (!blocks.length) return;
    mermaid.initialize({
      startOnLoad: false,
      securityLevel: "strict",
      suppressErrorRendering: true,
      theme: "neutral",
      fontFamily: "Arial, sans-serif",
      flowchart: {useMaxWidth: false, htmlLabels: false},
      sequence: {useMaxWidth: false}
    });
    for (const [index, block] of [...blocks].entries()) {
      let url;
      let viewer;
      let observer;
      const figure = document.createElement("figure");
      try {
        const {svg} = await mermaid.render(`brewlet-diagram-${index}`, block.textContent);
        url = URL.createObjectURL(new Blob([svg], {type: "image/svg+xml"}));
        figure.className = "brewlet-diagram";
        const toolbar = document.createElement("div");
        toolbar.className = "brewlet-diagram-toolbar";
        toolbar.setAttribute("role", "group");
        toolbar.setAttribute("aria-label", `Diagram ${index + 1} controls`);
        const viewport = document.createElement("div");
        viewport.className = "brewlet-diagram-viewport";
        viewport.tabIndex = 0;
        viewport.setAttribute("role", "group");
        viewport.setAttribute("aria-label", `Interactive diagram ${index + 1}`);
        const hint = document.createElement("figcaption");
        hint.className = "brewlet-diagram-hint";
        hint.id = `brewlet-diagram-hint-${index}`;
        hint.textContent = "Drag to pan. Focus the diagram for arrow-key panning, + / - zoom, and 0 to fit.";
        viewport.setAttribute("aria-describedby", hint.id);
        viewport.innerHTML = svg;
        figure.append(toolbar, viewport, hint);
        block.before(figure);
        viewer = svgPanZoom(viewport.querySelector("svg"), {
          controlIconsEnabled: false,
          mouseWheelZoomEnabled: false,
          dblClickZoomEnabled: false,
          minZoom: 0.25,
          maxZoom: 20,
          zoomScaleSensitivity: 0.3,
          fit: true,
          center: true
        });
        const fit = () => viewer.resize().fit().center();
        for (const [label, action] of [
          ["Zoom in", () => viewer.zoomIn()],
          ["Zoom out", () => viewer.zoomOut()],
          ["Fit", fit]
        ]) {
          const button = document.createElement("button");
          button.type = "button";
          button.textContent = label;
          button.addEventListener("click", action);
          toolbar.append(button);
        }
        const link = document.createElement("a");
        link.href = url;
        link.target = "_blank";
        link.rel = "noopener";
        link.textContent = "Open SVG";
        link.setAttribute("aria-label", `Open diagram ${index + 1} as SVG in a new tab`);
        toolbar.append(link);
        viewport.addEventListener("keydown", event => {
          if (event.ctrlKey || event.metaKey || event.altKey) return;
          switch (event.key) {
            case "+": case "=": viewer.zoomIn(); break;
            case "-": viewer.zoomOut(); break;
            case "0": fit(); break;
            case "ArrowLeft": viewer.panBy({x: 50, y: 0}); break;
            case "ArrowRight": viewer.panBy({x: -50, y: 0}); break;
            case "ArrowUp": viewer.panBy({x: 0, y: 50}); break;
            case "ArrowDown": viewer.panBy({x: 0, y: -50}); break;
            default: return;
          }
          event.preventDefault();
        });
        observer = new ResizeObserver(() => viewer.resize());
        observer.observe(viewport);
        block.remove();
      } catch (error) {
        observer?.disconnect();
        viewer?.destroy();
        figure.remove();
        if (url) URL.revokeObjectURL(url);
        const message = document.createElement("p");
        message.setAttribute("role", "alert");
        message.textContent = "Could not render this diagram. Its Mermaid source is shown below.";
        block.before(message);
        console.error("Could not render Mermaid diagram.", error);
      }
    }
  }
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", renderDiagrams, {once: true});
  } else {
    void renderDiagrams();
  }
})();
