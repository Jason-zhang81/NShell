'use strict';

/* ============================================================
   NShell frontend
   - talks to the Go backend over HTTP + a WebSocket per terminal
   - one xterm.js instance per pane
   ============================================================ */

const TOKEN = new URLSearchParams(location.search).get('token') || '';
const api = (p) => p + (p.includes('?') ? '&' : '?') + 'token=' + encodeURIComponent(TOKEN);

// ---------- tiny helpers ----------
const $ = (sel) => document.querySelector(sel);
const $$ = (sel) => Array.from(document.querySelectorAll(sel));
const el = (tag, cls, text) => {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (text != null) n.textContent = text;
  return n;
};

let toastTimer = null;
function toast(msg, kind) {
  const t = $('#toast');
  t.textContent = msg;
  t.className = kind || '';
  t.classList.remove('hidden');
  clearTimeout(toastTimer);
  toastTimer = setTimeout(() => t.classList.add('hidden'), kind === 'err' ? 6000 : 2600);
}

async function apiGet(path) {
  const r = await fetch(api(path));
  if (!r.ok) throw new Error((await r.text()) || r.statusText);
  return r.json();
}
async function apiSend(method, path, body) {
  const r = await fetch(api(path), {
    method,
    headers: { 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const text = await r.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch { data = text; }
  if (!r.ok) throw new Error((data && data.error) || text || r.statusText);
  return data;
}

// ---------- global state ----------
const state = {
  settings: null,
  sessions: [],
  tree: null,
  groups: [],
  tabs: [],        // {id, title, proto, ws, term, fit, search, pane, connected}
  activeTab: null,
  panes: [{ id: 'pane-0', tabs: [], activeId: null }],
  splitMode: null, // null | 'row' | 'col'
  broadcastMode: false,
  broadcastSelected: new Set(),
  shells: [],
  keysDir: '',
};

// ============================================================
//  Terminal handling
// ============================================================

const SCHEMES = {
  xterm: {
    background: '#000000', foreground: '#e5e5e5', cursor: '#ffffff',
    black: '#000000', red: '#cd0000', green: '#00cd00', yellow: '#cdcd00',
    blue: '#0000ee', magenta: '#cd00cd', cyan: '#00cdcd', white: '#e5e5e5',
    brightBlack: '#7f7f7f', brightRed: '#ff0000', brightGreen: '#00ff00',
    brightYellow: '#ffff00', brightBlue: '#5c5cff', brightMagenta: '#ff00ff',
    brightCyan: '#00ffff', brightWhite: '#ffffff', selectionBackground: '#3390ff66',
  },
  solarized: {
    background: '#002b36', foreground: '#839496', cursor: '#93a1a1',
    black: '#073642', red: '#dc322f', green: '#859900', yellow: '#b58900',
    blue: '#268bd2', magenta: '#d33682', cyan: '#2aa198', white: '#eee8d5',
    brightBlack: '#002b36', brightRed: '#cb4b16', brightGreen: '#586e75',
    brightYellow: '#657b83', brightBlue: '#839496', brightMagenta: '#6c71c4',
    brightCyan: '#93a1a1', brightWhite: '#fdf6e3', selectionBackground: '#268bd255',
  },
  monokai: {
    background: '#272822', foreground: '#f8f8f2', cursor: '#f8f8f0',
    black: '#272822', red: '#f92672', green: '#a6e22e', yellow: '#f4bf75',
    blue: '#66d9ef', magenta: '#ae81ff', cyan: '#a1efe4', white: '#f8f8f2',
    brightBlack: '#75715e', brightRed: '#f92672', brightGreen: '#a6e22e',
    brightYellow: '#f4bf75', brightBlue: '#66d9ef', brightMagenta: '#ae81ff',
    brightCyan: '#a1efe4', brightWhite: '#f9f8f5', selectionBackground: '#49483e',
  },
  dracula: {
    background: '#282a36', foreground: '#f8f8f2', cursor: '#f8f8f2',
    black: '#21222c', red: '#ff5555', green: '#50fa7b', yellow: '#f1fa8c',
    blue: '#bd93f9', magenta: '#ff79c6', cyan: '#8be9fd', white: '#f8f8f2',
    brightBlack: '#6272a4', brightRed: '#ff6e6e', brightGreen: '#69ff94',
    brightYellow: '#ffffa5', brightBlue: '#d6acff', brightMagenta: '#ff92df',
    brightCyan: '#a4ffff', brightWhite: '#ffffff', selectionBackground: '#44475a',
  },
};

function makeTerm(settings) {
  const scheme = SCHEMES[settings.colorScheme] || SCHEMES.xterm;
  const term = new Terminal({
    fontFamily: `"${settings.fontFamily || 'Consolas'}", "Microsoft YaHei Mono", "Microsoft YaHei", monospace`,
    fontSize: settings.fontSize || 15,
    lineHeight: settings.lineHeight || 1.0,
    letterSpacing: 0,
    cursorBlink: !!settings.cursorBlink,
    cursorStyle: 'block',
    scrollback: settings.scrollback || 5000,
    allowProposedApi: true,
    convertEol: false,
    theme: scheme,
    windowsPty: { backend: 'conpty' },
    // Windows: keep Alt+key for the shell, let Ctrl+Shift+key reach our
    // shortcuts instead of the terminal.
    macOptionIsMeta: false,
    rightClickSelectsWord: false,
  });
  // Keyboard policy inside the terminal:
  //   Ctrl+C         -> send 0x03 (SIGINT) to the shell. Browsers would
  //                     otherwise treat it as "copy" and swallow it.
  //   Ctrl+Shift+C   -> copy the current selection, do not touch the shell.
  //   Ctrl+Shift+V   -> paste from the clipboard.
  // xterm calls this before its own handling; returning false means
  // "handled, do nothing further", true means "let xterm process it".
  term.attachCustomKeyEventHandler((ev) => {
    if (ev.type !== 'keydown' || !ev.ctrlKey) return true;
    const key = ev.key ? ev.key.toLowerCase() : '';
    if (ev.shiftKey) {
      if (key === 'c') {
        const sel = term.getSelection();
        if (sel) navigator.clipboard.writeText(sel).catch(() => {});
        return false;
      }
      if (key === 'v') {
        navigator.clipboard.readText().then((text) => {
          if (text) term.paste(text);
        }).catch(() => {});
        return false;
      }
      return true;
    }
    // Bare Ctrl+C: let xterm emit the control character (0x03).
    if (key === 'c' && !ev.altKey) return true;
    return true;
  });

  const fit = new FitAddon.FitAddon();
  const search = new SearchAddon.SearchAddon();
  // Live match counter: the addon reports {resultIndex, resultCount}.
  try {
    search.onDidChangeResults((ev) => {
      const counter = $('#search-count');
      if (!counter) return;
      if (!ev || ev.resultCount === undefined) { counter.textContent = ''; return; }
      if (ev.resultCount <= 0) { counter.textContent = '未找到'; return; }
      counter.textContent = (ev.resultIndex + 1) + ' / ' + ev.resultCount;
    });
  } catch (e) { /* older addon */ }
  term.loadAddon(fit);
  term.loadAddon(search);
  try { term.loadAddon(new WebLinksAddon.WebLinksAddon()); } catch (e) { /* optional */ }
  try {
    const u = new Unicode11Addon.Unicode11Addon();
    term.loadAddon(u);
    term.unicode.activeVersion = '11';
  } catch (e) { /* optional */ }
  return { term, fit, search };
}

function attachWebGL(term) {
  try {
    const webgl = new WebglAddon.WebglAddon();
    webgl.onContextLoss(() => { try { webgl.dispose(); } catch (e) {} });
    term.loadAddon(webgl);
  } catch (e) {
    // Fall back to the DOM renderer; xterm v6 dropped canvas.
  }
}

// decodeBase64 -> Uint8Array without creating a giant string per chunk
function b64ToBytes(b64) {
  const bin = atob(b64);
  const out = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) out[i] = bin.charCodeAt(i);
  return out;
}

// ============================================================
//  Tabs & panes
// ============================================================

function newPaneHTML() {
  const wrap = el('div', 'pane-wrap');
  wrap.innerHTML = `
    <div class="pane-empty">
      <div class="big">⌨</div>
      <div>双击左侧会话打开，或点击“快速连接”</div>
    </div>
    <div class="pane-term" style="display:none"></div>`;
  return wrap;
}

function renderPanes() {
  const host = $('#panes');
  host.innerHTML = '';
  host.className = state.splitMode === 'row' ? 'split-row'
    : state.splitMode === 'col' ? 'split-col' : '';

  const visible = state.splitMode ? state.panes.slice(0, 2) : state.panes.slice(0, 1);

  // When not split, only pane-0 is rendered. activePane must therefore never
  // point at a hidden pane, or a new terminal would be created into a pane
  // that is not in the DOM (and thus invisible).
  if (!state.splitMode) {
    if (!visible.some((p) => p.id === state.activePane)) {
      state.activePane = visible[0].id;
    }
  }

  for (const pane of visible) {
    pane.el = newPaneHTML();
    host.appendChild(pane.el);
    pane.termHost = pane.el.querySelector('.pane-term');
    pane.emptyHost = pane.el.querySelector('.pane-empty');
    pane.el.addEventListener('mousedown', () => setActivePane(pane.id));
    for (const tab of pane.tabs) {
      // Re-attach each tab's existing holder; recreating the pane DOM must
      // not destroy a live terminal.
      if (tab.holder) {
        pane.termHost.appendChild(tab.holder);
      }
    }
    syncPane(pane);
  }
  setTimeout(() => refitAll(), 0);
}

function syncPane(pane) {
  if (!pane.el) return;
  const has = pane.tabs.length > 0;
  if (pane.emptyHost) pane.emptyHost.style.display = has ? 'none' : 'flex';
  if (pane.termHost) pane.termHost.style.display = has ? 'block' : 'none';
  for (const tab of pane.tabs) {
    if (!tab.term) continue;
    const show = tab.id === pane.activeId;
    // Each tab is hosted in its own holder div; show/hide whole holders so
    // the xterm DOM stays intact when switching tabs.
    if (tab.holder) {
      tab.holder.style.display = show ? 'block' : 'none';
      if (tab.holder.parentElement !== pane.termHost) {
        pane.termHost.appendChild(tab.holder);
      }
    }
    if (show) {
      pane.el.classList.add('active');
      requestAnimationFrame(() => { try { tab.fit.fit(); } catch (e) {} syncSize(tab); });
    }
  }
  if (pane.activeId) {
    const t = state.tabs.find((x) => x.id === pane.activeId);
    state.activeTab = t || null;
    if (t) setStatus(t);
  }
}

function setActivePane(paneId) {
  // Ignore clicks on a pane that isn't currently rendered.
  const visible = state.splitMode ? state.panes.slice(0, 2) : state.panes.slice(0, 1);
  if (!visible.some((p) => p.id === paneId)) return;
  state.activePane = paneId;
  const pane = state.panes.find((p) => p.id === paneId);
  if (pane && pane.activeId) {
    const t = state.tabs.find((x) => x.id === pane.activeId);
    if (t) { state.activeTab = t; setStatus(t); }
  }
}

// proposeSize computes the cols/rows that fill the terminal's box.
//
// xterm's own FitAddon subtracts a hardcoded 14px for the overview ruler plus
// the scrollbar gutter, which leaves a visible black strip on the right (most
// obvious on narrow windows). Measuring the element ourselves and dividing by
// the real cell size uses the whole width.
function proposeSize(tab) {
  const term = tab && tab.term;
  if (!term) return null;
  const el = term.element;
  if (!el || !el.parentElement) return null;
  const dims = term._core && term._core._renderService && term._core._renderService.dimensions;
  const cell = dims && dims.css && dims.css.cell;
  if (!cell || !cell.width || !cell.height) return null;

  // The parent is .xterm-holder, which is exactly the pane's content box.
  const cs = getComputedStyle(el);
  const padX = (parseInt(cs.paddingLeft) || 0) + (parseInt(cs.paddingRight) || 0);
  const padY = (parseInt(cs.paddingTop) || 0) + (parseInt(cs.paddingBottom) || 0);
  const w = (el.clientWidth || el.parentElement.clientWidth) - padX;
  const h = (el.clientHeight || el.parentElement.clientHeight) - padY;
  if (w <= 0 || h <= 0) return null;

  // Two pixels of slack keep the last column/row from triggering a scrollbar.
  return {
    cols: Math.max(2, Math.floor((w - 2) / cell.width)),
    rows: Math.max(2, Math.floor((h - 2) / cell.height)),
  };
}

function refitAll() {
  for (const tab of state.tabs) {
    if (!tab.term || !tab.holder || !tab.holder.offsetParent) continue;
    const d = proposeSize(tab);
    if (d) {
      if (tab.term.cols !== d.cols || tab.term.rows !== d.rows) {
        try { tab.term.resize(d.cols, d.rows); } catch (e) { /* ignore */ }
      }
    } else {
      try { tab.fit.fit(); } catch (e) { /* ignore */ }
    }
    syncSize(tab);
  }
}

// refitAllSoon remeasures after the browser has had a chance to reflow. The
// ResizeObserver can fire while the parent has its new size but the child that
// xterm measures still has the old one, so run a few passes and let the last
// one win. Timers are the reliable primitive here: rAF is throttled when the
// webview is not visible, which silently skipped refits.
function refitAllSoon() {
  refitAll();
  setTimeout(refitAll, 60);
  setTimeout(refitAll, 180);
  setTimeout(refitAll, 400);
}

// forceResize applies the addon's proposed size and always notifies the
// backend, even when xterm already reports those numbers. A freshly created
// PTY starts at the platform default (80x24 on Windows), so the first push
// must not be suppressed by the "nothing changed" check in syncSize.
function forceResize(tab) {
  if (!tab || !tab.term || !tab.holder || !tab.holder.offsetParent) return;
  let cols = tab.term.cols, rows = tab.term.rows;
  const d = proposeSize(tab);
  if (d) {
    cols = d.cols; rows = d.rows;
    if (tab.term.cols !== cols || tab.term.rows !== rows) {
      try { tab.term.resize(cols, rows); } catch (e) { /* keep current size */ }
    }
  }
  tab.lastCols = cols;
  tab.lastRows = rows;
  if (tab.ws && tab.ws.readyState === WebSocket.OPEN) {
    tab.ws.send(JSON.stringify({ t: 'resize', cols, rows }));
  } else {
    apiSend('POST', '/api/resize', { tabId: tab.id, cols, rows }).catch(() => {});
  }
  if (typeof setStatus === 'function') setStatus(tab);
}

function syncSize(tab) {
  if (!tab.term) return;
  const cols = tab.term.cols, rows = tab.term.rows;
  if (tab.lastCols === cols && tab.lastRows === rows) return;
  tab.lastCols = cols; tab.lastRows = rows;
  if (tab.ws && tab.ws.readyState === WebSocket.OPEN) {
    tab.ws.send(JSON.stringify({ t: 'resize', cols, rows }));
  } else {
    apiSend('POST', '/api/resize', { tabId: tab.id, cols, rows }).catch(() => {});
  }
}

function renderTabs() {
  const host = $('#tabs');
  host.innerHTML = '';
  for (const t of state.tabs) {
    const d = el('div', 'tab' + (state.activeTab && state.activeTab.id === t.id ? ' active' : '')
      + (t.connected ? ' connected' : '') + (t.failed ? ' error' : ''));
    d.appendChild(el('span', 'dot'));
    d.appendChild(el('span', 'tlabel', t.title));
    const x = el('button', 'close', '×');
    x.onclick = (ev) => { ev.stopPropagation(); closeTab(t); };
    d.appendChild(x);
    d.onclick = () => focusTab(t);
    d.oncontextmenu = (ev) => {
      ev.preventDefault();
      ev.stopPropagation();
      showTabMenu(ev, t);
    };
    if (state.broadcastMode) {
      const cb = document.createElement('input');
      cb.type = 'checkbox';
      cb.checked = state.broadcastSelected.has(t.id);
      cb.onclick = (ev) => {
        ev.stopPropagation();
        if (cb.checked) state.broadcastSelected.add(t.id);
        else state.broadcastSelected.delete(t.id);
        updateBroadcastLabel();
      };
      d.prepend(cb);
    }
    host.appendChild(d);
  }
}

function focusTab(tab) {
  const pane = state.panes.find((p) => p.tabs.includes(tab)) || state.panes[0];
  pane.activeId = tab.id;
  state.activePane = pane.id;
  state.activeTab = tab;
  syncPane(pane);
  renderTabs();
  // The quick bar follows the active tab's prompt state.
  if (typeof syncQuickInputMode === 'function') syncQuickInputMode();
  if (tab.term) tab.term.focus();
}

async function openSession(sessionId, override) {
  const pane = visiblePane();
  const paneHost = pane.termHost;
  if (!paneHost) return;

  const size = estimateTermSize(pane);
  let resp;
  try {
    resp = await apiSend('POST', '/api/connect', {
      sessionId: sessionId || '',
      override: override || null,
      cols: size.cols,
      rows: size.rows,
    });
  } catch (e) {
    toast('连接失败：' + e.message, 'err');
    return;
  }

  const s = state.settings;
  const { term, fit, search } = makeTerm(s);
  // Record the destination so the status bar can show ssh://user@host:port.
  const connInfo = resp.connInfo || (override
    ? { protocol: override.protocol, host: override.host, port: override.port, username: override.username }
    : {});
  if (!connInfo.host && sessionId) {
    const saved = state.sessions.find((x) => x.id === sessionId);
    if (saved) {
      Object.assign(connInfo, {
        protocol: saved.protocol, host: saved.host,
        port: saved.port, username: saved.username,
        serialPort: saved.serial && saved.serial.port,
      });
    }
  }
  const tab = {
    id: resp.tabId,
    title: resp.title,
    connInfo,
    // Remember which saved session this tab came from so the tab context menu
    // can reconnect or duplicate it faithfully.
    sessionId: sessionId || '',
    term, fit, search,
    ws: null,
    connected: false,
    failed: false,
    pane,
  };
  state.tabs.push(tab);
  pane.tabs.push(tab);
  pane.activeId = tab.id;
  state.activePane = pane.id;
  state.activeTab = tab;

  // Mount the terminal. xterm only creates term.element once open() runs,
  // so it opens into a holder div we own.
  pane.emptyHost.style.display = 'none';
  pane.termHost.style.display = 'block';
  const holder = document.createElement('div');
  holder.className = 'xterm-holder';
  holder.style.height = '100%';
  pane.termHost.appendChild(holder);
  term.open(holder);
  tab.holder = holder;
  attachWebGL(term);
  // fit() right after open() measures a box whose height is not settled yet
  // (the pane is still being revealed), which left the PTY at the initial
  // 120x32 and made vim show a big empty area below its content. Reveal first,
  // then measure on the following frames and push the real size downstream.
  syncPane(pane);
  renderTabs();
  if (typeof syncQuickInputMode === 'function') syncQuickInputMode();
  // The PTY is created at the size we guessed; correct it as soon as the real
  // element box exists. forceResize sends the size even when the numbers match
  // what xterm already thinks, which is what makes the backend PTY leave its
  // 80x24 default.
  const settle = () => { if (tab.holder && tab.holder.offsetParent) forceResize(tab); };
  requestAnimationFrame(settle);
  setTimeout(settle, 100);
  setTimeout(settle, 350);
  if (tab.ws) tab.ws.addEventListener('open', () => setTimeout(settle, 60));

  // Keystrokes -> backend
  term.onData((data) => {
    // Never leak keystrokes to the remote while a password is being typed,
    // nor immediately after a password was submitted (the triggering
    // shortcut would otherwise be replayed into the new shell).
    // Only the tab that owns the active secret prompt is muted, and even
    // then control characters (Ctrl+C etc.) must reach the shell.
    if (inlineSecret.has(tab) && !isControlChar(data)) return;
    if (isInputGuarded(tab) && !isControlChar(data)) return;
    if (tab.ws && tab.ws.readyState === WebSocket.OPEN) {
      tab.ws.send(JSON.stringify({ t: 'in', d: btoa(unescape(encodeURIComponent(data))) }));
    }
  });
  term.onBinary((data) => {
    // Control characters (Ctrl+C) always pass, even during a prompt.
    if (inlineSecret.has(tab) && !(data.length === 1 && data.charCodeAt(0) <= 0x1f)) return;
    if (tab.ws && tab.ws.readyState === WebSocket.OPEN) {
      const bytes = new Uint8Array(data.length);
      for (let i = 0; i < data.length; i++) bytes[i] = data.charCodeAt(i) & 0xff;
      tab.ws.send(bytes);
    }
  });
  term.onResize(({ cols, rows }) => {
    if (tab.ws && tab.ws.readyState === WebSocket.OPEN) {
      tab.ws.send(JSON.stringify({ t: 'resize', cols, rows }));
    }
  });
  // Selection -> clipboard
  term.onSelectionChange(() => {
    if (state.settings.copyOnSelect) {
      const sel = term.getSelection();
      if (sel) navigator.clipboard.writeText(sel).catch(() => {});
    }
  });

  renderTabs();
  term.focus();
  connectWS(tab);
}

function connectWS(tab) {
  const proto = location.protocol === 'https:' ? 'wss' : 'ws';
  const ws = new WebSocket(`${proto}://${location.host}/ws/term?tab=${encodeURIComponent(tab.id)}&token=${encodeURIComponent(TOKEN)}`);
  ws.binaryType = 'arraybuffer';
  tab.ws = ws;

  const decoder = new TextDecoder('utf-8', { fatal: false });

  ws.onopen = () => {
    tab.connected = true;
    tab.failed = false;
    renderTabs();
    syncSize(tab);
  };

  ws.onmessage = (ev) => {
    if (typeof ev.data === 'string') {
      let msg;
      try { msg = JSON.parse(ev.data); } catch { return; }
      switch (msg.t) {
        case 'out': {
          const bytes = b64ToBytes(msg.d || '');
          tab.term.write(decoder.decode(bytes, { stream: true }));
          break;
        }
        case 'info':
          setStatus(tab, msg.m || '');
          break;
        case 'err':
          tab.failed = true;
          tab.connected = false;
          // Keep the real reason on the tab so a following "exit" frame
          // cannot overwrite it with a generic message.
          tab.errorText = msg.m || '连接失败';
          renderTabs();
          setStatus(tab, '错误：' + tab.errorText);
          tab.term.write('\r\n\x1b[1;31m[错误] ' + tab.errorText + '\x1b[0m\r\n');
          break;
        case 'exit':
          tab.connected = false;
          renderTabs();
          if (tab.errorText) {
            // Already reported above; don't replace the specific reason.
            setStatus(tab, '错误：' + tab.errorText);
          } else {
            setStatus(tab, '连接已断开');
            tab.term.write('\r\n\x1b[33m[连接已断开]\x1b[0m\r\n');
          }
          break;
        case 'fwd':
          tab.term.write('\r\n\x1b[36m[端口转发]\x1b[0m ' + (msg.m || '').replace(/\n/g, '\r\n') + '\r\n');
          break;
        case 'prompt':
          handlePrompt(tab, msg.m);
          break;
        case 'pong':
          break;
      }
      return;
    }
    // Binary payloads (currently unused by the server, supported for future
    // image/OSC protocols).
    tab.term.write(new Uint8Array(ev.data));
  };

  ws.onclose = () => {
    tab.connected = false;
    renderTabs();
  };
  ws.onerror = () => {
    tab.failed = true;
    renderTabs();
  };
}

async function closeTab(tab) {
  try { await apiSend('POST', '/api/close', { tabId: tab.id }); } catch (e) {}
  if (tab.ws) { try { tab.ws.close(); } catch (e) {} }

  const pane = state.panes.find((p) => p.tabs.includes(tab));
  state.tabs = state.tabs.filter((t) => t !== tab);

  // Remove the DOM first: the terminal's own element AND the holder that we
  // created for it. Leaving the holder behind made a closed tab's terminal
  // stay visible next to the new one.
  try { if (tab.term) tab.term.dispose(); } catch (e) {}
  if (tab.holder && tab.holder.parentElement) tab.holder.remove();
  if (tab.term && tab.term.element && tab.term.element.parentElement) {
    tab.term.element.remove();
  }

  if (pane) {
    pane.tabs = pane.tabs.filter((t) => t !== tab);
    if (pane.activeId === tab.id) {
      pane.activeId = pane.tabs.length ? pane.tabs[pane.tabs.length - 1].id : null;
    }
    syncPane(pane);
  }

  // Only clear the active tab when the one we closed was active; otherwise
  // keep whatever syncPane just selected.
  if (state.activeTab === tab) {
    state.activeTab = pane && pane.activeId
      ? state.tabs.find((t) => t.id === pane.activeId) || null
      : null;
  }
  if (state.activeTab) {
    setStatus(state.activeTab);
  } else {
    $('#status-left').textContent = '就绪';
    $('#status-conn').textContent = '';
  }
  if (typeof syncQuickInputMode === 'function') syncQuickInputMode();
  renderTabs();
}

function setStatus(tab, override) {
  if (!tab) { $('#status-left').textContent = override || '就绪'; return; }
  const t = state.tabs.find((x) => x.id === tab.id);
  if (!t) return;
  const left = override || (t.connected ? '已连接' : (t.failed ? '连接失败' : '连接中…'));
  $('#status-left').textContent = `${t.title} — ${left}`;
  // Show the connection URI, mirroring Xshell's status bar.
  const connEl = $('#status-conn');
  if (connEl) {
    const uri = connURI(t);
    connEl.textContent = uri;
    connEl.title = uri;
  }
  if (t.term) {
    const sizeEl = $('#status-size');
  if (sizeEl) sizeEl.textContent = `${t.term.cols}×${t.term.rows}`;
  }
}

// connURI builds "ssh://user@host:port" for the status bar.
function connURI(tab) {
  const c = tab.connInfo;
  if (!c || !c.host) return '';
  const proto = c.protocol || 'ssh';
  if (proto === 'serial') return 'serial://' + (c.serialPort || '');
  if (proto === 'local') return 'local://' + (tab.title || '');
  const user = c.username ? encodeURIComponent(c.username) + '@' : '';
  const port = c.port ? ':' + c.port : '';
  return `${proto}://${user}${c.host}${port}`;
}

// ============================================================
//  Prompts (password / passphrase / host key / keyboard-interactive)
// ============================================================

let promptTab = null;

function handlePrompt(tab, raw) {
  let req;
  try { req = JSON.parse(raw); } catch { return; }
  promptTab = tab;

  // Passwords and key passphrases are answered inline, in the terminal, the
  // way Xshell does it: a prompt line appears and keystrokes feed the field.
  // Only the host-key decision stays modal, because it is a security gate the
  // user must look at.
  if (req.kind === 'password' || req.kind === 'passphrase') {
    startInlineSecret(tab, req);
    return;
  }
  // sshd often asks for the password through keyboard-interactive instead of
  // the "password" method. A single masked question IS a password prompt, so
  // render it inline too instead of popping a modal the user has to dismiss.
  if (req.kind === 'keyboard' && req.questions && req.questions.length === 1
      && !(req.echo && req.echo[0])) {
    startInlineSecret(tab, { ...req, kind: 'password', instruction: '请输入登录密码' });
    return;
  }

  const title = $('#prompt-title');
  const body = $('#prompt-body');
  const foot = $('#prompt-foot');
  body.innerHTML = '';
  foot.innerHTML = '';

  if (req.kind === 'hostkey') {
    title.textContent = req.changed ? '⚠ 主机密钥已变更' : '确认主机密钥';
    if (req.changed) {
      const warn = el('div', 'prompt-warn',
        '该主机的密钥与之前记录不同。这可能是重装系统，也可能是中间人攻击。确认无误后再继续。');
      body.appendChild(warn);
    }
    const box = el('div', 'prompt-hostkey');
    box.textContent =
      `主机: ${req.host}\n类型: ${req.keyType}\n指纹: ${req.fingerprint}`;
    body.appendChild(box);
    const accept = el('button', 'primary', '信任并继续');
    accept.onclick = () => sendPrompt(tab, true, []);
    const reject = el('button', 'danger', '拒绝');
    reject.onclick = () => { sendPrompt(tab, false, []); closeDialog('dlg-prompt'); };
    foot.append(reject, accept);
  } else {
    title.textContent = req.kind === 'keyboard' ? '身份验证' : '需要输入';
    const qs = req.questions && req.questions.length
      ? req.questions
      : [req.instruction || '请输入'];
    qs.forEach((q, i) => {
      const wrap = el('div', 'prompt-q');
      const lab = el('label', '', q);
      const inp = document.createElement('input');
      inp.type = (req.echo && req.echo[i]) ? 'text' : 'password';
      inp.autocomplete = 'off';
      lab.appendChild(inp);
      wrap.appendChild(lab);
      body.appendChild(wrap);
    });
    const ok = el('button', 'primary', '确定');
    ok.onclick = () => {
      const answers = Array.from(body.querySelectorAll('input')).map((i) => i.value);
      sendPrompt(tab, true, answers);
    };
    const cancel = el('button', '', '取消');
    cancel.onclick = () => sendPrompt(tab, false, []);
    foot.append(cancel, ok);
    setTimeout(() => { const i = body.querySelector('input'); if (i) i.focus(); }, 30);
    body.onkeydown = (e) => { if (e.key === 'Enter') ok.click(); };
  }
  openDialog('dlg-prompt');
}

// cancelInlineSecret clears any in-terminal secret collection for a tab.
// Used when the quick bar (or anything else) submits the answer instead.
function cancelInlineSecret(tab) {
  const st = inlineSecret.get(tab);
  if (!st) return;
  st.active = false;
  inlineSecret.delete(tab);
  if (tab) tab.pendingPromptKind = '';
  syncQuickInputMode();
}

async function sendPrompt(tab, accept, answers) {
  closeDialog('dlg-prompt');
  try {
    await apiSend('POST', '/api/prompt', { tabId: tab.id, answers, accept });
  } catch (e) {
    toast('提交失败：' + e.message, 'err');
  }
}

// ============================================================
//  Inline secret entry (password / key passphrase)
// ============================================================
//
// Instead of a modal dialog, the prompt is written into the terminal and the
// user types straight into it — exactly like a normal ssh password prompt.
// Keystrokes are captured before xterm sees them so nothing is echoed (not
// even asterisks), matching real terminal behaviour.

const inlineSecret = new WeakMap(); // tab -> { buffer, onSubmit, prompt }

// syncQuickInputMode used to flip the now-removed quick input box between
// text and password mode. Kept as a no-op so existing call sites stay valid.
function syncQuickInputMode() {}

function startInlineSecret(tab, req) {
  const isPass = req.kind === 'password';
  const label = req.instruction || (isPass ? '请输入登录密码' : '私钥已加密，请输入口令');
  const t = tab.term;
  if (!t) { sendPrompt(tab, true, ['']); return; }

  // Let the quick bar know it should accept the secret.
  tab.pendingPromptKind = req.kind;
  // Remember the server's prompt id so the same prompt is not answered twice.
  tab.promptSeq = req.seq || 0;
  syncQuickInputMode();

  // Render the prompt on its own line.
  t.write('\r\n\x1b[1;33m' + label + ': \x1b[0m');

  const state = { buffer: '', active: true, request: req };
  inlineSecret.set(tab, state);

  // Chars typed so far, drawn as asterisks so the user sees progress without
  // revealing the secret.
  let shown = 0;

  const finish = (submit) => {
    if (!state.active) return;
    state.active = false;
    inlineSecret.delete(tab);
    tab.pendingPromptKind = '';
    syncQuickInputMode();
    t.write('\r\n');
    const value = state.buffer;
    if (!submit) {
      t.write('\x1b[33m[已取消输入]\x1b[0m\r\n');
      sendPrompt(tab, false, []);
      return;
    }
    sendPrompt(tab, true, [value]);
  };

  // Install a key handler ahead of xterm by intercepting at the DOM level in
  // the capture phase on the terminal's own container.
  const onKeyDown = (ev) => {
    const cur = inlineSecret.get(tab);
    if (!cur || !cur.active) return;
    if (state !== cur) return;

    const key = ev.key;
    if (key === 'Enter') {
      ev.preventDefault();
      ev.stopPropagation();
      finish(true);
      return;
    }
    if (key === 'Escape') {
      ev.preventDefault();
      ev.stopPropagation();
      finish(false);
      return;
    }
    if (key === 'Backspace') {
      ev.preventDefault();
      ev.stopPropagation();
      if (state.buffer.length > 0) {
        state.buffer = state.buffer.slice(0, -1);
        // Erase one asterisk: backspace, space, backspace.
        t.write('\b \b');
        shown = Math.max(0, shown - 1);
      }
      return;
    }
    if (key === 'Delete' || key === 'Tab' || key === 'ArrowLeft' ||
        key === 'ArrowRight' || key === 'ArrowUp' || key === 'ArrowDown' ||
        key === 'Home' || key === 'End') {
      ev.preventDefault();
      ev.stopPropagation();
      return;
    }
    // Printable input: append, echo a mask character.
    if (key.length === 1 && !ev.ctrlKey && !ev.altKey && !ev.metaKey) {
      ev.preventDefault();
      ev.stopPropagation();
      state.buffer += key;
      t.write('*');
      shown++;
      return;
    }
    // Ctrl+V paste and other modified keys: fall through to xterm is wrong
    // here, so swallow them.
    if (ev.ctrlKey || ev.metaKey) {
      ev.preventDefault();
      ev.stopPropagation();
    }
  };

  const onPaste = (ev) => {
    const cur = inlineSecret.get(tab);
    if (!cur || !cur.active || state !== cur) return;
    ev.preventDefault();
    ev.stopPropagation();
    const text = (ev.clipboardData || window.clipboardData).getData('text') || '';
    if (!text) return;
    state.buffer += text;
    t.write('*'.repeat(text.length));
    shown += text.length;
  };

  // Attach to document so the handler wins regardless of focus, but only act
  // while this tab is the active one.
  const handler = (ev) => {
    // Only act for this prompt while it is still the live one.
    if (!state.active || state !== inlineSecret.get(tab)) {
      cleanup();
      return;
    }
    onKeyDown(ev);
  };
  const cleanup = () => {
    document.removeEventListener('keydown', handler, true);
    document.removeEventListener('paste', onPaste, true);
  };
  document.addEventListener('keydown', handler, true);
  document.addEventListener('paste', onPaste, true);

  // Make sure the terminal has keyboard focus.
  setTimeout(() => { try { t.focus(); } catch (e) {} }, 30);
}

// true while an inline secret is being collected (used to block shortcuts).
function hasInlineSecret() {
  return !!inlineSecret.get(state.activeTab);
}



function renderTree() {
  const host = $('#tree');
  host.innerHTML = '';
  const filter = ($('#search').value || '').trim().toLowerCase();
  const root = state.tree;
  if (!root) return;

  function matches(node) {
    if (!filter) return true;
    if (!node.folder) {
      return (node.session.name || '').toLowerCase().includes(filter)
        || (node.session.host || '').toLowerCase().includes(filter)
        || (node.session.username || '').toLowerCase().includes(filter);
    }
    return (node.children || []).some(matches);
  }

  function build(node, depth) {
    const frag = document.createDocumentFragment();
    for (const child of node.children || []) {
      if (!matches(child)) continue;
      if (child.folder) {
        // Virtual folders (最近使用) get their own icon and styling.
        const isVirtual = !!child.virtual;
        const row = el('div', 'node folder' + (isVirtual ? ' virtual' : ''));
        row.appendChild(el('span', 'chev', '▾'));
        row.appendChild(el('span', 'ico', isVirtual ? '⏱' : '📁'));
        row.appendChild(el('span', 'label', child.name));
        const count = countLeaves(child);
        if (count) row.appendChild(el('span', 'grp-count', String(count)));
        if (isVirtual) row.title = '最近连接过的会话（点击进入原分组）';
        frag.appendChild(row);

        const kids = el('div', 'children');
        kids.appendChild(build(child, depth + 1));
        frag.appendChild(kids);
        row.onclick = () => {
          kids.classList.toggle('collapsed');
          row.querySelector('.chev').textContent = kids.classList.contains('collapsed') ? '▸' : '▾';
        };
        // Virtual folders (最近使用) have no real path, so no group actions.
        row.oncontextmenu = (ev) => {
          ev.preventDefault();
          ev.stopPropagation();
          showSidebarMenu(ev, isVirtual ? '' : child.path);
        };
      } else {
        const s = child.session;
        // A session counts as "recent" when it was used in the last day.
        const recentMs = s.lastUsedAt ? (Date.now() - new Date(s.lastUsedAt).getTime()) : Infinity;
        const isRecent = !s.pinned && Number.isFinite(recentMs) && recentMs < 24 * 3600 * 1000;
        const row = el('div', 'node leaf' + (s.pinned ? ' pinned' : '') + (isRecent ? ' recent' : ''));
        row.appendChild(el('span', 'chev', ''));
        if (s.pinned) {
          const pin = el('span', 'pin', '★');
          pin.title = '已置顶';
          row.appendChild(pin);
        } else if (isRecent) {
          const dot = el('span', 'recent-dot', '●');
          dot.title = '24 小时内使用过';
          row.appendChild(dot);
        }
        const ico = s.protocol === 'telnet' ? '🌐' : s.protocol === 'serial' ? '🔌' : '🖥';
        row.appendChild(el('span', 'ico', ico));
        const lab = el('span', 'label', s.name);
        const tipParts = [];
        tipParts.push((s.username ? s.username + '@' : '') + (s.host || '') + ':' + (s.port || ''));
        // Never-used sessions come back with the zero time (0001-01-01); don't show it.
        if (s.lastUsedAt) {
          const when = new Date(s.lastUsedAt);
          if (!isNaN(when) && when.getFullYear() > 2000) {
            tipParts.push('最近使用: ' + when.toLocaleString('zh-CN'));
          }
        }
        if (s.useCount) tipParts.push('连接 ' + s.useCount + ' 次');
        lab.title = tipParts.join('  ·  ');
        row.appendChild(lab);
        row.onclick = () => openSession(s.id);
        row.oncontextmenu = (ev) => {
          ev.preventDefault();
          showSessionMenu(ev, s);
        };
        frag.appendChild(row);
      }
    }
    return frag;
  }

  host.appendChild(build(root, 0));
}

function countLeaves(node) {
  if (!node.folder) return 1;
  return (node.children || []).reduce((a, c) => a + countLeaves(c), 0);
}

// Simple context menu built on the fly.
function showSessionMenu(ev, s) {
  closeContextMenu();
  const m = el('div', 'ctx-menu');
  Object.assign(m.style, {
    position: 'fixed', left: ev.clientX + 'px', top: ev.clientY + 'px',
    background: 'var(--bg-elev)', border: '1px solid var(--border)',
    borderRadius: '6px', padding: '4px', zIndex: 400, minWidth: '150px',
    boxShadow: '0 8px 24px rgba(0,0,0,.5)', fontSize: '12px',
  });
  const add = (label, fn) => {
    const it = el('div', '', label);
    Object.assign(it.style, { padding: '5px 10px', borderRadius: '4px', cursor: 'pointer' });
    it.onmouseenter = () => { it.style.background = 'var(--bg-hover)'; };
    it.onmouseleave = () => { it.style.background = ''; };
    it.onclick = () => { closeContextMenu(); fn(); };
    it.onmousedown = (ev) => ev.stopPropagation();
    m.appendChild(it);
  };
  add('打开', () => openSession(s.id));
  add(s.pinned ? '取消置顶' : '置顶', async () => {
    try {
      await apiSend('PATCH', '/api/sessions/' + s.id + '/pin', { pinned: !s.pinned });
      await reloadSessions();
      toast(!s.pinned ? '已置顶' : '已取消置顶', 'ok');
    } catch (e) { toast(e.message, 'err'); }
  });
  add('编辑', () => editSession(s));
  add('复制为新会话', () => {
    const cp = JSON.parse(JSON.stringify(s));
    delete cp.id; cp.name = s.name + ' - 副本'; cp.password = ''; cp.passphrase = '';
    openSessionEditor(cp);
  });
  add('删除', async () => {
    if (!await confirmText('删除会话', `删除会话「${s.name}」？`, '删除')) return;
    try { await apiSend('DELETE', '/api/sessions/' + s.id); } catch (e) { toast(e.message, 'err'); return; }
    await reloadSessions();
    toast('已删除', 'ok');
  });
  document.body.appendChild(m);
  // Close only on an outside click. Closing on every mousedown would remove
  // the menu before the item's click handler ran.
  setTimeout(() => {
    document.addEventListener('mousedown', function onDown(ev) {
      if (ev.target.closest('.ctx-menu')) return;
      document.removeEventListener('mousedown', onDown);
      closeContextMenu();
    });
  }, 0);
}

function closeContextMenu() {
  document.querySelectorAll('.ctx-menu').forEach((n) => n.remove());
}

// buildSideMenu renders a desktop-style menu (icon + label + shortcut hint),
// which is what the sidebar uses. items may contain a 'sep' marker.
function buildSideMenu(ev, items) {
  closeContextMenu();
  const m = el('div', 'ctx-menu side-menu');
  Object.assign(m.style, {
    position: 'fixed', zIndex: 400,
    background: 'var(--bg-elev)', border: '1px solid var(--border)',
    borderRadius: '7px', boxShadow: '0 10px 30px rgba(0,0,0,.55)',
  });
  for (const it of items) {
    if (it.sep) { m.appendChild(el('div', 'sep')); continue; }
    const row = el('div', 'mi' + (it.danger ? ' danger' : '') + (it.disabled ? ' disabled' : ''));
    row.appendChild(el('span', 'mi-ico', it.icon || ''));
    row.appendChild(el('span', 'mi-label', it.label));
    if (it.key) row.appendChild(el('span', 'mi-key', it.key));
    if (!it.disabled) {
      row.onclick = () => { closeContextMenu(); it.run && it.run(); };
    }
    row.onmousedown = (e) => e.stopPropagation();
    m.appendChild(row);
  }
  document.body.appendChild(m);

  // Keep the menu inside the viewport.
  const r = m.getBoundingClientRect();
  let x = ev.clientX, y = ev.clientY;
  if (x + r.width > window.innerWidth - 6) x = Math.max(6, window.innerWidth - r.width - 6);
  if (y + r.height > window.innerHeight - 6) y = Math.max(6, window.innerHeight - r.height - 6);
  m.style.left = x + 'px';
  m.style.top = y + 'px';

  // Close on any outside press.
  setTimeout(() => {
    document.addEventListener('mousedown', function onDown(e) {
      if (e.target.closest('.ctx-menu')) return;
      document.removeEventListener('mousedown', onDown);
      closeContextMenu();
    });
  }, 0);
  return m;
}

// refreshSessions is what the toolbar refresh button and F5 call.
async function refreshSessions(showToast) {
  const btn = $('#btn-refresh');
  if (btn) {
    btn.classList.add('spin');
    setTimeout(() => btn.classList.remove('spin'), 620);
  }
  try {
    await reloadSessions();
    if (showToast) toast('会话列表已刷新', 'ok');
  } catch (e) {
    toast('刷新失败：' + e.message, 'err');
  }
}

// showSidebarMenu is the menu for empty space (or the tree background).
function showSidebarMenu(ev, groupPath) {
  const items = [
    { icon: '⟳', label: '刷新列表', key: 'F5', run: () => refreshSessions(true) },
    { icon: '‹', label: '收起侧边栏', key: 'Ctrl+B', run: () => setSidebarCollapsed(true) },
  ];
  if (groupPath) {
    items.push(
      { icon: '＋', label: '在此分组新建会话', run: () => openSessionEditor({ group: groupPath }) },
      { icon: '✎', label: '重命名分组', run: () => renameGroup(groupPath) },
      { icon: '🗑', label: '删除分组', danger: true, run: () => deleteGroup(groupPath) },
      { sep: true },
    );
  }
  items.push(
    { icon: '＋', label: '新建会话', key: 'Ctrl+N', run: () => openSessionEditor(null) },
    { icon: '⬇', label: '导入 Xshell 会话', run: () => openImport() },
    { sep: true },
    { icon: '⌨', label: '快速连接', run: () => { $('#qc-host').value = ''; openDialog('dlg-quick'); setTimeout(() => $('#qc-host').focus(), 30); } },
    { icon: '▸', label: '本地终端', run: () => openLocalShell('powershell') },
    { sep: true },
    { icon: '⚙', label: '设置', run: () => openSettings() },
    { icon: '🔑', label: '密钥管理', run: () => openKeys() },
  );
  buildSideMenu(ev, items);
}

// Sidebar collapse + width. Both are persisted so the layout survives a reload,
// and every terminal is refitted because the pane width changed.
const SIDEBAR_KEY = 'nshell.sidebarCollapsed';
const SIDEBAR_W_KEY = 'nshell.sidebarWidth';
const SIDEBAR_MIN = 160;
const SIDEBAR_MAX = 560;
const SIDEBAR_DEFAULT = 268;

// applySidebarWidth sets the live width. persist=false is used during a drag so
// localStorage is written once on release rather than on every mousemove.
function applySidebarWidth(w, opts) {
  const width = Math.max(SIDEBAR_MIN, Math.min(SIDEBAR_MAX, Math.round(w)));
  document.documentElement.style.setProperty('--sidebar-now', width + 'px');
  if (!opts || opts.persist !== false) {
    try { localStorage.setItem(SIDEBAR_W_KEY, String(width)); } catch (e) { /* ignore */ }
  }
  return width;
}

// initSidebarWidth restores the saved width and wires the drag handle.
function initSidebarWidth() {
  let saved = 0;
  try { saved = parseInt(localStorage.getItem(SIDEBAR_W_KEY) || '0', 10) || 0; } catch (e) { /* ignore */ }
  if (saved >= SIDEBAR_MIN && saved <= SIDEBAR_MAX) applySidebarWidth(saved, { persist: false });

  const strip = $('#sidebar-resizer');
  if (!strip) return;
  let dragging = false;

  const onMove = (ev) => {
    if (!dragging) return;
    applySidebarWidth(ev.clientX, { persist: false });
  };
  const onUp = (ev) => {
    if (!dragging) return;
    dragging = false;
    strip.classList.remove('dragging');
    document.body.classList.remove('resizing-sidebar');
    document.removeEventListener('mousemove', onMove);
    document.removeEventListener('mouseup', onUp);
    applySidebarWidth(ev.clientX);
    refitAllSoon();
  };

  strip.addEventListener('mousedown', (ev) => {
    ev.preventDefault();
    if ($('#app').classList.contains('sidebar-collapsed')) return;
    dragging = true;
    strip.classList.add('dragging');
    document.body.classList.add('resizing-sidebar');
    document.addEventListener('mousemove', onMove);
    document.addEventListener('mouseup', onUp);
  });

  // Double-click the strip to reset to the default width.
  strip.addEventListener('dblclick', () => {
    applySidebarWidth(SIDEBAR_DEFAULT);
    refitAllSoon();
  });
}

function setSidebarCollapsed(collapsed, opts) {
  const app = $('#app');
  if (!app) return;
  app.classList.toggle('sidebar-collapsed', !!collapsed);
  const btn = $('#btn-sidebar-toggle');
  if (btn) {
    // The collapse handle lives inside the sidebar and only shows on hover, so
    // its arrow always points inward; the floating expand handle is separate.
    btn.textContent = '◀';
    btn.title = '收起侧边栏 (Ctrl+B)';
    btn.setAttribute('aria-label', '收起侧边栏');
  }
  try { localStorage.setItem(SIDEBAR_KEY, collapsed ? '1' : '0'); } catch (e) { /* ignore */ }
  if (!opts || opts.refit !== false) {
    // The column width is animated, so the terminal has to be remeasured once
    // the layout settles. Run a few passes; xterm's fit() reads a child
    // element that can lag its parent by a frame.
    refitAllSoon();
  }
}

function toggleSidebar() {
  const app = $('#app');
  setSidebarCollapsed(!app.classList.contains('sidebar-collapsed'));
}

// promptText shows a small input dialog and resolves with the entered text,
// or null when cancelled. window.prompt() is unreliable inside WebView2, so
// this is used instead of it for in-app input.
function promptText(title, label, initial) {
  return new Promise((resolve) => {
    const t = $('#prompt-title');
    const body = $('#prompt-body');
    const foot = $('#prompt-foot');
    t.textContent = title;
    body.innerHTML = '';
    foot.innerHTML = '';

    const lab = el('div', 'prompt-q');
    lab.appendChild(el('label', '', label));
    const inp = document.createElement('input');
    inp.type = 'text';
    inp.value = initial || '';
    lab.appendChild(inp);
    body.appendChild(lab);

    let done = false;
    const finish = (val) => {
      if (done) return;
      done = true;
      closeDialog('dlg-prompt');
      resolve(val);
    };
    const ok = el('button', 'primary', '确定');
    const cancel = el('button', '', '取消');
    ok.onclick = () => finish(inp.value);
    cancel.onclick = () => finish(null);
    foot.append(cancel, ok);

    inp.addEventListener('keydown', (e) => {
      if (e.key === 'Enter') { e.preventDefault(); finish(inp.value); }
      if (e.key === 'Escape') { e.preventDefault(); finish(null); }
    });

    openDialog('dlg-prompt');
    setTimeout(() => { inp.focus(); inp.select(); }, 30);
  });
}

// confirmText shows a yes/no dialog and resolves to true/false. Same reason
// as promptText: window.confirm() can be suppressed inside WebView2.
function confirmText(title, message, okLabel) {
  return new Promise((resolve) => {
    const t = $('#prompt-title');
    const body = $('#prompt-body');
    const foot = $('#prompt-foot');
    t.textContent = title;
    body.innerHTML = '';
    foot.innerHTML = '';

    const box = el('div', 'prompt-warn', message);
    box.style.whiteSpace = 'pre-wrap';
    body.appendChild(box);

    let done = false;
    const finish = (val) => {
      if (done) return;
      done = true;
      closeDialog('dlg-prompt');
      resolve(val);
    };
    const cancel = el('button', '', '取消');
    const ok = el('button', 'primary', okLabel || '确定');
    cancel.onclick = () => finish(false);
    ok.onclick = () => finish(true);
    foot.append(cancel, ok);
    openDialog('dlg-prompt');
    setTimeout(() => ok.focus(), 30);
  });
}

// renameGroup renames a folder by rewriting the group of every session in it
// (and in its subfolders), since groups exist only as session attributes.
async function renameGroup(oldPath) {
  const next = await promptText('重命名分组', '新的分组名称：', oldPath);
  if (next == null) return;
  const name = next.trim().replace(/^\/+|\/+$/g, '');
  if (!name || name === oldPath) return;

  const affected = state.sessions.filter((s) => {
    const g = s.group || '';
    return g === oldPath || g.startsWith(oldPath + '/');
  });
  if (!affected.length) { toast('该分组下没有会话', 'err'); return; }

  let ok = 0;
  for (const s of affected) {
    const suffix = (s.group || '').slice(oldPath.length);
    try {
      const full = await apiGet('/api/sessions/' + s.id);
      full.group = name + suffix;
      await apiSend('PUT', '/api/sessions/' + s.id, full);
      ok++;
    } catch (e) {
      toast(`重命名 ${s.name} 失败：${e.message}`, 'err');
      break;
    }
  }
  await reloadSessions();
  if (ok === affected.length) toast(`分组已重命名（${ok} 个会话）`, 'ok');
}

// deleteGroup moves every session in the folder away instead of destroying
// them: the folder disappears when it has no sessions left.
async function deleteGroup(groupPath) {
  const affected = state.sessions.filter((s) => {
    const g = s.group || '';
    return g === groupPath || g.startsWith(groupPath + '/');
  });
  if (!affected.length) { toast('该分组下没有会话', 'err'); return; }
  const where = '疑似失效';
  const okGo = await confirmText(
    '删除分组',
    `删除分组「${groupPath}」？\n\n组内 ${affected.length} 个会话会移到「${where}」分组，不会被删除。`,
    '删除分组',
  );
  if (!okGo) return;

  let ok = 0;
  for (const s of affected) {
    try {
      const full = await apiGet('/api/sessions/' + s.id);
      full.description = `[原分组: ${s.group || '根'}] 分组被删除时移入`;
      full.group = where;
      await apiSend('PUT', '/api/sessions/' + s.id, full);
      ok++;
    } catch (e) {
      toast(`移动 ${s.name} 失败：${e.message}`, 'err');
      break;
    }
  }
  await reloadSessions();
  toast(ok === affected.length ? `分组已删除，${ok} 个会话已移到「${where}」` : '部分会话未能移动', ok === affected.length ? 'ok' : 'err');
}

async function reloadSessions() {
  const data = await apiGet('/api/sessions');
  state.sessions = data.sessions || [];
  state.tree = data.tree;
  state.groups = data.groups || [];
  renderTree();
  const dl = $('#group-list');
  dl.innerHTML = '';
  for (const g of state.groups) {
    const o = document.createElement('option');
    o.value = g;
    dl.appendChild(o);
  }
}

// ============================================================
//  Dialogs
// ============================================================

function openDialog(id) {
  $('#dialog-backdrop').classList.remove('hidden');
  $('#' + id).classList.remove('hidden');
}
function closeDialog(id) {
  $('#' + id).classList.add('hidden');
  if ($$('.dialog:not(.hidden)').length === 0) {
    $('#dialog-backdrop').classList.add('hidden');
  }
}
function closeAllDialogs() {
  $$('.dialog').forEach((d) => d.classList.add('hidden'));
  $('#dialog-backdrop').classList.add('hidden');
}

let editingSession = null;

function openSessionEditor(session) {
  editingSession = session || null;
  const isEdit = !!(session && session.id);
  $('#dlg-session-title').textContent = isEdit ? '编辑会话' : '新建会话';

  const s = session || {
    name: '', group: '', protocol: 'ssh', host: '', port: 22, username: '',
    authType: 'password', password: '', keyPath: '', passphrase: '',
    terminalType: 'xterm-256color', keepAliveSec: 30, description: '', forwards: [],
  };

  $('#f-name').value = s.name || '';
  $('#f-group').value = s.group || '';
  $('#f-protocol').value = s.protocol || 'ssh';
  $('#f-host').value = s.host || '';
  $('#f-port').value = s.port || (s.protocol === 'telnet' ? 23 : 22);
  $('#f-user').value = s.username || '';
  $('#f-desc').value = s.description || '';
  $('#f-authtype').value = s.authType || 'password';
  $('#f-password').value = '';
  // The server never ships the ciphertext; it only says whether one exists.
  const hasPw = !!s.hasPassword;
  $('#f-password').placeholder = hasPw ? '已保存（留空保持不变）' : '留空则连接时询问';
  $('#f-forget-pw').checked = false;
  $('#lbl-forget-pw').classList.toggle('hidden', !hasPw);
  $('#f-passphrase').value = '';
  $('#f-forget-pp').checked = false;
  $('#lbl-forget-pp').classList.toggle('hidden', !s.hasPassphrase);
  $('#f-keypath').value = s.keyPath || '';
  $('#f-termtype').value = s.terminalType || 'xterm-256color';
  $('#f-keepalive').value = s.keepAliveSec ?? 30;

  renderFwdList(s.forwards || []);
  loadComPorts();
  if (s.serial) {
    $('#f-com').value = s.serial.port || '';
    $('#f-baud').value = String(s.serial.baud || 9600);
    $('#f-databits').value = String(s.serial.dataBits || 8);
    $('#f-parity').value = s.serial.parity || 'none';
    $('#f-stopbits').value = s.serial.stopBits || '1';
    $('#f-flow').value = s.serial.flow || 'none';
  }
  syncAuthFields();
  syncProtocolFields();
  switchSessionTab('conn');
  openDialog('dlg-session');
}

function switchSessionTab(name) {
  $$('#dlg-session .tabs-mini button').forEach((b) => {
    b.classList.toggle('active', b.dataset.tab === name);
  });
  $$('#dlg-session .pane').forEach((p) => {
    p.classList.toggle('hidden', p.dataset.pane !== name);
  });
}

function syncAuthFields() {
  const t = $('#f-authtype').value;
  $('#lbl-password').classList.toggle('hidden', t !== 'password');
  $('#lbl-key').classList.toggle('hidden', t !== 'key');
  $('#lbl-passphrase').classList.toggle('hidden', t !== 'key');
  // The "clear saved secret" rows only make sense for the matching auth type.
  if (t !== 'password') $('#lbl-forget-pw').classList.add('hidden');
  if (t !== 'key') $('#lbl-forget-pp').classList.add('hidden');
}

function syncProtocolFields() {
  const p = $('#f-protocol').value;
  const isSsh = p === 'ssh';
  $('#f-port').value = p === 'telnet' ? 23 : (p === 'serial' ? 0 : 22);
  $$('#dlg-session .tabs-mini button').forEach((b) => {
    if (b.dataset.tab === 'serial') b.style.display = p === 'serial' ? '' : 'none';
    if (b.dataset.tab === 'auth' || b.dataset.tab === 'fwd') {
      b.style.display = isSsh ? '' : 'none';
    }
  });
  if (!isSsh && ['auth', 'fwd', 'serial'].includes(currentSessionTab()) && p !== 'serial') {
    switchSessionTab('conn');
  }
}

function currentSessionTab() {
  const b = $('#dlg-session .tabs-mini button.active');
  return b ? b.dataset.tab : 'conn';
}

// forwarding rule editor rows
function renderFwdList(rules) {
  const host = $('#fwd-list');
  host.innerHTML = '';
  for (const r of rules) addFwdRow(r);
}

function addFwdRow(rule) {
  const r = rule || { kind: 'local', bindHost: '127.0.0.1', bindPort: 8080, destHost: '', destPort: 80, auto: true };
  const row = el('div', 'fwd-row');
  row.innerHTML = `
    <select class="k">
      <option value="local">本地</option>
      <option value="remote">远程</option>
      <option value="dynamic">动态</option>
    </select>
    <input class="bh" placeholder="监听地址" value="${esc(r.bindHost || '')}">
    <input class="bp" type="number" placeholder="端口" value="${r.bindPort || ''}">
    <input class="dh" placeholder="目标主机" value="${esc(r.destHost || '')}">
    <input class="dp" type="number" placeholder="目标端口" value="${r.destPort || ''}">
    <label style="display:flex;align-items:center;gap:4px;color:var(--text-dim)">
      <input class="auto" type="checkbox" ${r.auto ? 'checked' : ''}> 自动
    </label>
    <button class="del" title="删除">×</button>`;
  row.querySelector('.k').value = r.kind || 'local';
  row.querySelector('.del').onclick = () => row.remove();
  $('#fwd-list').appendChild(row);
}

function collectForwards() {
  return $$('#fwd-list .fwd-row').map((row) => ({
    kind: row.querySelector('.k').value,
    bindHost: row.querySelector('.bh').value.trim(),
    bindPort: parseInt(row.querySelector('.bp').value, 10) || 0,
    destHost: row.querySelector('.dh').value.trim(),
    destPort: parseInt(row.querySelector('.dp').value, 10) || 0,
    auto: row.querySelector('.auto').checked,
  })).filter((f) => f.bindPort > 0);
}

function esc(s) {
  return String(s == null ? '' : s)
    .replace(/&/g, '&amp;').replace(/"/g, '&quot;')
    .replace(/</g, '&lt;').replace(/>/g, '&gt;');
}

async function saveSession() {
  const protocol = $('#f-protocol').value;
  const authType = $('#f-authtype').value;
  // Only keep the key material for key auth. Saving a stale KeyPath on a
  // password session used to make the backend try that key and fail.
  const useKey = authType === 'key';
  const payload = {
    name: $('#f-name').value.trim(),
    group: $('#f-group').value.trim(),
    protocol,
    host: $('#f-host').value.trim(),
    port: parseInt($('#f-port').value, 10) || 0,
    username: $('#f-user').value.trim(),
    description: $('#f-desc').value.trim(),
    authType,
    password: $('#f-password').value,
    keyPath: useKey ? $('#f-keypath').value.trim() : '',
    passphrase: useKey ? $('#f-passphrase').value : '',
    terminalType: $('#f-termtype').value,
    keepAliveSec: parseInt($('#f-keepalive').value, 10) || 0,
    forwards: protocol === 'ssh' ? collectForwards() : [],
  };
  if (editingSession && editingSession.id) {
    payload.clearPassword = $('#f-forget-pw').checked;
    payload.clearPassphrase = $('#f-forget-pp').checked;
  }
  if (protocol === 'serial') {
    payload.serial = {
      port: $('#f-com').value,
      baud: parseInt($('#f-baud').value, 10) || 9600,
      dataBits: parseInt($('#f-databits').value, 10) || 8,
      parity: $('#f-parity').value,
      stopBits: $('#f-stopbits').value,
      flow: $('#f-flow').value,
    };
  }
  if (!payload.name) { toast('请填写会话名称', 'err'); return; }

  try {
    if (editingSession && editingSession.id) {
      await apiSend('PUT', '/api/sessions/' + editingSession.id, payload);
    } else {
      await apiSend('POST', '/api/sessions', payload);
    }
    closeDialog('dlg-session');
    await reloadSessions();
    toast('已保存', 'ok');
  } catch (e) {
    toast('保存失败：' + e.message, 'err');
  }
}

function editSession(s) {
  // Fetch fresh data so sealed secrets are not sent to the UI.
  apiGet('/api/sessions/' + s.id).then((full) => openSessionEditor(full)).catch((e) => toast(e.message, 'err'));
}

async function loadComPorts() {
  const sel = $('#f-com');
  sel.innerHTML = '';
  const ports = state.comPorts || [];
  if (!ports.length) {
    const o = document.createElement('option');
    o.textContent = '（未检测到串口）';
    sel.appendChild(o);
    return;
  }
  for (const p of ports) {
    const o = document.createElement('option');
    o.value = p; o.textContent = p;
    sel.appendChild(o);
  }
}

async function refreshComPorts() {
  try {
    const r = await apiGet('/api/serialports');
    state.comPorts = r.ports || [];
  } catch (e) {
    state.comPorts = [];
  }
}

// Open a local shell tab (cmd / PowerShell / WSL).
async function openLocalShell(shellId) {
  const pane = visiblePane();
  if (!pane.termHost) return;
  const size = estimateTermSize(pane);
  let resp;
  try {
    resp = await apiSend('POST', '/api/connect', { shellId, cols: size.cols, rows: size.rows });
  } catch (e) {
    toast('启动本地终端失败：' + e.message, 'err');
    return;
  }
  const { term, fit, search } = makeTerm(state.settings);
  const tab = {
    id: resp.tabId, title: resp.title, term, fit, search, ws: null, connected: false, failed: false, pane,
    connInfo: resp.connInfo || { protocol: 'local' },
    // Needed by the tab menu so a local shell can be duplicated or reopened.
    shellId: shellId || '',
  };
  state.tabs.push(tab);
  pane.tabs.push(tab);
  pane.activeId = tab.id;
  state.activeTab = tab;
  pane.emptyHost.style.display = 'none';
  pane.termHost.style.display = 'block';
  // xterm creates term.element on open(), so host it in an owned div first.
  const holder = document.createElement('div');
  holder.className = 'xterm-holder';
  holder.style.height = '100%';
  pane.termHost.appendChild(holder);
  term.open(holder);
  tab.holder = holder;
  attachWebGL(term);
  // fit() right after open() measures a box whose height is not settled yet
  // (the pane is still being revealed), which left the PTY at the initial
  // 120x32 and made vim show a big empty area below its content. Reveal first,
  // then measure on the following frames and push the real size downstream.
  syncPane(pane);
  renderTabs();
  if (typeof syncQuickInputMode === 'function') syncQuickInputMode();
  // The PTY is created at the size we guessed; correct it as soon as the real
  // element box exists. forceResize sends the size even when the numbers match
  // what xterm already thinks, which is what makes the backend PTY leave its
  // 80x24 default.
  const settle = () => { if (tab.holder && tab.holder.offsetParent) forceResize(tab); };
  requestAnimationFrame(settle);
  setTimeout(settle, 100);
  setTimeout(settle, 350);
  if (tab.ws) tab.ws.addEventListener('open', () => setTimeout(settle, 60));
  term.onData((data) => {
    // Never leak keystrokes to the remote while a password is being typed,
    // nor immediately after a password was submitted (the triggering
    // shortcut would otherwise be replayed into the new shell).
    // Only the tab that owns the active secret prompt is muted, and even
    // then control characters (Ctrl+C etc.) must reach the shell.
    if (inlineSecret.has(tab) && !isControlChar(data)) return;
    if (isInputGuarded(tab) && !isControlChar(data)) return;
    if (tab.ws && tab.ws.readyState === WebSocket.OPEN) {
      tab.ws.send(JSON.stringify({ t: 'in', d: btoa(unescape(encodeURIComponent(data))) }));
    }
  });
  term.onResize(({ cols, rows }) => {
    if (tab.ws && tab.ws.readyState === WebSocket.OPEN) {
      tab.ws.send(JSON.stringify({ t: 'resize', cols, rows }));
    }
  });
  renderTabs();
  term.focus();
  connectWS(tab);
}

// Show a menu listing the shells available on this machine.
function showLocalShellMenu(anchor) {
  closeContextMenu();
  const m = el('div', 'ctx-menu');
  const rect = anchor.getBoundingClientRect();
  Object.assign(m.style, {
    position: 'fixed', left: rect.left + 'px', top: rect.bottom + 4 + 'px',
    background: 'var(--bg-elev)', border: '1px solid var(--border)',
    borderRadius: '6px', padding: '4px', zIndex: 400, minWidth: '150px',
    boxShadow: '0 8px 24px rgba(0,0,0,.5)', fontSize: '12px',
  });
  if (!state.shells.length) {
    const it = el('div', '', '未找到可用的本地 Shell');
    it.style.padding = '5px 10px';
    it.style.color = 'var(--text-dim)';
    m.appendChild(it);
  }
  for (const sh of state.shells) {
    const it = el('div', '', sh.name);
    Object.assign(it.style, { padding: '5px 10px', borderRadius: '4px', cursor: 'pointer' });
    it.onmouseenter = () => { it.style.background = 'var(--bg-hover)'; };
    it.onmouseleave = () => { it.style.background = ''; };
    it.onclick = () => { closeContextMenu(); openLocalShell(sh.id); };
    it.onmousedown = (ev) => ev.stopPropagation();
    m.appendChild(it);
  }
  document.body.appendChild(m);
  setTimeout(() => {
    document.addEventListener('mousedown', function onDown(ev) {
      if (ev.target.closest('.ctx-menu')) return;
      document.removeEventListener('mousedown', onDown);
      closeContextMenu();
    });
  }, 0);
}

// ============================================================
//  Import wizard
// ============================================================

let importResult = null;

async function openImport() {
  $('#imp-list').innerHTML = '';
  $('#imp-summary').textContent = '正在检测 Xshell 会话目录…';
  openDialog('dlg-import');

  try {
    const meta = await apiGet('/api/meta');
    const dirs = meta.xshDirs || [];
    const chips = $('#imp-dirs');
    chips.innerHTML = '';
    if (!dirs.length) {
      chips.innerHTML = '<span class="hint">未自动找到 Xshell 会话目录，请手动填写路径。</span>';
    }
    for (const d of dirs) {
      const c = el('span', 'chip', d.replace(/^.*Documents\\/i, '…\\'));
      c.title = d;
      c.onclick = () => { $('#imp-dir').value = d; scanImport(); };
      chips.appendChild(c);
    }
    if (dirs.length) {
      $('#imp-dir').value = meta.settings.lastXshDir || dirs[0];
      scanImport();
    }
  } catch (e) {
    $('#imp-summary').textContent = '读取失败：' + e.message;
  }
}

async function scanImport() {
  const dir = $('#imp-dir').value.trim();
  if (!dir) return;
  $('#imp-summary').textContent = '扫描中…';
  $('#imp-list').innerHTML = '';
  try {
    const res = await apiGet('/api/import/xsh/preview?dir=' + encodeURIComponent(dir));
    importResult = res;
    $('#imp-summary').textContent =
      `找到 ${res.total} 个可导入会话，跳过 ${(res.skipped || []).length} 个文件`;
    const list = $('#imp-list');
    list.innerHTML = '';
    for (const it of res.items) {
      const row = el('div', 'imp-item');
      const cb = document.createElement('input');
      cb.type = 'checkbox';
      cb.checked = true;
      cb.dataset.key = `${it.host}|${it.port}|${it.group}|${it.name}`;
      row.appendChild(cb);
      row.appendChild(el('span', 'name', it.name));
      const meta = el('span', 'meta',
        `${it.protocol.toUpperCase()} ${it.username ? it.username + '@' : ''}${it.host}:${it.port}`);
      row.appendChild(meta);
      if (it.group) row.appendChild(el('span', 'meta', '[' + it.group + ']'));
      if (it.warnings && it.warnings.length) {
        const w = el('span', 'meta', '⚠');
        w.title = it.warnings.join('\n');
        row.appendChild(w);
      }
      list.appendChild(row);
    }
  } catch (e) {
    $('#imp-summary').textContent = '扫描失败：' + e.message;
  }
}

async function doImport() {
  if (!importResult) return;
  const checked = Array.from($('#imp-list').querySelectorAll('input[type=checkbox]:checked'));
  if (!checked.length) { toast('请至少选择一个会话', 'err'); return; }
  const items = checked.map((cb) => {
    const [host, port, group, name] = cb.dataset.key.split('|');
    return { name, group, host, port: parseInt(port, 10) };
  });
  try {
    const res = await apiSend('POST', '/api/import/xsh', { dir: $('#imp-dir').value.trim(), items });
    closeDialog('dlg-import');
    await reloadSessions();
    toast(`导入完成：新增 ${res.added} 个，跳过 ${res.skipped} 个`, 'ok');
  } catch (e) {
    toast('导入失败：' + e.message, 'err');
  }
}

// ============================================================
//  Settings
// ============================================================

let hlDraft = [];
let qcDraft = [];

function openSettings() {
  const s = state.settings;
  $('#s-font').value = s.fontFamily || 'Consolas';
  $('#s-size').value = s.fontSize || 15;
  $('#s-scroll').value = s.scrollback || 5000;
  $('#s-scheme').value = s.colorScheme || 'xterm';
  $('#s-copyselect').checked = !!s.copyOnSelect;
  $('#s-rightpaste').checked = !!s.rightClickPaste;
  $('#s-blink').checked = !!s.cursorBlink;
  $('#s-logauto').checked = !!s.logAuto;
  $('#s-logts').checked = !!s.logTimestamp;
  $('#s-remember').checked = s.rememberPassword !== false;
  $('#s-autoshell').checked = s.openShellOnStart !== false;
  $('#s-logdir').value = s.logDir || '';
  hlDraft = JSON.parse(JSON.stringify(s.highlightRules || []));
  qcDraft = JSON.parse(JSON.stringify(s.quickCommands || []));
  renderHighlightEditor();
  renderQuickEditor();
  openDialog('dlg-settings');
}

function renderHighlightEditor() {
  const host = $('#hl-list');
  host.innerHTML = '';
  hlDraft.forEach((r, i) => {
    const row = el('div', 'hl-row');
    row.innerHTML = `
      <input class="n" value="${esc(r.name || '')}" placeholder="名称">
      <input class="p" value="${esc(r.pattern || '')}" placeholder="正则，如 (?i)error">
      <select class="c">
        <option value="1;31">红</option><option value="1;33">黄</option>
        <option value="1;32">绿</option><option value="1;36">青</option>
        <option value="1;34">蓝</option><option value="1;35">品红</option>
        <option value="1;37">白</option><option value="7">反显</option>
      </select>
      <label style="display:flex;gap:3px;align-items:center;color:var(--text-dim)">
        <input class="en" type="checkbox" ${r.enabled ? 'checked' : ''}>启用
      </label>
      <button class="del" title="删除">×</button>`;
    row.querySelector('.c').value = r.color || '1;31';
    row.querySelector('.del').onclick = () => { hlDraft.splice(i, 1); renderHighlightEditor(); };
    row.querySelector('.n').oninput = (e) => { r.name = e.target.value; };
    row.querySelector('.p').oninput = (e) => { r.pattern = e.target.value; };
    row.querySelector('.c').onchange = (e) => { r.color = e.target.value; };
    row.querySelector('.en').onchange = (e) => { r.enabled = e.target.checked; };
    host.appendChild(row);
  });
}

function renderQuickEditor() {
  const host = $('#qc-list');
  host.innerHTML = '';
  const fkeys = ['', 'F1', 'F2', 'F3', 'F4', 'F5', 'F6', 'F7', 'F8', 'F9', 'F10', 'F11', 'F12'];
  qcDraft.forEach((q, i) => {
    const row = el('div', 'hl-row');
    row.style.gridTemplateColumns = '1fr 2fr 88px 72px 26px';
    const opts = fkeys.map((f) =>
      `<option value="${f}"${(q.shortcut || '') === f ? ' selected' : ''}>${f || '无快捷键'}</option>`).join('');
    row.innerHTML = `
      <input class="n" value="${esc(q.name || '')}" placeholder="按钮名称">
      <input class="c" value="${esc(q.command || '')}" placeholder="要发送的命令">
      <select class="k" title="快捷键">${opts}</select>
      <label style="display:flex;gap:3px;align-items:center;color:var(--text-dim)" title="是否在命令后自动回车">
        <input class="nl" type="checkbox" ${q.sendNewline !== false ? 'checked' : ''}>回车
      </label>
      <button class="del">×</button>`;
    row.querySelector('.del').onclick = () => { qcDraft.splice(i, 1); renderQuickEditor(); };
    row.querySelector('.n').oninput = (e) => { q.name = e.target.value; };
    row.querySelector('.c').oninput = (e) => { q.command = e.target.value; };
    row.querySelector('.k').onchange = (e) => { q.shortcut = e.target.value; };
    row.querySelector('.nl').onchange = (e) => { q.sendNewline = e.target.checked; };
    host.appendChild(row);
  });
  if (!qcDraft.length) {
    host.innerHTML = '<div class="hint">还没有快速命令，点下方按钮添加。</div>';
  }
}

async function saveSettings() {
  const s = {
    ...state.settings,
    fontFamily: $('#s-font').value.trim() || 'Consolas',
    fontSize: parseInt($('#s-size').value, 10) || 15,
    scrollback: parseInt($('#s-scroll').value, 10) || 5000,
    colorScheme: $('#s-scheme').value,
    copyOnSelect: $('#s-copyselect').checked,
    rightClickPaste: $('#s-rightpaste').checked,
    cursorBlink: $('#s-blink').checked,
    logAuto: $('#s-logauto').checked,
    logTimestamp: $('#s-logts').checked,
    rememberPassword: $('#s-remember').checked,
    openShellOnStart: $('#s-autoshell').checked,
    logDir: $('#s-logdir').value.trim(),
    highlightRules: hlDraft,
    quickCommands: qcDraft,
  };
  try {
    state.settings = await apiSend('PUT', '/api/settings', s);
    closeDialog('dlg-settings');
    applySettings();
    renderQuickCommands();
    toast('设置已保存（新终端生效）', 'ok');
  } catch (e) {
    toast('保存失败：' + e.message, 'err');
  }
}

function applySettings() {
  const scheme = SCHEMES[state.settings.colorScheme] || SCHEMES.xterm;
  for (const t of state.tabs) {
    if (!t.term) continue;
    t.term.options.fontFamily = `"${state.settings.fontFamily}", "Microsoft YaHei Mono", monospace`;
    t.term.options.fontSize = state.settings.fontSize;
    t.term.options.cursorBlink = !!state.settings.cursorBlink;
    t.term.options.theme = scheme;
    try { t.fit.fit(); } catch (e) {}
  }
}

// renderQuickCommands rebuilds the quick-command buttons from state.settings.
async function refreshQuickCommands() {
  try {
    state.settings = await apiGet('/api/settings');
  } catch (e) { /* keep current */ }
  renderQuickCommands();
}

function renderQuickCommands() {
  const host = $('#quickcmds');
  host.innerHTML = '';
  state.quickButtons = [];
  for (const q of state.settings.quickCommands || []) {
    const b = el('button', 'qc-btn');
    // The button shows only the user-facing NAME; the command itself lives in
    // the tooltip so the bar stays readable and secrets never show up here.
    const label = (q.name && q.name.trim()) ? q.name.trim() : (q.command || '').split(/\r?\n/)[0];
    b.textContent = label;
    const shortcut = normalizeShortcut(q.shortcut);
    const tipParts = [];
    if (q.command) tipParts.push(q.command);
    if (shortcut) tipParts.push(`Ctrl+${shortcut}`);
    b.title = tipParts.join('  ');
    b.dataset.shortcut = shortcut || '';
    if (shortcut) {
      b.classList.add('has-key');
      b.dataset.key = '^' + shortcut;
    }
    b.onclick = () => runQuickCommand(q);
    host.appendChild(b);
    state.quickButtons.push({ el: b, q, shortcut });
  }
  bindQuickShortcuts();
}

// normalizeShortcut accepts "F1", "Ctrl+F1" or "ctrl+f1" and returns "F1".
function normalizeShortcut(raw) {
  if (!raw) return '';
  let s = String(raw).trim().toUpperCase();
  s = s.replace(/^CTRL\+/, '');
  if (!/^F([1-9]|1[0-2])$/.test(s)) return '';
  return s;
}

// bindQuickShortcuts installs Ctrl+F1..F12 handlers for the quick buttons.
// The terminal must not receive these combos, so the handler runs in the
// capture phase and stops propagation.
let quickShortcutHandler = null;

function bindQuickShortcuts() {
  if (quickShortcutHandler) {
    document.removeEventListener('keydown', quickShortcutHandler, true);
  }
  quickShortcutHandler = (e) => {
    // Never fire while a password is being typed.
    if (hasInlineSecret()) return;
    if (!e.ctrlKey || e.altKey || e.shiftKey || e.metaKey) return;
    const m = /^F([1-9]|1[0-2])$/.exec(e.key);
    if (!m) return;
    const key = 'F' + m[1];
    const hit = (state.quickButtons || []).find((x) => x.shortcut === key);
    if (!hit) return;
    e.preventDefault();
    e.stopPropagation();
    runQuickCommand(hit.q);
    // Flash the button so the user sees what fired.
    if (hit.el) {
      hit.el.classList.add('flash');
      setTimeout(() => hit.el.classList.remove('flash'), 180);
    }
  };
  document.addEventListener('keydown', quickShortcutHandler, true);
}

// guardTransientInput discards terminal keystrokes for a short window. Used
// right after a password is submitted so the shortcut that triggered the
// submission is not replayed into the remote shell.
const guardedTabs = new WeakMap();

function guardTransientInput(tab, ms) {
  guardedTabs.set(tab, Date.now() + ms);
  setTimeout(() => {
    if (guardedTabs.get(tab) && Date.now() >= guardedTabs.get(tab)) guardedTabs.delete(tab);
  }, ms + 50);
}

// isInputGuarded reports whether keystrokes should be dropped for this tab.
// isControlChar reports whether the terminal data is a single control
// character such as 0x03 (Ctrl+C). Those must never be filtered out, even
// while a password prompt or the post-submit guard window is active.
function isControlChar(data) {
  if (data.length !== 1) return false;
  const code = data.charCodeAt(0);
  return code >= 0 && code <= 0x1f;
}

function isInputGuarded(tab) {
  const until = guardedTabs.get(tab);
  if (!until) return false;
  if (Date.now() < until) return true;
  guardedTabs.delete(tab);
  return false;
}

// answeredPrompts maps a tab to the seq of the last prompt it answered.
// The server numbers every prompt, so a retry after a wrong password has a
// new seq and is allowed through, while a duplicate delivery of the same
// prompt is not answered twice.
const answeredPrompts = new WeakMap();
// runQuickCommand sends a saved command to the active terminal.
//
// It also serves as a one-click way to answer a password prompt: if the tab is
// waiting for a secret, the command text IS the secret and must go to the auth
// call instead of the remote shell. Without this, clicking a button that holds
// a password silently typed it into the shell and the login never completed.
async function runQuickCommand(q) {
  const t = state.activeTab;
  if (!t) { toast('请先打开一个终端', 'err'); return; }
  const text = q.command || '';

  // Resolve whether this tab is waiting for a secret.
  let kind = t.pendingPromptKind || '';
  if (!kind) {
    try {
      const st = await apiGet('/api/prompt/state?tabId=' + encodeURIComponent(t.id));
      kind = st.kind || '';
      t.pendingPromptKind = kind;
      syncQuickInputMode();
    } catch (e) { /* treat as normal command */ }
  }

  if (kind === 'password' || kind === 'passphrase') {
    // Refuse to answer the SAME prompt twice. A retry carries a new seq, so
    // it is never blocked by this guard.
    const seq = t.promptSeq || 0;
    if (seq && answeredPrompts.get(t) === seq) return;
    if (seq) answeredPrompts.set(t, seq);
    // Use the command text exactly, with a defensive strip of anything that
    // looks like the shortcut hint. The hint lives in the tooltip only; if it
    // ever leaks into the value the server rejects the password.
    let secret = text.replace(/[\r\n]+$/, '');
    const hint = /\s{2,}Ctrl\+F\d{1,2}\s*$/.exec(secret);
    if (hint) secret = secret.slice(0, hint.index);
    try {
      await apiSend('POST', '/api/prompt', { tabId: t.id, answers: [secret], accept: true });
      cancelInlineSecret(t);
      // Swallow any keystroke that is still arriving from the same gesture
      // (e.g. the Ctrl+F9 that triggered this button), otherwise the shortcut
      // text would be echoed into the freshly authenticated shell.
      guardTransientInput(t, 400);
      if (t.term) t.term.focus();
    } catch (e) {
      toast('提交密码失败：' + e.message, 'err');
    } finally {
      // Nothing to clean up: the generation number already marks it answered.
    }
    return;
  }

  const nl = q.sendNewline !== false;
  sendToActive(text, nl);
}

function sendToActive(cmd, newline) {
  const t = state.activeTab;
  if (!t) { toast('请先打开一个终端', 'err'); return; }
  // Last line of defence: while the tab waits for a secret, nothing may reach
  // the shell. Route it through the prompt path instead.
  if (t.pendingPromptKind === 'password' || t.pendingPromptKind === 'passphrase') {
    runQuickCommand({ command: cmd, sendNewline: newline !== false });
    return;
  }
  const addNewline = newline !== false;
  if (state.broadcastMode) {
    const ids = Array.from(state.broadcastSelected);
    if (!ids.length) { toast('请先勾选要广播的终端', 'err'); return; }
    apiSend('POST', '/api/broadcast', { tabIds: ids, command: cmd, newline: addNewline })
      .then((r) => toast(`已发送到 ${r.sent} 个终端`, 'ok'))
      .catch((e) => toast(e.message, 'err'));
    return;
  }
  if (t.ws && t.ws.readyState === WebSocket.OPEN) {
    const payload = addNewline ? cmd + '\r' : cmd;
    t.ws.send(JSON.stringify({ t: 'in', d: btoa(unescape(encodeURIComponent(payload))) }));
  }
  if (t.term) t.term.focus();
}

// ============================================================
//  Keys manager
// ============================================================

async function openKeys() {
  openDialog('dlg-keys');
  if (!state.keysDir) {
    const r = await apiGet('/api/keys').catch(() => null);
    if (r) state.keysDir = r.dir;
  }
  $('#k-dir').value = state.keysDir;
  await refreshKeys();
}

async function refreshKeys() {
  const dir = $('#k-dir').value.trim() || state.keysDir;
  try {
    const r = await apiGet('/api/keys?dir=' + encodeURIComponent(dir));
    const list = $('#k-list');
    list.innerHTML = '';
    for (const k of r.keys || []) {
      const row = el('div', 'imp-item');
      row.appendChild(el('span', 'name', k.name));
      row.appendChild(el('span', 'meta', k.type || '—'));
      row.appendChild(el('span', 'meta', k.hasPassphrase ? '🔒 有口令' : ''));
      if (k.fingerprint) {
        const f = el('span', 'meta', k.fingerprint.slice(0, 26) + '…');
        f.title = k.fingerprint;
        row.appendChild(f);
      }
      const use = el('button', '', '复制公钥');
      use.onclick = async () => {
        try { await navigator.clipboard.writeText(k.publicLine || ''); toast('公钥已复制', 'ok'); }
        catch { toast('复制失败', 'err'); }
      };
      row.appendChild(use);
      list.appendChild(row);
    }
    if (!(r.keys || []).length) list.innerHTML = '<div class="imp-item"><span class="meta">目录中没有密钥文件</span></div>';
  } catch (e) {
    toast(e.message, 'err');
  }

  try {
    const kh = await apiGet('/api/knownhosts');
    const list = $('#kh-list');
    list.innerHTML = '';
    for (const entry of kh.entries || []) {
      const row = el('div', 'imp-item');
      const [addr, type, ...fp] = entry.split(' ');
      row.appendChild(el('span', 'name', addr));
      row.appendChild(el('span', 'meta', type));
      const f = el('span', 'meta', fp.join(' '));
      f.style.fontSize = '10px';
      row.appendChild(f);
      const del = el('button', '', '删除');
      del.onclick = async () => {
        try {
          await apiSend('DELETE', '/api/knownhosts?addr=' + encodeURIComponent(addr));
          refreshKeys();
          toast('已删除', 'ok');
        } catch (e) { toast(e.message, 'err'); }
      };
      row.appendChild(del);
      list.appendChild(row);
    }
    if (!(kh.entries || []).length) list.innerHTML = '<div class="imp-item"><span class="meta">暂无记录</span></div>';
  } catch (e) { /* ignore */ }
}

async function generateKey() {
  const body = {
    dir: $('#k-dir').value.trim(),
    name: $('#k-name').value.trim(),
    type: $('#k-type').value,
    passphrase: $('#k-pass').value,
  };
  try {
    const info = await apiSend('POST', '/api/keys', body);
    toast('已生成：' + info.path, 'ok');
    $('#k-pass').value = '';
    await refreshKeys();
  } catch (e) {
    toast('生成失败：' + e.message, 'err');
  }
}

// ============================================================
//  File picker
// ============================================================

let filePickerTarget = null;

async function openFilePicker(inputId) {
  filePickerTarget = inputId;
  const cur = $('#' + inputId).value.trim();
  const start = cur && !cur.includes('~') ? cur.replace(/[\\/][^\\/]*$/, '') : '';
  filePickerMulti = null;
  await loadFileList(start);
  openDialog('dlg-file');
}

// openFilePickerMulti lets the user tick several files, then calls onDone.
let filePickerMulti = null;

async function openFilePickerMulti(startDir, onDone) {
  filePickerMulti = { paths: [], onDone };
  await loadFileList(startDir || '');
  const ok = $('#btn-fp-ok');
  ok.textContent = '上传选中 (0)';
  openDialog('dlg-file');
}

async function loadFileList(dir) {
  try {
    const r = await apiGet('/api/fs/list' + (dir ? '?dir=' + encodeURIComponent(dir) : ''));
    $('#fp-dir').value = r.dir;
    const list = $('#fp-list');
    list.innerHTML = '';
    const up = r.dir.replace(/[\\/][^\\/]*$/, '');
    if (up && up !== r.dir) {
      const row = el('div', 'imp-item');
      row.appendChild(el('span', 'name', '..'));
      row.onclick = () => loadFileList(up);
      list.appendChild(row);
    }
    for (const it of r.items) {
      const row = el('div', 'imp-item');
      if (filePickerMulti) {
        // Multi-select mode: checkbox per file, toggle on click.
        const cb = document.createElement('input');
        cb.type = 'checkbox';
        cb.checked = filePickerMulti.paths.includes(it.path);
        row.appendChild(cb);
        row.appendChild(el('span', 'name', (it.isDir ? '📁 ' : '📄 ') + it.name));
        if (it.isDir) {
          row.onclick = (ev) => { if (ev.target !== cb) loadFileList(it.path); };
        } else {
          row.onclick = (ev) => {
            if (ev.target !== cb) cb.checked = !cb.checked;
            const set = new Set(filePickerMulti.paths);
            if (cb.checked) set.add(it.path); else set.delete(it.path);
            filePickerMulti.paths = Array.from(set);
            row.classList.toggle('sel', cb.checked);
            $('#btn-fp-ok').textContent = '上传选中 (' + filePickerMulti.paths.length + ')';
          };
          if (filePickerMulti.paths.includes(it.path)) row.classList.add('sel');
        }
      } else {
        row.appendChild(el('span', 'name', (it.isDir ? '📁 ' : '📄 ') + it.name));
        if (it.isDir) {
          row.onclick = () => loadFileList(it.path);
        } else {
          row.onclick = () => {
            const sib = $('#fp-list').querySelectorAll('.imp-item.sel');
            sib.forEach((s) => s.classList.remove('sel'));
            row.classList.add('sel');
            row.dataset.path = it.path;
            $('#fp-list').dataset.selected = it.path;
          };
        }
      }
      list.appendChild(row);
    }
  } catch (e) {
    toast(e.message, 'err');
  }
}

// ============================================================
//  Wiring
// ============================================================

// showTabMenu renders the tab context menu: duplicate, reconnect, close.
function showTabMenu(ev, tab) {
  closeContextMenu();
  const m = el('div', 'ctx-menu');
  Object.assign(m.style, {
    position: 'fixed', left: ev.clientX + 'px', top: ev.clientY + 'px',
    background: 'var(--bg-elev)', border: '1px solid var(--border)',
    borderRadius: '6px', padding: '4px', zIndex: 400, minWidth: '160px',
    boxShadow: '0 8px 24px rgba(0,0,0,.5)', fontSize: '12px',
  });
  const add = (label, fn) => {
    const it = el('div', '', label);
    Object.assign(it.style, { padding: '5px 10px', borderRadius: '4px', cursor: 'pointer' });
    it.onmouseenter = () => { it.style.background = 'var(--bg-hover)'; };
    it.onmouseleave = () => { it.style.background = ''; };
    it.onclick = () => { closeContextMenu(); fn(); };
    it.onmousedown = (e2) => e2.stopPropagation();
    m.appendChild(it);
  };

  add('复制窗口', () => duplicateTab(tab));
  add('重新连接', () => reconnectTab(tab));
  add('关闭当前', () => closeTab(tab));
  add('关闭所有', () => closeAllTabs());

  document.body.appendChild(m);
  setTimeout(() => {
    document.addEventListener('mousedown', function onDown(e2) {
      if (e2.target.closest('.ctx-menu')) return;
      document.removeEventListener('mousedown', onDown);
      closeContextMenu();
    });
  }, 0);
}

// duplicateTab opens another connection to the same target.
async function duplicateTab(tab) {
  const c = tab.connInfo || {};
  // Local shells have no host; they are duplicated by shell id.
  if (c.protocol === 'local' || tab.shellId) {
    const shellId = tab.shellId || (state.shells.find((sh) => sh.name === tab.title) || {}).id;
    if (shellId) { await openLocalShell(shellId); return; }
    toast('无法复制本地终端', 'err');
    return;
  }
  if (c.protocol === 'serial') {
    toast('串口会话请从左侧会话树重新打开', 'err');
    return;
  }
  const sid = tab.sessionId || '';
  if (sid) { await openSession(sid); return; }
  if (!c.host) {
    toast('这个终端没有可复制的连接信息', 'err');
    return;
  }
  // Quick-connect style: rebuild an override from connInfo.
  await openSession('', {
    name: tab.title, protocol: c.protocol, host: c.host, port: c.port,
    username: c.username, authType: 'password', password: '',
    terminalType: 'xterm-256color', keepAliveSec: 30,
  });
}

// reconnectTab closes the current tab and opens the same target again.
async function reconnectTab(tab) {
  const c = tab.connInfo || {};
  const sid = tab.sessionId || '';
  const shellId = tab.shellId || '';
  const title = tab.title;
  await closeTab(tab);
  if (sid) { await openSession(sid); return; }
  if (c.protocol === 'local' || shellId) {
    if (shellId) { await openLocalShell(shellId); return; }
    const byName = (state.shells.find((sh) => sh.name === title) || {}).id;
    if (byName) { await openLocalShell(byName); return; }
  }
  if (c.host) {
    await openSession('', {
      name: title, protocol: c.protocol, host: c.host, port: c.port,
      username: c.username, authType: 'password', password: '',
      terminalType: 'xterm-256color', keepAliveSec: 30,
    });
  }
}

// closeAllTabs closes every open terminal.
async function closeAllTabs() {
  for (const t of [...state.tabs]) {
    try { await closeTab(t); } catch (e) { /* keep going */ }
  }
}

// showTermMenu renders the terminal context menu at the pointer.
function showTermMenu(ev, tab, selection) {
  closeContextMenu();
  const m = el('div', 'ctx-menu');
  Object.assign(m.style, {
    position: 'fixed', left: ev.clientX + 'px', top: ev.clientY + 'px',
    background: 'var(--bg-elev)', border: '1px solid var(--border)',
    borderRadius: '6px', padding: '4px', zIndex: 400, minWidth: '170px',
    boxShadow: '0 8px 24px rgba(0,0,0,.5)', fontSize: '12px',
  });
  const add = (label, fn, disabled) => {
    const it = el('div', '', label);
    Object.assign(it.style, {
      padding: '5px 10px', borderRadius: '4px',
      cursor: disabled ? 'default' : 'pointer',
      color: disabled ? 'var(--text-dim)' : 'var(--text)',
      opacity: disabled ? '.55' : '1',
    });
    if (!disabled) {
      it.onmouseenter = () => { it.style.background = 'var(--bg-hover)'; };
      it.onmouseleave = () => { it.style.background = ''; };
      it.onclick = () => { closeContextMenu(); fn(); };
      it.onmousedown = (e2) => e2.stopPropagation();
    }
    m.appendChild(it);
    return it;
  };

  add('查找…', () => openFindDialog(tab, selection));
  add('复制', () => {
    if (selection) navigator.clipboard.writeText(selection).catch(() => {});
  }, !selection);
  add('粘贴', () => {
    navigator.clipboard.readText().then((text) => {
      if (text && tab.ws && tab.ws.readyState === WebSocket.OPEN) {
        tab.ws.send(JSON.stringify({ t: 'in', d: btoa(unescape(encodeURIComponent(text))) }));
      }
    }).catch(() => {});
  });
  add('全选', () => {
    if (tab.term) tab.term.selectAll();
  });
  add('清屏', () => {
    if (tab.term) tab.term.clear();
  });

  document.body.appendChild(m);
  setTimeout(() => {
    document.addEventListener('mousedown', function onDown(e2) {
      if (e2.target.closest('.ctx-menu')) return;
      document.removeEventListener('mousedown', onDown);
      closeContextMenu();
    });
  }, 0);
}

// openFindDialog opens the find panel. If text is selected it prefills the
// query, which is how most people search from a right-click.
function openFindDialog(tab, selection) {
  toggleSearchPanel(true);
  const inp = $('#search-input');
  if (!inp) return;
  if (selection && selection.trim()) inp.value = selection.trim();
  setTimeout(() => {
    inp.focus();
    inp.select();
    if (inp.value) doSearch(false);
  }, 40);
}

function wireEvents() {
  $('#btn-new').onclick = () => openSessionEditor(null);
  $('#btn-refresh').onclick = () => refreshSessions(true);
  $('#btn-import').onclick = openImport;
  $('#btn-sidebar-toggle').onclick = toggleSidebar;
  $('#btn-sidebar-expand').onclick = toggleSidebar;
  $('#btn-settings').onclick = openSettings;
  $('#btn-keys').onclick = openKeys;
  $('#btn-quick-connect').onclick = () => { $('#qc-host').value = ''; openDialog('dlg-quick'); setTimeout(() => $('#qc-host').focus(), 30); };
  $('#btn-local').onclick = (e) => showLocalShellMenu(e.currentTarget);

  $('#btn-session-save').onclick = saveSession;
  $('#btn-session-cancel').onclick = () => closeDialog('dlg-session');
  $('#btn-add-fwd').onclick = () => addFwdRow(null);
  $('#btn-pick-key').onclick = () => openFilePicker('f-keypath');
  $('#f-authtype').onchange = syncAuthFields;
  $('#f-protocol').onchange = syncProtocolFields;
  $$('#dlg-session .tabs-mini button').forEach((b) => {
    b.onclick = () => switchSessionTab(b.dataset.tab);
  });

  $('#btn-imp-scan').onclick = scanImport;
  $('#btn-imp-cancel').onclick = () => closeDialog('dlg-import');
  $('#btn-imp-do').onclick = doImport;

  $('#btn-qc-cancel').onclick = () => closeDialog('dlg-quick');
  $('#btn-qc-go').onclick = () => {
    const raw = $('#qc-host').value.trim();
    if (!raw) return;
    closeDialog('dlg-quick');
    quickConnect(raw);
  };
  $('#qc-host').onkeydown = (e) => { if (e.key === 'Enter') $('#btn-qc-go').click(); };

  $('#btn-set-cancel').onclick = () => closeDialog('dlg-settings');
  $('#btn-set-save').onclick = saveSettings;
  // The '+' in the quick-command bar jumps to the editor in settings.
  $('#btn-add-quick').onclick = () => {
    openSettings();
    // Scroll to the quick-command section and start with one blank row.
    setTimeout(() => {
      const host = $('#qc-list');
      if (host) host.scrollIntoView({ block: 'center', behavior: 'smooth' });
      if (!qcDraft.length) {
        qcDraft.push({ id: 'q' + Date.now(), name: '', command: '', shortcut: '' });
        renderQuickEditor();
      }
    }, 120);
  };

  $('#btn-add-hl').onclick = () => {
    hlDraft.push({ id: 'h' + Date.now(), name: '新规则', pattern: '', color: '1;31', enabled: true });
    renderHighlightEditor();
  };
  $('#btn-add-qc').onclick = () => {
    qcDraft.push({ id: 'q' + Date.now(), name: '新命令', command: '' });
    renderQuickEditor();
  };

  $('#btn-keys-close').onclick = () => closeDialog('dlg-keys');
  $('#btn-k-refresh').onclick = () => { state.keysDir = $('#k-dir').value.trim(); refreshKeys(); };
  $('#btn-k-gen').onclick = generateKey;

  $('#btn-fp-cancel').onclick = () => closeDialog('dlg-file');
  $('#btn-fp-up').onclick = () => {
    const dir = $('#fp-dir').value;
    const up = dir.replace(/[\\/][^\\/]*$/, '');
    if (up && up !== dir) loadFileList(up);
  };
  $('#btn-fp-ok').onclick = () => {
    if (filePickerMulti) {
      const paths = filePickerMulti.paths.slice();
      if (!paths.length) { toast('请至少选择一个文件', 'err'); return; }
      const done = filePickerMulti.onDone;
      closeDialog('dlg-file');
      filePickerMulti = null;
      $('#btn-fp-ok').textContent = '选择此文件';
      if (done) done(paths);
      return;
    }
    const sel = $('#fp-list').dataset.selected;
    if (!sel) { toast('请选择一个文件', 'err'); return; }
    if (filePickerTarget) $('#' + filePickerTarget).value = sel;
    closeDialog('dlg-file');
  };

  $('#search').oninput = renderTree;

  // ZMODEM upload: explicit button + drag & drop onto the terminal.
  $('#btn-upload').onclick = openUploadPicker;
  initDragUpload();


  // tab-bar actions
  $('#btn-split-v').onclick = () => toggleSplit('row');
  $('#btn-split-h').onclick = () => toggleSplit('col');
  $('#btn-broadcast').onclick = () => {
    state.broadcastMode = !state.broadcastMode;
    $('#btn-broadcast').classList.toggle('on', state.broadcastMode);
    if (!state.broadcastMode) state.broadcastSelected.clear();
    if (state.activeTab && state.broadcastMode) state.broadcastSelected.add(state.activeTab.id);
    renderTabs();
    updateBroadcastLabel();
  };
  // Find dialog
  $('#btn-search-term').onclick = () => openFindDialog(state.activeTab, '');
  $('#search-close').onclick = () => toggleSearchPanel(false);
  const close2 = $('#search-close2');
  if (close2) close2.onclick = () => toggleSearchPanel(false);
  const findBtn = $('#search-find');
  if (findBtn) findBtn.onclick = () => doSearch($('#search-dir-up') && $('#search-dir-up').checked);
  $('#search-input').onkeydown = (e) => {
    if (e.key === 'Enter') {
      e.preventDefault();
      // Shift+Enter always searches upward regardless of the radio.
      const up = e.shiftKey || ($('#search-dir-up') && $('#search-dir-up').checked);
      doSearch(up);
    }
    if (e.key === 'Escape') { e.preventDefault(); toggleSearchPanel(false); }
  };
  // Live search as you type (matches Xshell's incremental feel).
  $('#search-input').oninput = () => {
    const q = $('#search-input').value;
    const t = state.activeTab;
    if (!t || !t.search) return;
    if (!q) { try { t.search.clearDecorations(); } catch (err) {} const c = $('#search-count'); if (c) c.textContent = ''; return; }
    doSearch($('#search-dir-up') && $('#search-dir-up').checked);
  };
  const caseBox = $('#search-case');
  if (caseBox) caseBox.onchange = () => doSearch(false);
  const regexBox = $('#search-regex');
  if (regexBox) regexBox.onchange = () => doSearch(false);

  // NOTE: quick-command clicks are handled by each button's own onclick
  // (renderQuickCommands -> b.onclick). A delegated listener here fired a
  // second time using the button's *tooltip* text and sent that to the shell,
  // which is how a saved password got echoed as a command.

  // Right-click inside the terminal: show a small menu (查找 / 复制 / 粘贴).
  // The plain right-click-paste shortcut still works when enabled, but the
  // menu is what exposes the find dialog.
  document.addEventListener('contextmenu', (e) => {
    if (!e.target.closest('.xterm')) return;
    e.preventDefault();
    const t = state.activeTab;
    if (!t) return;
    const sel = t.term ? t.term.getSelection() : '';
    showTermMenu(e, t, sel);
  });

  // Legacy paste path retained for keyboard shortcuts.
  document.addEventListener('contextmenu', (e) => {
    if (e.target.closest('.xterm') && state.settings.rightClickPaste) {
      e.preventDefault();
      navigator.clipboard.readText().then((text) => {
        const t = state.activeTab;
        if (t && t.ws && t.ws.readyState === WebSocket.OPEN && text) {
          t.ws.send(JSON.stringify({ t: 'in', d: btoa(unescape(encodeURIComponent(text))) }));
        }
      }).catch(() => {});
    }
  });

  // dialog backdrop
  $('#dialog-backdrop').onclick = () => {
    // Don't dismiss the prompt dialog: it's blocking a connection attempt.
    if (!$('#dlg-prompt').classList.contains('hidden')) return;
    closeAllDialogs();
  };

  // global shortcuts
  document.addEventListener('keydown', (e) => {
    const mod = e.ctrlKey || e.metaKey;
    if (e.key === 'Escape') {
      // An inline password prompt consumes Escape itself.
      if (hasInlineSecret()) return;
      if (!$('#search-panel').classList.contains('hidden')) { toggleSearchPanel(false); return; }
      closeAllDialogs();
      return;
    }
    if (!mod) return;
    // While a password prompt is active, only Escape (handled elsewhere)
    // is meaningful; block the app-level shortcuts.
    if (hasInlineSecret()) return;
    if (e.key === 'k') { e.preventDefault(); $('#search').focus(); }
    if (e.key === 'F' || (e.key === 'f' && e.shiftKey)) { e.preventDefault(); toggleSearchPanel(true); }
    if (e.key === 'w' && e.shiftKey) {
      e.preventDefault();
      if (state.activeTab) closeTab(state.activeTab);
    }
    if (e.key === 't' && e.shiftKey) { e.preventDefault(); openSessionEditor(null); }
    // Ctrl+B toggles the sidebar, matching the shortcut users expect from
    // editors and the reference UI.
    if (e.key === 'b' && !e.shiftKey) { e.preventDefault(); toggleSidebar(); }
  });

  // Restore the collapsed state saved by the previous session.
  initSidebarWidth();
  try {
    if (localStorage.getItem(SIDEBAR_KEY) === '1') {
      setSidebarCollapsed(true, { refit: false });
    }
  } catch (e) { /* ignore */ }

  // F5 refreshes the session list (like a desktop app), unless a dialog is
  // open or a secret prompt owns the keyboard.
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'F5') return;
    if (hasInlineSecret()) return;
    if (document.querySelector('.dialog:not(.hidden)')) return;
    e.preventDefault();
    refreshSessions(true);
  });

  // Right-click on empty sidebar space (or the tree background) opens the
  // app menu. Rows install their own handler and stop propagation.
  for (const host of [$('#sidebar'), $('#tree')]) {
    if (!host) continue;
    host.addEventListener('contextmenu', (ev) => {
      if (ev.target.closest('.node')) return;
      ev.preventDefault();
      showSidebarMenu(ev, '');
    });
  }

  window.addEventListener('resize', () => refitAllSoon());
  // Keep the terminal size in sync when the sidebar or dialogs change layout.
  new ResizeObserver(() => refitAllSoon()).observe($('#panes'));
}

