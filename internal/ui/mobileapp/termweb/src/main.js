import { Terminal } from "@xterm/xterm";
import { FitAddon } from "@xterm/addon-fit";
import { SearchAddon } from "@xterm/addon-search";
import { WebLinksAddon } from "@xterm/addon-web-links";

const params = new URLSearchParams(window.location.search);
const sessionID = params.get("sid") || "";

let stickyCtrl = false;
let stickyAlt = false;
let currentFontSize = 13;
let lastCols = 0;
let lastRows = 0;

function encodeBase64(str) {
  const bytes = new TextEncoder().encode(str);
  let bin = "";
  const chunk = 0x8000;
  for (let i = 0; i < bytes.length; i += chunk) {
    bin += String.fromCharCode(...bytes.subarray(i, i + chunk));
  }
  return btoa(bin);
}

function decodeBase64Bytes(b64) {
  if (!b64) return new Uint8Array(0);
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) {
    out[i] = bin.charCodeAt(i);
  }
  return out;
}

function callGo(method, ...args) {
  if (window.mygo && typeof window.mygo.call === "function") {
    return window.mygo.call(method, ...args).catch(() => {});
  }
  return Promise.resolve();
}

function applyStickyModifiers(data) {
  if (!data || (!stickyCtrl && !stickyAlt)) {
    return data;
  }
  let out = data;
  let consumed = false;
  if (data.length === 1) {
    const ch = data;
    const code = ch.charCodeAt(0);
    if (stickyCtrl) {
      if ((code >= 65 && code <= 90) || (code >= 97 && code <= 122)) {
        out = String.fromCharCode(ch.toUpperCase().charCodeAt(0) - 64);
        consumed = true;
      } else if (ch === "[" || ch === "3") {
        out = "\x1b";
        consumed = true;
      } else if (ch === "\\" || ch === "4") {
        out = "\x1c";
        consumed = true;
      } else if (ch === "]" || ch === "5") {
        out = "\x1d";
        consumed = true;
      } else if (ch === "^" || ch === "6") {
        out = "\x1e";
        consumed = true;
      } else if (ch === "_" || ch === "7") {
        out = "\x1f";
        consumed = true;
      } else if (ch === " " || ch === "@") {
        out = "\x00";
        consumed = true;
      }
    }
    if (stickyAlt) {
      out = "\x1b" + out;
      consumed = true;
    }
  }
  if (consumed) {
    stickyCtrl = false;
    stickyAlt = false;
    callGo("MobileTerm.ClearModifiers", sessionID);
  }
  return out;
}

const defaultTheme = {
  background: "#18181B",
  foreground: "#F4F4F5",
  cursor: "#2DD4BF",
  cursorAccent: "#18181B",
  selectionBackground: "rgba(45, 212, 191, 0.28)",
  black: "#27272A",
  red: "#F87171",
  green: "#34D399",
  yellow: "#FBBF24",
  blue: "#60A5FA",
  magenta: "#C084FC",
  cyan: "#2DD4BF",
  white: "#E4E4E7",
  brightBlack: "#71717A",
  brightRed: "#FCA5A5",
  brightGreen: "#6EE7B7",
  brightYellow: "#FDE68A",
  brightBlue: "#93C5FD",
  brightMagenta: "#D8B4FE",
  brightCyan: "#5EEAD4",
  brightWhite: "#FAFAFA",
};

const term = new Terminal({
  allowProposedApi: true,
  convertEol: false,
  cursorBlink: true,
  cursorStyle: "bar",
  fontFamily: '"JetBrainsMono Nerd Font Mono", "HarmonyOS Sans", monospace',
  fontSize: currentFontSize,
  lineHeight: 1.05,
  letterSpacing: 0,
  scrollback: 5000,
  smoothScrollDuration: 90,
  theme: defaultTheme,
});

const fitAddon = new FitAddon();
const searchAddon = new SearchAddon();
const webLinksAddon = new WebLinksAddon((_event, uri) => {
  callGo("MobileTerm.OpenURL", sessionID, uri);
});

term.loadAddon(fitAddon);
term.loadAddon(searchAddon);
term.loadAddon(webLinksAddon);

const searchDecorations = {
  matchBackground: "#F59E0B55",
  matchBorder: "#F59E0B88",
  matchOverviewRuler: "#F59E0B",
  activeMatchBackground: "#2DD4BF88",
  activeMatchBorder: "#2DD4BF",
  activeMatchColorOverviewRuler: "#2DD4BF",
};

if (typeof searchAddon.onDidChangeResults === "function") {
  searchAddon.onDidChangeResults((ev) => {
    const idx = ev && typeof ev.resultIndex === "number" ? ev.resultIndex : -1;
    const cnt = ev && typeof ev.resultCount === "number" ? ev.resultCount : 0;
    callGo("MobileTerm.SearchResults", sessionID, idx, cnt);
  });
}

const root = document.getElementById("term-root");
term.open(root);

