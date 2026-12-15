/*
 * GoDES Mermaid bootstrap.
 *
 * Material's built-in Mermaid component fetches Mermaid from a CDN at runtime,
 * which is unreliable here and does not re-render on a palette change. This
 * script uses the vendored Mermaid build, renders each fence into a closed
 * shadow root (the same isolation Material uses), and re-renders after instant
 * navigation and after a light/dark switch.
 */
(function () {
  "use strict";

  var MERMAID_CLASS = "godes-mermaid";
  var sources = new WeakMap();
  var sequence = 0;
  var queue = Promise.resolve();
  var scheme = null;

  /* Material's Mermaid stylesheet, driven by the site palette variables. */
  var themeCSS = [
    ".node circle,.node ellipse,.node path,.node polygon,.node rect{fill:var(--md-mermaid-node-bg-color);stroke:var(--md-mermaid-node-fg-color)}",
    "marker{fill:var(--md-mermaid-edge-color)!important}",
    ".edgeLabel .label rect{fill:#0000}",
    ".flowchartTitleText{fill:var(--md-mermaid-label-fg-color)}",
    ".label{color:var(--md-mermaid-label-fg-color);font-family:var(--md-mermaid-font-family)}",
    ".label foreignObject{overflow:visible;line-height:normal}",
    ".label div .edgeLabel{color:var(--md-mermaid-label-fg-color)}",
    ".classLabel .box,.edgeLabel,.edgeLabel p,.label div .edgeLabel{background-color:var(--md-mermaid-label-bg-color)}",
    ".edgeLabel,.edgeLabel p{color:var(--md-mermaid-edge-color);fill:var(--md-mermaid-label-bg-color)}",
    ".edgePath .path,.flowchart-link{stroke:var(--md-mermaid-edge-color)}",
    ".edgePath .arrowheadPath{fill:var(--md-mermaid-edge-color);stroke:none}",
    ".cluster rect{fill:var(--md-default-fg-color--lightest);stroke:var(--md-default-fg-color--lighter)}",
    ".cluster span{color:var(--md-mermaid-label-fg-color);font-family:var(--md-mermaid-font-family)}",
    "g #flowchart-circleEnd,g #flowchart-circleStart,g #flowchart-crossEnd,g #flowchart-crossStart,g #flowchart-pointEnd,g #flowchart-pointStart{stroke:none}",
    ".classDiagramTitleText,g.classGroup text{fill:var(--md-mermaid-label-fg-color)}",
    "g.classGroup line,g.classGroup rect{fill:var(--md-mermaid-node-bg-color);stroke:var(--md-mermaid-node-fg-color)}",
    ".cardinality,.classLabel .label,.nodeLabel,.nodeLabel p,g.classGroup text,g.stateGroup .state-title,text.actor>tspan{font-family:var(--md-mermaid-font-family)}",
    ".classLabel .box{opacity:1;fill:var(--md-mermaid-label-bg-color)}",
    ".cardinality,.classLabel .label{fill:var(--md-mermaid-label-fg-color)}",
    ".node .divider{stroke:var(--md-mermaid-node-fg-color)}",
    ".relation{stroke:var(--md-mermaid-edge-color)}",
    ".cardinality text{fill:inherit!important}",
    "defs marker.marker.composition.class path,defs marker.marker.dependency.class path,defs marker.marker.extension.class path{fill:var(--md-mermaid-edge-color)!important;stroke:var(--md-mermaid-edge-color)!important}",
    "defs marker.marker.aggregation.class path{fill:var(--md-mermaid-label-bg-color)!important;stroke:var(--md-mermaid-edge-color)!important}",
    ".statediagramTitleText{fill:var(--md-mermaid-label-fg-color)}",
    "g.stateGroup rect{fill:var(--md-mermaid-node-bg-color);stroke:var(--md-mermaid-node-fg-color)}",
    "g.stateGroup .state-title{fill:var(--md-mermaid-label-fg-color)!important}",
    "g.stateGroup .composit{fill:var(--md-mermaid-label-bg-color)}",
    ".nodeLabel,.nodeLabel p{color:var(--md-mermaid-label-fg-color)}",
    "a .nodeLabel{text-decoration:underline}",
    ".node circle.state-end,.node circle.state-start,.start-state{fill:var(--md-mermaid-edge-color);stroke:none}",
    ".end-state-inner,.end-state-outer{fill:var(--md-mermaid-edge-color)}",
    ".end-state-inner,.node circle.state-end{stroke:var(--md-mermaid-label-bg-color)}",
    ".transition{stroke:var(--md-mermaid-edge-color)}",
    "[id^=state-fork] rect,[id^=state-join] rect{fill:var(--md-mermaid-edge-color)!important;stroke:none!important}",
    ".statediagram-cluster.statediagram-cluster .inner{fill:var(--md-default-bg-color)}",
    ".statediagram-cluster rect{fill:var(--md-mermaid-node-bg-color);stroke:var(--md-mermaid-node-fg-color)}",
    ".statediagram-state rect.divider{fill:var(--md-default-fg-color--lightest);stroke:var(--md-default-fg-color--lighter)}",
    ".relationshipLine,defs #statediagram-barbEnd{stroke:var(--md-mermaid-edge-color)}",
    "[id^=entity] path,[id^=entity] rect{fill:var(--md-default-bg-color)}",
    "defs .marker.oneOrMore.er *,defs .marker.onlyOne.er *,defs .marker.zeroOrMore.er *,defs .marker.zeroOrOne.er *{stroke:var(--md-mermaid-edge-color)!important}",
    "text:not([class]):last-child{fill:var(--md-mermaid-label-fg-color)}",
    ".actor{fill:var(--md-mermaid-sequence-actor-bg-color);stroke:var(--md-mermaid-sequence-actor-border-color)}",
    "text.actor>tspan{fill:var(--md-mermaid-sequence-actor-fg-color)}",
    "line{stroke:var(--md-mermaid-sequence-actor-line-color)}",
    ".actor-man circle,.actor-man line{fill:var(--md-mermaid-sequence-actorman-bg-color);stroke:var(--md-mermaid-sequence-actorman-line-color)}",
    ".messageLine0,.messageLine1{stroke:var(--md-mermaid-sequence-message-line-color)}",
    ".note{fill:var(--md-mermaid-sequence-note-bg-color);stroke:var(--md-mermaid-sequence-note-border-color)}",
    ".loopText,.loopText>tspan,.messageText,.noteText>tspan{font-family:var(--md-mermaid-font-family)!important;stroke:none}",
    ".messageText{fill:var(--md-mermaid-sequence-message-fg-color)}",
    ".loopText,.loopText>tspan{fill:var(--md-mermaid-sequence-loop-fg-color)}",
    ".noteText>tspan{fill:var(--md-mermaid-sequence-note-fg-color)}",
    "#arrowhead path{fill:var(--md-mermaid-sequence-message-line-color);stroke:none}",
    ".loopLine{fill:var(--md-mermaid-sequence-loop-bg-color);stroke:var(--md-mermaid-sequence-loop-border-color)}",
    ".labelBox{fill:var(--md-mermaid-sequence-label-bg-color);stroke:none}",
    ".labelText,.labelText>span{font-family:var(--md-mermaid-font-family);fill:var(--md-mermaid-sequence-label-fg-color)}",
    ".sequenceNumber{fill:var(--md-mermaid-sequence-number-fg-color)}",
    "rect.rect{fill:var(--md-mermaid-sequence-box-bg-color);stroke:none}",
    "rect.rect+text.text{fill:var(--md-mermaid-sequence-box-fg-color)}",
    "defs #sequencenumber{fill:var(--md-mermaid-sequence-number-bg-color)!important}"
  ].join("");

  function configure() {
    window.mermaid.initialize({
      startOnLoad: false,
      securityLevel: "loose",
      themeCSS: themeCSS,
      sequence: {
        actorFontSize: "16px",
        messageFontSize: "16px",
        noteFontSize: "16px"
      }
    });
  }

  async function renderInto(host, source) {
    var result = await window.mermaid.render("godes-mermaid-" + sequence++, source);
    var svg = typeof result === "string" ? result : result.svg;
    var shadow = host.__godesShadow;
    if (!shadow) {
      shadow = host.attachShadow({ mode: "closed" });
      host.__godesShadow = shadow;
    }
    shadow.innerHTML = svg;
    var element = shadow.querySelector("svg");
    if (element) {
      element.style.maxWidth = "100%";
      element.style.height = "auto";
    }
    var bind = result && (result.bindFunctions || result.fn);
    if (bind) bind(shadow);
    host.__godesSvg = svg;
  }

  /* Open a rendered diagram full size in the same lightbox the site's images use. */
  function expand(host) {
    if (!host.__godesSvg || typeof window.GLightbox !== "function") return;
    var content = document.createElement("div");
    content.className = "godes-mermaid-zoom";
    content.innerHTML = host.__godesSvg;
    var box = window.GLightbox({
      elements: [{ content: content, width: "95vw", height: "auto" }],
      zoomable: false,
      draggable: false
    });
    box.on("close", function () {
      setTimeout(function () { box.destroy(); }, 0);
    });
    box.open();
  }

  async function renderAll(force) {
    var fences = Array.prototype.slice.call(
      document.querySelectorAll("pre." + MERMAID_CLASS)
    );
    var rendered = Array.prototype.slice.call(
      document.querySelectorAll("div." + MERMAID_CLASS)
    );
    if (!fences.length && !(force && rendered.length)) return;
    if (!window.mermaid) return;
    configure();

    for (var i = 0; i < fences.length; i++) {
      var pre = fences[i];
      var source = pre.textContent || "";
      var host = document.createElement("div");
      host.className = MERMAID_CLASS;
      host.setAttribute("role", "img");
      host.setAttribute("title", "Click to expand");
      host.addEventListener("click", expand.bind(null, host));
      var parent = pre.parentNode;
      parent.replaceChild(host, pre);
      try {
        await renderInto(host, source);
        sources.set(host, source);
      } catch (error) {
        parent.replaceChild(pre, host);
        console.error("GoDES: could not render mermaid diagram", error);
      }
    }

    if (force) {
      for (var j = 0; j < rendered.length; j++) {
        var diagram = rendered[j];
        var text = sources.get(diagram);
        if (text) {
          try {
            await renderInto(diagram, text);
          } catch (error) {
            console.error("GoDES: could not re-render mermaid diagram", error);
          }
        }
      }
    }
  }

  function schedule(force) {
    queue = queue
      .then(function () {
        return renderAll(force);
      })
      .catch(function (error) {
        console.error("GoDES: mermaid bootstrap failed", error);
      });
  }

  function boot() {
    var body = document.body;
    scheme = body.getAttribute("data-md-color-scheme");
    new MutationObserver(function () {
      var next = body.getAttribute("data-md-color-scheme");
      if (next && next !== scheme) {
        scheme = next;
        schedule(true);
      }
    }).observe(body, { attributes: true, attributeFilter: ["data-md-color-scheme"] });

    var subscribed = false;
    var attempts = 0;
    (function watchDocument() {
      if (!subscribed && window.document$ && typeof window.document$.subscribe === "function") {
        subscribed = true;
        window.document$.subscribe(function () {
          schedule(false);
        });
      } else if (!subscribed && attempts++ < 50) {
        setTimeout(watchDocument, 100);
      }
    })();

    schedule(false);
    if (document.fonts && document.fonts.ready) {
      document.fonts.ready.then(function () {
        schedule(true);
      });
    }
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", boot, { once: true });
  } else {
    boot();
  }
})();