function updateBroadcastLabel() {
  const b = $('#btn-broadcast');
  if (!state.broadcastMode) { b.textContent = '广播'; return; }
  b.textContent = `广播 (${state.broadcastSelected.size})`;
}

// visiblePane returns the pane a new tab should go into: the active pane when
// it is actually rendered, otherwise pane-0. Only rendered panes can show a
// terminal, so this is what keeps new tabs from being created invisible.
// estimateTermSize guesses the cols/rows the terminal will have, using the
// pane that is about to receive it. The cell size is measured from a real
// xterm instance when one is available; otherwise a conservative estimate is
// used. Sending realistic numbers up front avoids a visible reflow and keeps
// programs like vim from starting out with the wrong PTY size.
function estimateTermSize(pane) {
  const host = (pane && pane.termHost) || $('#panes');
  const rect = host ? host.getBoundingClientRect() : { width: 0, height: 0 };
  const w = rect.width || window.innerWidth;
  const h = rect.height || window.innerHeight;

  // Prefer the real cell metrics from any live terminal (they depend on the
  // configured font, zoom and DPI).
  let cellW = 0, cellH = 0;
  for (const t of state.tabs) {
    const d = t.term && t.term._core && t.term._core._renderService
      && t.term._core._renderService.dimensions;
    if (d && d.css && d.css.cell && d.css.cell.width > 0 && d.css.cell.height > 0) {
      cellW = d.css.cell.width; cellH = d.css.cell.height;
      break;
    }
  }
  if (!cellW) {
    const font = (state.settings || {}).fontSize || 15;
    cellW = font * 0.6;
    cellH = font * 1.2;
  }
  return {
    cols: Math.max(20, Math.floor((w - 10) / cellW)),
    rows: Math.max(5, Math.floor((h - 6) / cellH)),
  };
}