function syncSize(force = false) {
  try {
    fitAddon.fit();
  } catch {
    return;
  }
  const cols = term.cols || 80;
  const rows = term.rows || 24;
  if (force || cols !== lastCols || rows !== lastRows) {
    lastCols = cols;
    lastRows = rows;
    callGo("MobileTerm.Resize", sessionID, cols, rows);
  }
}

let fitTimer = 0;
function scheduleFit(force = false) {
  if (fitTimer) clearTimeout(fitTimer);
  fitTimer = setTimeout(() => {
    fitTimer = 0;
    syncSize(force);
  }, 40);
}

function refreshFontMetrics() {
  try {
    term._core?._charSizeService?.measure?.();
  } catch {}
  try {
    term._core?._renderService?.handleDevicePixelRatioChange?.();
  } catch {}
  if (typeof term.clearTextureAtlas === "function") {
    try {
      term.clearTextureAtlas();
    } catch {}
  }
  scheduleFit(true);
}

function loadFontsAndRefresh(family, size) {
  if (!document.fonts || typeof document.fonts.load !== "function") {
    refreshFontMetrics();
    return;
  }
  const fam =
    family ||
    term.options.fontFamily ||
    '"JetBrainsMono Nerd Font Mono", "HarmonyOS Sans", monospace';
  const sz = size || currentFontSize;
  Promise.allSettled([
    document.fonts.load(`400 ${sz}px ${fam}`),
    document.fonts.load(`700 ${sz}px ${fam}`),
    document.fonts.load(`400 ${sz}px "HarmonyOS Sans"`, "中"),
    document.fonts.load(`700 ${sz}px "HarmonyOS Sans"`, "中"),
    document.fonts.ready,
  ]).then(() => refreshFontMetrics());
}

if (document.fonts) {
  if (typeof document.fonts.addEventListener === "function") {
    document.fonts.addEventListener("loadingdone", () => refreshFontMetrics());
  }
  loadFontsAndRefresh(term.options.fontFamily, currentFontSize);
}

const ro = new ResizeObserver(() => scheduleFit(false));
ro.observe(root);
window.addEventListener("resize", () => scheduleFit(false));
if (window.visualViewport) {
  window.visualViewport.addEventListener("resize", () => scheduleFit(false));
}

// Forward user keyboard input with mobile sticky modifier support.
term.onData((data) => {
  const transformed = applyStickyModifiers(data);
  callGo("MobileTerm.Send", sessionID, encodeBase64(transformed));
});

term.onBinary((data) => {
  const bytes = new Uint8Array(data.length);
  for (let i = 0; i < data.length; i++) {
    bytes[i] = data.charCodeAt(i) & 0xff;
  }
  let bin = "";
  for (let i = 0; i < bytes.length; i++) bin += String.fromCharCode(bytes[i]);
  callGo("MobileTerm.Send", sessionID, btoa(bin));
});

// Track OSC 7 working directory updates for SFTP follow mode.
term.parser.registerOscHandler(7, (data) => {
  try {
    const u = new URL(data);
    if (u.protocol === "file:" && u.pathname) {
      callGo("MobileTerm.CWD", sessionID, decodeURIComponent(u.pathname));
    }
  } catch {
    if (data && data.startsWith("/")) {
      callGo("MobileTerm.CWD", sessionID, data);
    }
  }
  return false;
});

// Track terminal title updates (OSC 0 / 2).
term.onTitleChange((title) => {
  if (title) {
    callGo("MobileTerm.Title", sessionID, title);
  }
});

// Two-finger pinch-to-zoom font size adjustment.
let pinchStartDist = 0;
let pinchStartSize = currentFontSize;
root.addEventListener(
  "touchstart",
  (ev) => {
    if (ev.touches.length === 2) {
      const dx = ev.touches[0].clientX - ev.touches[1].clientX;
      const dy = ev.touches[0].clientY - ev.touches[1].clientY;
      pinchStartDist = Math.hypot(dx, dy);
      pinchStartSize = currentFontSize;
    }
  },
  { passive: true }
);

root.addEventListener(
  "touchmove",
  (ev) => {
    if (ev.touches.length === 2 && pinchStartDist > 0) {
      const dx = ev.touches[0].clientX - ev.touches[1].clientX;
      const dy = ev.touches[0].clientY - ev.touches[1].clientY;
      const dist = Math.hypot(dx, dy);
      const scale = dist / pinchStartDist;
      const next = Math.max(10, Math.min(24, Math.round(pinchStartSize * scale)));
      if (next !== currentFontSize) {
        currentFontSize = next;
        term.options.fontSize = next;
        scheduleFit(true);
        callGo("MobileTerm.FontSizeChanged", sessionID, next);
      }
    }
  },
  { passive: true }
);

root.addEventListener(
  "touchend",
  () => {
    pinchStartDist = 0;
  },
  { passive: true }
);

