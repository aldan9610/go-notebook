/* go-notebook front-end.
   The server renders the notebook and HTMX swaps the fragments that
   change (output, gutters, panels). This file adds what only a browser can
   do: the code editors, live output scrolling, Markdown cells, keyboard
   shortcuts, the file dialogs and the terminal drawer. */
(function () {
  'use strict';

  const nb = (window.nb = {});
  const editors = new Map(); // cell id -> CodeMirror
  const saveTimers = new Map(); // cell id -> timeout of the pending auto-save
  const terms = new Map(); // terminal id -> {term, fit, ws, host}
  let termSeq = 0;
  // server-side cap on concurrent shells (see maxTerminals in the backend)
  const maxTermTabs = 12;
  let selectedId = null;

  const $ = (sel, root) => (root || document).querySelector(sel);
  const $$ = (sel, root) => Array.from((root || document).querySelectorAll(sel));

  function notebookID() {
    const cells = $('#cells');
    return cells ? cells.dataset.nb : '';
  }

  function sectionOf(id) {
    return document.getElementById('cell-' + id);
  }

  function cellIdOf(el) {
    const sec = el.closest('[data-cell]');
    return sec ? sec.dataset.cell : null;
  }

  // ------------------------------------------------------------------
  // Editors
  // ------------------------------------------------------------------
  function initEditors(root) {
    if (!root.querySelectorAll) return;
    $$('textarea.cell-source', root).forEach((ta) => {
      if (ta.dataset.init) return;
      const id = cellIdOf(ta);
      if (!id) return;
      ta.dataset.init = '1';
      const isText = ta.dataset.mode === 'markdown';
      const cm = CodeMirror.fromTextArea(ta, {
        mode: ta.dataset.mode || 'shell',
        lineNumbers: !isText,
        indentUnit: 4,
        tabSize: 4,
        lineWrapping: true,
        extraKeys: {
          'Ctrl-Enter': () => (isText ? commitText(id) : runCell(id, 'here')),
          'Shift-Enter': () => (isText ? commitText(id, true) : runCell(id, 'next')),
          'Alt-Enter': () => runCell(id, 'insert'),
          'Esc': () => cm.getInputField().blur(),
        },
      });
      cm.on('change', () => scheduleSave(id));
      cm.on('focus', () => select(id));
      editors.set(id, cm);
    });
  }

  function editorOf(id) {
    return editors.get(id);
  }

  function source(id) {
    const cm = editorOf(id);
    if (cm) return cm.getValue();
    const ta = $('#editor-' + id + ' textarea');
    return ta ? ta.value : '';
  }

  function setMode(id, mode) {
    const cm = editorOf(id);
    if (cm) cm.setOption('mode', mode);
  }

  function scheduleSave(id) {
    clearTimeout(saveTimers.get(id));
    saveTimers.set(
      id,
      setTimeout(() => {
        saveTimers.delete(id);
        saveSource(id);
      }, 600),
    );
  }

  async function saveSource(id) {
    const sec = sectionOf(id);
    if (!sec) return;
    try {
      await fetch('/ui/notebooks/' + notebookID() + '/cells/' + id, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
        body: new URLSearchParams({ source: source(id) }),
      });
    } catch (err) {
      toast('No se pudo guardar la celda', true);
    }
  }

  function flushSaves() {
    const ids = Array.from(saveTimers.keys());
    return Promise.all(ids.map((id) => (clearTimeout(saveTimers.get(id)), saveTimers.delete(id), saveSource(id))));
  }

  function select(id) {
    if (selectedId === id) return;
    $$('.cell.selected').forEach((s) => s.classList.remove('selected'));
    selectedId = id;
    const sec = sectionOf(id);
    if (sec) sec.classList.add('selected');
  }

  function focusCell(id) {
    const cm = editorOf(id);
    const sec = sectionOf(id);
    if (sec && sec.dataset.kind === 'text' && !source(id)) toggleEdit(id, true);
    if (cm) {
      cm.refresh();
      cm.focus();
      const last = cm.lastLine();
      cm.setCursor(last, cm.getLine(last).length);
    }
  }

  function neighbour(id, dir) {
    const ids = $$('[data-cell]').map((s) => s.dataset.cell);
    const i = ids.indexOf(id);
    return i < 0 ? null : ids[i + dir] || null;
  }

  // ------------------------------------------------------------------
  // Running cells
  // ------------------------------------------------------------------
  function runButton(id) {
    const g = $('#gutter-' + id);
    return g ? $('.run-btn:not(.stop)', g) : null;
  }

  // what: 'here' | 'next' | 'insert'
  function runCell(id, what) {
    const sec = sectionOf(id);
    if (!sec) return;
    if (sec.dataset.kind === 'text') {
      commitText(id, what === 'next');
      return;
    }
    const btn = runButton(id);
    if (btn) htmx.trigger(btn, 'click');
    if (what === 'insert') {
      insertCell('code', { after: id });
    } else if (what === 'next') {
      const next = neighbour(id, 1);
      if (next) focusCell(next);
      else insertCell('code', { after: id });
    } else {
      focusCell(id);
    }
  }

  function runSelected() {
    if (selectedId) runCell(selectedId, 'here');
  }

  function insertCell(kind, opts) {
    // Only send a language when the caller explicitly chose one: the
    // server inherits the language of the neighbour cell otherwise
    // (Object.assign below used to pin 'bash' and defeat it).
    const values = Object.assign({ kind: kind }, opts || {});
    htmx.ajax('POST', '/ui/notebooks/' + notebookID() + '/cells', {
      swap: 'none',
      values: values,
    });
  }

  function deleteCell(id) {
    if (!id) return;
    const btn = $('.cell-menu .danger', sectionOf(id));
    if (btn) btn.click();
  }

  // Moves the existing cell nodes into the order the server reports after a
  // move; moving a node keeps its CodeMirror instance and history.
  function applyCellOrder(marker) {
    const cells = $('#cells');
    if (!cells || marker.dataset.nb !== cells.dataset.nb) return;
    const order = (marker.dataset.order || '').split(',').filter(Boolean);
    order.forEach((id) => {
      const sec = document.getElementById('cell-' + id);
      if (sec) cells.appendChild(sec);
    });
    const end = $('#cells-end');
    if (end) cells.appendChild(end);
  }

  // values sent with run / language / tmux requests of a cell
  nb.cellValues = function (id) {
    return { source: source(id) };
  };
  nb.metaValues = function (id) {
    const sec = sectionOf(id);
    const sel = $('.lang-select', sec);
    const tmux = $('.tmux-toggle input', sec);
    return {
      source: source(id),
      language: sel ? sel.value : 'bash',
      useTmux: tmux ? tmux.checked : false,
    };
  };
  nb.source = source;

  function autoScroll(root) {
    if (!root.querySelectorAll) return;
    $$('.cell-output.live', root).forEach((out) => {
      const pre = $('.output-text', out);
      if (pre) pre.scrollTop = pre.scrollHeight;
    });
  }

  // ------------------------------------------------------------------
  // Markdown cells
  // ------------------------------------------------------------------
  function renderMarkdown(root) {
    if (!root.querySelectorAll || typeof marked === 'undefined') return;
    $$('.md-view', root).forEach((view) => {
      const id = cellIdOf(view);
      if (!id) return;
      const src = source(id);
      if (!src.trim()) {
        view.innerHTML = '';
        return;
      }
      try {
        view.innerHTML = DOMPurify.sanitize(marked.parse(src), {
          USE_PROFILES: { html: true },
          FORBID_TAGS: ['style', 'form', 'input', 'button', 'iframe'],
        });
      } catch (err) {
        view.textContent = src;
      }
      $$('a', view).forEach((a) => {
        a.target = '_blank';
        a.rel = 'noopener';
      });
    });
  }

  function toggleEdit(id, on) {
    const sec = sectionOf(id);
    if (!sec) return;
    const editing = on === undefined ? !sec.classList.contains('editing') : on;
    sec.classList.toggle('editing', editing);
    const cm = editorOf(id);
    if (editing && cm) {
      requestAnimationFrame(() => {
        cm.refresh();
        cm.focus();
      });
    }
  }

  function commitText(id, advance) {
    const sec = sectionOf(id);
    if (!sec) return;
    sec.classList.remove('editing');
    renderMarkdown(sec);
    saveSource(id);
    if (advance) {
      const next = neighbour(id, 1);
      if (next) focusCell(next);
      else insertCell('code', { after: id });
    }
  }

  // ------------------------------------------------------------------
  // Keyboard shortcuts
  // ------------------------------------------------------------------
  function inTerminal() {
    return document.activeElement && document.activeElement.classList.contains('xterm-helper-textarea');
  }

  // Ctrl+M is a chord: the first press arms it, the next key (A, B or D)
  // completes it, the way Jupyter does.
  let mArmedUntil = 0;

  // Shortcuts read the UI store through this helper. Unlike Alpine, the
  // store exists as soon as this script finishes evaluating, so no key can
  // slip through while the store initializes.
  function uiStore() {
    return ui;
  }

  document.addEventListener(
    'keydown',
    (ev) => {
      // Ctrl+` toggles the terminal drawer even while it has focus: the
      // drawer itself advertises that shortcut, and the early return here
      // used to make it dead exactly when typing in the terminal.
      const mod = ev.ctrlKey || ev.metaKey;
      const key = (ev.key || '').toLowerCase();
      if (mod && key === '`' && !inTerminal()) {
        ev.preventDefault();
        const ui = uiStore();
        if (ui) ui.term.toggle();
        return;
      }
      if (inTerminal()) return;
      const tag = (ev.target.tagName || '').toLowerCase();
      const typing = tag === 'input' || tag === 'textarea' || tag === 'select';

      if (typing && ev.target.id === 'nb-name' && ev.key === 'Enter') {
        // the rename input saves on blur; Enter blurs it (the old htmx
        // keyup filter compiled with eval, which the CSP forbids)
        ev.preventDefault();
        ev.target.blur();
        return;
      }

      if (mod && key === 'm') {
        ev.preventDefault();
        mArmedUntil = Date.now() + 1500;
        return;
      }
      if (mArmedUntil && Date.now() < mArmedUntil && !mod) {
        mArmedUntil = 0;
        if (key === 'a') {
          ev.preventDefault();
          insertCell('code', { after: selectedId });
        } else if (key === 'b') {
          ev.preventDefault();
          insertCell('code', { before: selectedId });
        } else if (key === 'd') {
          ev.preventDefault();
          deleteCell(selectedId);
        }
        return;
      }
      if (mod && ev.key === 'Enter' && selectedId && !typing) {
        ev.preventDefault();
        runCell(selectedId, ev.shiftKey ? 'next' : ev.altKey ? 'insert' : 'here');
        return;
      }
      if (mod && key === 's') {
        ev.preventDefault();
        flushSaves().then(() => toast('Cuaderno guardado'));
        return;
      }
      if (ev.key === 'Escape') {
        const st = uiStore();
        if (st && (st.modal || st.newNotebook)) {
          st.modal = false;
          st.newNotebook = false;
          renderUI();
        }
      }
    },
    true,
  );

  // Pending edits are flushed when the page is hidden or closed: the last
  // <600ms of typing never survives a reload otherwise.
  window.addEventListener('beforeunload', () => {
    flushSaves();
  });
  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState === 'hidden') flushSaves();
  });

  // ------------------------------------------------------------------
  // HTMX hooks
  // ------------------------------------------------------------------
  // Wires the behaviour of everything htmx put into the page. It runs for
  // the main swap and for every out-of-band element (the activity poll
  // replaces gutters and tools without a main swap), and again on load.
  function enhance(target) {
    if (!target || !target.querySelectorAll) return;
    initEditors(target);
    renderMarkdown(target);
    autoScroll(target);
    $$('[data-new="1"]', target.ownerDocument).forEach((sec) => {
      delete sec.dataset.new;
      requestAnimationFrame(() => focusCell(sec.dataset.cell));
    });
    if (target.id === 'modal-box') {
      ui.modal = true;
      renderUI();
    }
    if (target.id === 'cell-order') applyCellOrder(target);
    $$('[data-close-modal]', target).forEach((btn) => {
      if (btn.dataset.bound) return;
      btn.dataset.bound = '1';
      if (btn.tagName === 'FORM' || btn.tagName === 'INPUT') {
        btn.addEventListener('htmx:afterRequest', (e) => {
          if (e.detail.successful) {
            ui.modal = false;
            renderUI();
          }
        });
      } else {
        btn.addEventListener('click', () => {
          ui.modal = false;
          renderUI();
        });
      }
    });
    $$('[data-toggle-editor]', target).forEach((btn) => {
      if (btn.dataset.bound) return;
      btn.dataset.bound = '1';
      btn.addEventListener('click', () => {
        const form = $('.file-editor', btn.closest('.modal-box'));
        if (!form) return;
        form.classList.toggle('hidden');
        const area = $('textarea', form);
        if (!form.classList.contains('hidden') && area) area.focus();
      });
    });
    $$('.lang-select', target).forEach((sel) => {
      if (sel.dataset.bound) return;
      sel.dataset.bound = '1';
      sel.addEventListener('change', () => {
        const id = cellIdOf(sel);
        setMode(id, sel.value === 'python' ? 'python' : sel.value === 'bun' ? 'javascript' : 'shell');
      });
    });
    $$('[data-edit]', target).forEach((btn) => {
      if (btn.dataset.bound) return;
      btn.dataset.bound = '1';
      // the pencil enters edit mode; while editing it accepts the text
      btn.addEventListener('click', () => {
        const id = btn.dataset.edit;
        const sec = sectionOf(id);
        if (sec && sec.classList.contains('editing')) commitText(id);
        else toggleEdit(id, true);
      });
    });
    // double click on the rendered text edits it, as in Colab/Jupyter
    $$('.md-view', target).forEach((view) => {
      if (view.dataset.bound) return;
      view.dataset.bound = '1';
      view.addEventListener('dblclick', () => {
        const sec = view.closest('[data-cell]');
        if (sec) toggleEdit(sec.dataset.cell, true);
      });
    });
  }
  document.body.addEventListener('htmx:afterSwap', (ev) => enhance(ev.target));
  document.body.addEventListener('htmx:oobAfterSwap', (ev) => enhance(ev.target));

  // htmx removed cell nodes (delete cell): their CodeMirror instances
  // held detached DOM, listeners and history forever in the editors map.
  function cleanupCellEditors() {
    Array.from(editors.keys()).forEach((id) => {
      if (!sectionOf(id)) {
        const cm = editors.get(id);
        if (cm) cm.toTextArea(); // restores the textarea and frees CM
        editors.delete(id);
        clearTimeout(saveTimers.get(id));
        saveTimers.delete(id);
        if (selectedId === id) selectedId = null;
      }
    });
  }
  document.body.addEventListener('htmx:oobAfterSwap', cleanupCellEditors);
  document.body.addEventListener('htmx:afterSwap', (ev) => {
    // a swap that deleted cells (hx-delete on a cell section) settles here
    setTimeout(cleanupCellEditors, 0);
  });

  document.body.addEventListener('htmx:responseError', (ev) => {
    const xhr = ev.detail.xhr;
    toast((xhr.responseText || 'Error ' + xhr.status).trim().slice(0, 200), true);
  });
  document.body.addEventListener('htmx:sendError', () => toast('No se pudo contactar con el servidor', true));
  document.body.addEventListener('nbToast', (ev) => {
    const d = ev.detail;
    // htmx wraps the HX-Trigger value in detail.value
    toast(typeof d === 'string' ? d : String((d && d.value) || ''));
  });
  // a dialog form answered successfully (save, create, rename, upload):
  // the panel was refreshed out of band, so close the dialog
  document.body.addEventListener('htmx:afterRequest', (ev) => {
    const elt = ev.detail.elt;
    if (!ev.detail.successful || !elt || !elt.closest) return;
    if (elt.matches('#modal-box form') && ev.detail.xhr && ev.detail.xhr.status === 200) {
      closeModal();
    }
  });

  // ------------------------------------------------------------------
  // Toasts
  // ------------------------------------------------------------------
  function toast(msg, isError) {
    if (!msg) return;
    const box = $('#toasts');
    if (!box) return;
    const el = document.createElement('div');
    el.className = 'toast-item' + (isError ? ' error' : '');
    el.textContent = msg;
    box.appendChild(el);
    setTimeout(() => {
      el.style.opacity = '0';
      el.style.transition = 'opacity .3s';
      setTimeout(() => el.remove(), 300);
    }, isError ? 6000 : 3500);
  }
  nb.toast = toast;

  // ------------------------------------------------------------------
  // File explorer dialog helpers
  // ------------------------------------------------------------------
  function closeModal() {
    ui.modal = false;
    renderUI();
  }

  // ------------------------------------------------------------------
  // Terminal drawer
  // ------------------------------------------------------------------
  const termTheme = {
    background: '#0b0f19',
    foreground: '#e5e7eb',
    cursor: '#fbbf24',
    selectionBackground: '#334155',
  };

  function wsURL(params) {
    const proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
    return proto + '//' + location.host + '/api/terminal/ws' + (params ? '?' + params : '');
  }

  function createTerminal(attach) {
    const hosts = $('#term-hosts');
    if (!hosts) return;
    const st = ui.term;
    const id = attach || 'term-' + ++termSeq;
    let ws;
    try {
      // Connect first: a failed upgrade must not leave an orphan host div
      // (and its xterm) in the drawer.
      ws = new WebSocket(wsURL(attach ? 'id=' + encodeURIComponent(attach) : 'cols=80&rows=24'));
    } catch (err) {
      toast('No se pudo abrir la terminal: ' + err.message, true);
      return;
    }
    ws.binaryType = 'arraybuffer';
    const host = document.createElement('div');
    host.className = 'term-host';
    host.id = 'term-host-' + id;
    hosts.appendChild(host);
    const term = new Terminal({
      cursorBlink: true,
      fontFamily: 'JetBrains Mono, Menlo, DejaVu Sans Mono, monospace',
      fontSize: 13,
      scrollback: 10000,
      theme: termTheme,
    });
    const fit = new FitAddon.FitAddon();
    term.loadAddon(fit);
    term.open(host);
    const send = (obj) => {
      if (ws.readyState === 1) ws.send(JSON.stringify(obj));
    };
    term.onData((data) => {
      if (ws.readyState === 1) ws.send(new TextEncoder().encode(data));
    });
    term.onResize((size) => send({ type: 'resize', cols: size.cols, rows: size.rows }));
    ws.onmessage = (ev) => {
      if (typeof ev.data === 'string') {
        let msg;
        try {
          msg = JSON.parse(ev.data);
        } catch (err) {
          return;
        }
        if (msg.type === 'ready') {
          const t = terms.get(id);
          if (t) t.title = msg.id;
          const tab = st.tabs.find((t) => t.id === id);
          if (tab) tab.title = msg.id;
          renderTermTabs();
        } else if (msg.type === 'exit') {
          term.writeln('\r\n\x1b[90m[sesión terminada]\x1b[0m');
        } else if (msg.type === 'error') {
          term.writeln('\x1b[31m' + msg.message + '\x1b[0m');
        }
        return;
      }
      term.write(new Uint8Array(ev.data));
    };
    ws.onerror = () => {
      // the drawer stays usable: the tab is marked dead instead of
      // silently discarding keystrokes on a broken connection
      term.writeln('\r\n\x1b[31m[error de conexión]\x1b[0m');
    };
    ws.onclose = () => {
      const t = terms.get(id);
      if (t && !t.closing) term.writeln('\r\n\x1b[90m[conexión cerrada]\x1b[0m');
    };
    terms.set(id, { term, fit, ws, host, title: '', closing: false });
    // only the active host is displayed; xterm cannot focus a hidden host
    terms.forEach((t, tid) => t.host.classList.toggle('active', tid === id));
    st.tabs.push({ id, title: 'shell' });
    st.active = id;
    st.open = true;
    renderUI();
    // the drawer only becomes visible through renderUI, and a hidden
    // textarea cannot take the focus: fit and focus once it is shown
    const focusTerm = () => {
      try {
        fit.fit();
      } catch (err) {
        /* host not laid out yet */
      }
      term.focus();
    };
    requestAnimationFrame(() => requestAnimationFrame(focusTerm));
    setTimeout(focusTerm, 120);
  }

  function activateTerminal(id) {
    const st = ui.term;
    st.active = id;
    terms.forEach((t, tid) => t.host.classList.toggle('active', tid === id));
    renderTermTabs();
    const t = terms.get(id);
    if (!t) return;
    requestAnimationFrame(() => {
      try {
        t.fit.fit();
      } catch (err) {
        /* ignore */
      }
      t.term.focus();
    });
  }

  function closeTerminal(id) {
    const st = ui.term;
    const t = terms.get(id);
    if (!t) return;
    t.closing = true;
    if (t.ws.readyState === 1) t.ws.send(JSON.stringify({ type: 'close' }));
    t.ws.close();
    t.term.dispose();
    t.host.remove();
    terms.delete(id);
    st.tabs = st.tabs.filter((tab) => tab.id !== id);
    if (st.active === id) {
      st.active = st.tabs.length ? st.tabs[st.tabs.length - 1].id : null;
      if (st.active) activateTerminal(st.active);
    }
    if (!st.tabs.length) st.open = false;
    renderUI();
  }

  function refreshTerminals() {
    terms.forEach((t) => {
      try {
        t.fit.fit();
      } catch (err) {
        /* ignore */
      }
    });
  }

  // ------------------------------------------------------------------
  // UI store
  // ------------------------------------------------------------------
  // Vanilla replacement for Alpine: the app ships with CSP script-src
  // 'self', which forbids the eval Alpine needs to compile its directive
  // expressions, so its handlers silently did nothing. The store is a
  // plain object; renderUI mirrors the state into the DOM and bindUI
  // wires every [data-ui] hook through a delegated listener (it survives
  // HTMX swaps of the toolbar, menus and panels).
  const ui = (window.nb.ui = {
    sidebar: window.innerWidth >= 1024,
    panel: 'files',
    modal: false,
    newNotebook: false,
    term: {
      open: false,
      tabs: [],
      active: null,
      create() {
        createTerminal();
        renderUI();
      },
      activate(id) {
        activateTerminal(id);
        renderUI();
      },
      close(id) {
        closeTerminal(id);
        renderUI();
      },
      hide() {
        this.open = false;
        renderUI();
      },
      toggle() {
        if (this.open) this.hide();
        else if (this.tabs.length) {
          this.open = true;
          if (this.active) activateTerminal(this.active);
        } else createTerminal();
        renderUI();
      },
    },
  });

  // display:'' restores whatever the stylesheet says, display:'none' is
  // what x-show used to inline on the same elements.
  function show(el, on) {
    if (el) el.style.display = on ? '' : 'none';
  }

  function renderUI() {
    const sidebar = $('#sidebar');
    if (sidebar) {
      show(sidebar, ui.sidebar);
      sidebar.classList.toggle('open', ui.sidebar);
    }
    show($('#sidebar-backdrop'), ui.sidebar);
    $$('#sidebar-tabs [data-ui]').forEach((b) => {
      const id = b.dataset.ui;
      b.classList.toggle('active', id === 'panel-' + ui.panel || id === 'panel-' + ui.panel + '-tab');
    });
    show($('#panel-files'), ui.panel === 'files');
    show($('#panel-zrok'), ui.panel === 'zrok');
    const shareBtn = $('#share-btn');
    if (shareBtn) shareBtn.classList.toggle('btn-active', ui.panel === 'zrok');
    const shareModal = $('#modal-share');
    if (shareModal) {
      show(shareModal, ui.modal);
      shareModal.classList.toggle('open', ui.modal);
    }
    const newModal = $('#modal-new');
    if (newModal) {
      show(newModal, ui.newNotebook);
      newModal.classList.toggle('open', ui.newNotebook);
    }
    show($('.term-drawer'), ui.term.open);
    renderTermTabs();
  }

  // The dynamic terminal tabs are rebuilt on every render: a handful of
  // buttons per session, cheaper and simpler than diffing.
  function renderTermTabs() {
    const bar = $('.term-tabs');
    if (!bar) return;
    $$('.term-tab[data-tab-id]', bar).forEach((b) => b.remove());
    const ref = bar.querySelector('.term-tab.new');
    ui.term.tabs.forEach((t) => {
      const b = document.createElement('button');
      b.type = 'button';
      b.className = 'term-tab';
      b.dataset.tabId = t.id;
      if (t.id === ui.term.active) b.classList.add('active');
      const label = document.createElement('span');
      label.textContent = t.title || 'shell';
      const x = document.createElement('span');
      x.className = 'term-x';
      x.textContent = '✕';
      x.title = 'Cerrar terminal';
      x.addEventListener('click', (ev) => {
        ev.stopPropagation();
        ui.term.close(t.id);
      });
      b.append(label, x);
      b.addEventListener('click', () => ui.term.activate(t.id));
      bar.insertBefore(b, ref);
    });
  }

  const uiActions = {
    'sidebar-toggle': () => {
      ui.sidebar = !ui.sidebar;
      renderUI();
    },
    'sidebar-close': () => {
      ui.sidebar = false;
      renderUI();
    },
    'panel-files': () => {
      ui.panel = 'files';
      renderUI();
    },
    'panel-zrok-tab': () => {
      ui.panel = 'zrok';
      renderUI();
    },
    // the header Compartir button also opens the sidebar (it may be hidden
    // on narrow screens where the sidebar starts closed)
    'panel-zrok': () => {
      ui.panel = 'zrok';
      ui.sidebar = true;
      renderUI();
    },
    'term-toggle': () => ui.term.toggle(),
    'term-create': () => ui.term.create(),
    'term-hide': () => ui.term.hide(),
    'new-notebook': () => {
      ui.newNotebook = true;
      renderUI();
      const input = $('#nb-new-name');
      if (input) input.focus();
    },
    'new-notebook-close': () => {
      ui.newNotebook = false;
      renderUI();
    },
    'modal-close': () => {
      ui.modal = false;
      renderUI();
    },
  };

  function bindUI() {
    document.addEventListener('click', (ev) => {
      const el = ev.target.closest('[data-ui]');
      if (el) {
        const action = uiActions[el.dataset.ui];
        if (action) {
          ev.preventDefault();
          action();
        }
        return;
      }
      // buttons inside <details> menus close the menu after their htmx
      // request is queued (the toolbar ▾ dropdown)
      const closer = ev.target.closest('[data-details-close]');
      if (closer) {
        const det = closer.closest('details');
        if (det) det.open = false;
      }
    });
    renderUI();
  }

  // ------------------------------------------------------------------
  // Theme and startup
  // ------------------------------------------------------------------
  function initTheme() {
    const toggle = $('#theme-toggle');
    if (!toggle) return;
    toggle.checked = document.documentElement.getAttribute('data-theme') === 'dark';
    toggle.addEventListener('change', () => {
      const theme = toggle.checked ? 'dark' : 'light';
      document.documentElement.setAttribute('data-theme', theme);
      try {
        localStorage.setItem('nb-theme', theme);
      } catch (err) {
        /* storage disabled */
      }
    });
  }

  // the sticky sidebar starts right below the header, whose height changes
  // when its groups wrap on narrow screens
  function syncTopbarHeight() {
    const bar = document.querySelector('.topbar');
    if (bar) document.documentElement.style.setProperty('--topbar-h', `${bar.offsetHeight}px`);
  }

  let resizeTimer = null;
  window.addEventListener('resize', () => {
    syncTopbarHeight();
    clearTimeout(resizeTimer);
    resizeTimer = setTimeout(refreshTerminals, 150);
  });

  document.addEventListener('DOMContentLoaded', () => {
    syncTopbarHeight();
    initTheme();
    bindUI();
    enhance(document);
    // Terminal sessions outlive the websocket that opened them: reattach
    // to whatever the server still holds so a reload does not orphan
    // shells the user left running.
    fetch('/api/terminal')
      .then((r) => (r.ok ? r.json() : []))
      .then((ids) => {
        if (Array.isArray(ids) && ids.length) {
          ids.slice(0, maxTermTabs).forEach((id) => createTerminal(id));
        }
      })
      .catch(() => {});
  });

  // click on a cell selects it (the gutter/menu buttons keep their own actions)
  document.addEventListener('click', (ev) => {
    const sec = ev.target.closest('[data-cell]');
    if (sec) select(sec.dataset.cell);
  });

  nb.run = runCell;
  nb.insert = insertCell;
  nb.focus = focusCell;
  // debug/test handle: visible lines of a terminal session
  nb.terminalText = function (id) {
    const t = terms.get(id);
    if (!t) return '';
    const buf = t.term.buffer.active;
    const lines = [];
    for (let i = 0; i < buf.length; i++) {
      const line = buf.getLine(i);
      if (line) lines.push(line.translateToString().trimEnd());
    }
    return lines.join('\n');
  };
})();