function visiblePane() {
  const rendered = state.splitMode ? state.panes.slice(0, 2) : state.panes.slice(0, 1);
  const wanted = state.panes.find((p) => p.id === state.activePane);
  if (wanted && rendered.includes(wanted)) return wanted;
  return rendered[0] || state.panes[0];
}

function toggleSplit(mode) {
  const wasSplit = !!state.splitMode;
  state.splitMode = state.splitMode === mode ? null : mode;

  if (state.splitMode) {
    // Splitting: move the active tab into the second pane.
    const active = state.activeTab;
    if (state.panes.length < 2) state.panes.push({ id: 'pane-1', tabs: [], activeId: null });
    const target = state.panes[1];
    if (active && !target.tabs.includes(active) && active.pane === state.panes[0]) {
      state.panes[0].tabs = state.panes[0].tabs.filter((t) => t !== active);
      if (state.panes[0].activeId === active.id) {
        state.panes[0].activeId = state.panes[0].tabs.length
          ? state.panes[0].tabs[state.panes[0].tabs.length - 1].id : null;
      }
      target.tabs.push(active);
      target.activeId = active.id;
      active.pane = target;
    }
  } else if (wasSplit) {
    // Unsplitting: fold every tab from the extra pane back into pane 0,
    // otherwise renderPanes() would stop rendering them and the terminal
    // would vanish from the DOM.
    const first = state.panes[0];
    for (let i = 1; i < state.panes.length; i++) {
      const extra = state.panes[i];
      for (const t of extra.tabs) {
        if (!first.tabs.includes(t)) first.tabs.push(t);
        t.pane = first;
      }
      if (extra.activeId && !first.activeId) first.activeId = extra.activeId;
      extra.tabs = [];
      extra.activeId = null;
    }
    if (!first.activeId && first.tabs.length) {
      first.activeId = first.tabs[first.tabs.length - 1].id;
    }
    // Only pane-0 will be rendered, so it must be the active pane.
    state.activePane = first.id;
    if (first.activeId) {
      const t = state.tabs.find((x) => x.id === first.activeId);
      if (t) state.activeTab = t;
    }
  }

  $('#btn-split-v').classList.toggle('on', state.splitMode === 'row');
  $('#btn-split-h').classList.toggle('on', state.splitMode === 'col');
  renderPanes();
  renderTabs();
}