function applyConfig(cfg) {
  if (!cfg) return;
  let metricsChanged = false;
  let fontChanged = false;
  if (typeof cfg.fontFamily === "string" && cfg.fontFamily.trim()) {
    const nextFontFamily = cfg.fontFamily.trim();
    if (term.options.fontFamily !== nextFontFamily) {
      term.options.fontFamily = nextFontFamily;
      metricsChanged = true;
      fontChanged = true;
    }
  }
  if (typeof cfg.fontSize === "number" && cfg.fontSize >= 10 && cfg.fontSize <= 24) {
    if (currentFontSize !== cfg.fontSize) {
      fontChanged = true;
    }
    currentFontSize = cfg.fontSize;
    term.options.fontSize = currentFontSize;
    metricsChanged = true;
  }
  if (typeof cfg.lineHeight === "number" && cfg.lineHeight >= 1.0 && cfg.lineHeight <= 1.6) {
    term.options.lineHeight = cfg.lineHeight;
    metricsChanged = true;
  }
  if (typeof cfg.letterSpacing === "number" && cfg.letterSpacing >= -1 && cfg.letterSpacing <= 3) {
    term.options.letterSpacing = Math.round(cfg.letterSpacing);
    metricsChanged = true;
  }
  if (typeof cfg.paddingX === "number" && cfg.paddingX >= 0 && cfg.paddingX <= 32) {
    document.documentElement.style.setProperty("--term-pad-x", `${Math.round(cfg.paddingX)}px`);
  }
  if (typeof cfg.paddingY === "number" && cfg.paddingY >= 0 && cfg.paddingY <= 32) {
    document.documentElement.style.setProperty("--term-pad-y", `${Math.round(cfg.paddingY)}px`);
  }
  if (cfg.cursorStyle === "block" || cfg.cursorStyle === "bar" || cfg.cursorStyle === "underline") {
    term.options.cursorStyle = cfg.cursorStyle;
  }
  if (typeof cfg.cursorBlink === "boolean") {
    term.options.cursorBlink = cfg.cursorBlink;
  }
  if (typeof cfg.scrollback === "number" && cfg.scrollback >= 500 && cfg.scrollback <= 20000) {
    term.options.scrollback = Math.round(cfg.scrollback);
  }
  if (cfg.theme) {
    term.options.theme = { ...defaultTheme, ...cfg.theme };
    if (cfg.theme.background) {
      document.documentElement.style.background = cfg.theme.background;
      document.body.style.background = cfg.theme.background;
    }
  }
  if (metricsChanged) {
    refreshFontMetrics();
    if (fontChanged) {
      loadFontsAndRefresh(term.options.fontFamily, currentFontSize);
    }
  } else {
    scheduleFit(true);
  }
}

function handleCommand(cmd) {
  if (!cmd || (cmd.sid && cmd.sid !== sessionID)) return;
  switch (cmd.op) {
    case "modifiers":
      stickyCtrl = !!cmd.ctrl;
      stickyAlt = !!cmd.alt;
      break;
    case "focus":
      term.focus();
      break;
    case "blur":
      term.blur();
      break;
    case "clear":
      term.clear();
      break;
    case "reset":
      term.reset();
      break;
    case "scrollBottom":
      term.scrollToBottom();
      break;
    case "selectAll":
      term.selectAll();
      break;
    case "copy": {
      const sel = term.getSelection();
      callGo("MobileTerm.CopyResult", sessionID, sel || "");
      break;
    }
    case "searchNext":
      if (cmd.query) {
        searchAddon.findNext(cmd.query, {
          incremental: !!cmd.incremental,
          decorations: searchDecorations,
        });
      } else {
        searchAddon.clearDecorations();
        callGo("MobileTerm.SearchResults", sessionID, -1, 0);
      }
      break;
    case "searchPrev":
      if (cmd.query) {
        searchAddon.findPrevious(cmd.query, {
          decorations: searchDecorations,
        });
      } else {
        searchAddon.clearDecorations();
        callGo("MobileTerm.SearchResults", sessionID, -1, 0);
      }
      break;
    case "searchClear":
      searchAddon.clearDecorations();
      callGo("MobileTerm.SearchResults", sessionID, -1, 0);
      break;
    case "fit":
      scheduleFit(true);
      break;
  }
}

function wireMyGoEvents() {
  if (!window.mygo || typeof window.mygo.on !== "function") {
    setTimeout(wireMyGoEvents, 30);
    return;
  }
  window.mygo.on("mewo:term:out", (ev) => {
    if (!ev || (ev.sid && ev.sid !== sessionID)) return;
    const bytes = decodeBase64Bytes(ev.data);
    if (bytes.length > 0) {
      term.write(bytes);
    }
  });
  window.mygo.on("mewo:term:config", (ev) => {
    if (!ev || (ev.sid && ev.sid !== sessionID)) return;
    applyConfig(ev);
  });
  window.mygo.on("mewo:term:cmd", (ev) => {
    handleCommand(ev);
  });

  syncSize(true);
  callGo("MobileTerm.Ready", sessionID, term.cols || 80, term.rows || 24);
}

wireMyGoEvents();