// ============================================================
//  ZMODEM upload (drag & drop)
// ============================================================

// Dragging files onto the terminal starts a ZMODEM upload to the remote `rz`.
// A browser drag exposes only file names, so we ask the backend to resolve
// them to absolute paths and then stream them.
// initDragUpload wires drag-and-drop file upload.
//
// IMPORTANT: the listeners live on `document`, not on #panes. renderPanes()
// rebuilds the pane DOM (host.innerHTML = ''), which would destroy listeners
// attached to those elements — that was why dragging a file did nothing.
// Listening on document and checking `closest('#panes')` survives re-renders.
function initDragUpload() {
  if (window.__dragUploadBound) return;
  window.__dragUploadBound = true;

  let overlay = null;

  const showOverlay = () => {
    if (overlay) return;
    overlay = document.createElement('div');
    overlay.className = 'drop-overlay';
    overlay.innerHTML = '<div class="drop-box"><div class="drop-icon">⤓</div>' +
      '<div>松开以上传到当前目录（ZMODEM / rz）</div></div>';
    document.body.appendChild(overlay);
  };
  const hideOverlay = () => {
    if (overlay) { overlay.remove(); overlay = null; }
  };

  const inTerminal = (target) => !!(target && target.closest && target.closest('#panes'));

  // dragover must be prevented on document for the drop event to fire at all.
  document.addEventListener('dragover', (e) => {
    if (!inTerminal(e.target)) return;
    if (!state.activeTab) return;
    e.preventDefault();
    if (e.dataTransfer) e.dataTransfer.dropEffect = 'copy';
    showOverlay();
  }, true);

  document.addEventListener('dragleave', (e) => {
    if (!inTerminal(e.target)) return;
    if (!inTerminal(e.relatedTarget)) hideOverlay();
  }, true);

  document.addEventListener('drop', async (e) => {
    if (!inTerminal(e.target)) return;
    e.preventDefault();
    e.stopPropagation();
    hideOverlay();

    const tab = state.activeTab;
    if (!tab) { toast('请先打开一个终端', 'err'); return; }

    // Collect the actual File objects. Their bytes are what we can access.
    const files = [];
    if (e.dataTransfer && e.dataTransfer.items) {
      for (const item of e.dataTransfer.items) {
        if (item.kind !== 'file') continue;
        const f = item.getAsFile();
        if (f) files.push(f);
      }
    }
    if (!files.length && e.dataTransfer && e.dataTransfer.files) {
      for (const f of e.dataTransfer.files) files.push(f);
    }
    if (!files.length) {
      toast('没有读取到文件', 'err');
      return;
    }

    await uploadFiles(tab, files);
  }, true);
}

// pickCandidates asks the user which resolved paths to upload.
function pickCandidates(cands, names) {
  return new Promise((resolve) => {
    const body = $('#prompt-body');
    const foot = $('#prompt-foot');
    $('#prompt-title').textContent = '选择要上传的文件';
    body.innerHTML = '';
    foot.innerHTML = '';
    const hint = el('p', 'hint', '拖入的文件名在本地匹配到多个位置，请选择：');
    body.appendChild(hint);
    const list = el('div', 'imp-list');
    cands.forEach((c, i) => {
      const row = el('div', 'imp-item');
      const cb = document.createElement('input');
      cb.type = 'checkbox';
      cb.checked = true;
      cb.dataset.index = String(i);
      row.appendChild(cb);
      row.appendChild(el('span', 'name', c.name));
      const meta = el('span', 'meta', c.path + '  (' + (c.size || 0) + ' B)');
      meta.style.fontSize = '10px';
      row.appendChild(meta);
      list.appendChild(row);
    });
    body.appendChild(list);
    const ok = el('button', 'primary', '上传选中');
    ok.onclick = () => {
      const picked = Array.from(body.querySelectorAll('input:checked'))
        .map((cb) => cands[Number(cb.dataset.index)].path);
      closeDialog('dlg-prompt');
      resolve(picked.length ? picked : null);
    };
    const cancel = el('button', '', '取消');
    cancel.onclick = () => { closeDialog('dlg-prompt'); resolve(null); };
    foot.append(cancel, ok);
    openDialog('dlg-prompt');
  });
}

// uploadFiles posts the file bytes to the backend, which stages them and
// speaks ZMODEM to the remote `rz`. This works for dragged files because it
// never needs their local path.
async function uploadFiles(tab, files) {
  if (!files || !files.length) return;
  const fd = new FormData();
  for (const f of files) fd.append('files', f, f.name);
  toast('正在上传 ' + files.length + ' 个文件…');
  try {
    const res = await fetch(api('/api/upload/files?tabId=' + encodeURIComponent(tab.id)), {
      method: 'POST',
      body: fd,
    });
    const text = await res.text();
    let data = null;
    try { data = text ? JSON.parse(text) : null; } catch (e2) { data = text; }
    if (!res.ok) throw new Error((data && data.error) || text || res.statusText);
    toast('上传完成：' + ((data && data.count) || files.length) + ' 个文件', 'ok');
  } catch (err) {
    toast('上传失败：' + err.message, 'err');
  }
}

// uploadPaths sends the files to the backend, which speaks ZMODEM to `rz`.
async function uploadPaths(tab, paths) {
  toast('正在通过 ZMODEM 上传 ' + paths.length + ' 个文件…');
  try {
    const r = await apiSend('POST', '/api/upload', { tabId: tab.id, paths });
    toast('上传完成：' + r.count + ' 个文件', 'ok');
  } catch (e) {
    toast('上传失败：' + e.message, 'err');
  }
}

// openUploadPicker lets the user choose files explicitly (no drag needed).
async function openUploadPicker() {
  const tab = state.activeTab;
  if (!tab) { toast('请先打开一个终端', 'err'); return; }
  // Start in the user's home directory; the picker resolves names on the server.
  let dir = '';
  try {
    const r = await apiGet('/api/fs/list');
    dir = r.dir;
  } catch (e) { /* ignore */ }
  await openFilePickerMulti(dir, async (paths) => {
    if (paths.length) await uploadPaths(tab, paths);
  });
}

function toggleSearchPanel(show) {
  $('#search-panel').classList.toggle('hidden', !show);
  if (show) {
    setTimeout(() => $('#search-input').focus(), 30);
  }
}

function doSearch(backward) {
  const t = state.activeTab;
  if (!t || !t.search) return;
  const q = $('#search-input').value;
  const counter = $('#search-count');
  if (!q) {
    try { t.search.clearDecorations(); } catch (e) {}
    if (counter) counter.textContent = '';
    return;
  }
  const opts = {
    caseSensitive: $('#search-case') ? $('#search-case').checked : false,
    regex: $('#search-regex') ? $('#search-regex').checked : false,
    incremental: false,
    // Highlight every match, with a stronger colour for the active one.
    decorations: {
      matchBackground: '#2f4a1f',
      matchBorder: '#6fa83a',
      matchOverviewRuler: '#6fa83a',
      activeMatchBackground: '#f5a524',
      activeMatchBorder: '#ffd479',
      activeMatchColorOverviewRuler: '#f5a524',
    },
  };
  const found = backward ? t.search.findPrevious(q, opts) : t.search.findNext(q, opts);
  if (counter && !found) counter.textContent = '未找到';
  return found;
}

async function quickConnect(raw) {
  let user = '', host = raw, port = 0;
  let m = host.match(/^([^@]+)@(.+)$/);
  if (m) { user = m[1]; host = m[2]; }
  m = host.match(/^([^:]+):(\d+)$/);
  if (m) { host = m[1]; port = parseInt(m[2], 10); }
  if (!port) port = 22;
  // Route through the same path as a saved session so the pane, terminal and
  // WebSocket are all created consistently.
  await openSession('', {
    name: raw, protocol: 'ssh', host, port, username: user || 'root',
    authType: 'password', password: '', terminalType: 'xterm-256color', keepAliveSec: 30,
  });
}

// ============================================================
//  Boot
// ============================================================

async function boot() {
  wireEvents();
  try {
    const meta = await apiGet('/api/meta');
    state.settings = meta.settings;
    state.shells = meta.shells || [];
    state.comPorts = []; // filled on demand
    const verLabel = 'v' + meta.version;
    const verChip = $('#status-version');
    if (verChip) {
      verChip.textContent = verLabel;
      verChip.title = 'NShell ' + meta.version + '（绿色版）';
    }
    const sideVer = $('#side-version');
    if (sideVer) sideVer.textContent = verLabel;
    document.title = 'NShell ' + meta.version;
    $('#status-left').textContent = '数据目录：' + meta.dataDir;

    renderQuickCommands();
    await reloadSessions();
    renderPanes();
    await refreshComPorts();
    await maybeOpenStartupShell();
  } catch (e) {
    toast('初始化失败：' + e.message, 'err');
  }
}

// maybeOpenStartupShell opens a local PowerShell tab on launch, so the window
// is usable immediately instead of showing an empty pane. Skipped when the
// user turned it off, or when a session was already opened by some other path.
async function maybeOpenStartupShell() {
  if (state.settings && state.settings.openShellOnStart === false) return;
  if (state.tabs.length > 0) return;
  // Prefer Windows PowerShell, then PowerShell 7, then cmd.
  const want = ['powershell', 'pwsh', 'cmd'];
  const available = (state.shells || []).map((s) => s.id);
  const pick = want.find((id) => available.includes(id));
  if (!pick) return;
  try {
    await openLocalShell(pick);
  } catch (e) {
    // A missing shell must not break startup; the pane simply stays empty.
  }
}

document.addEventListener('DOMContentLoaded', boot);
