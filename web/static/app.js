// Small helpers for the panel. Every page also works without JavaScript.
(function () {
  'use strict';
  var $ = function (sel, root) { return (root || document).querySelector(sel); };
  var $$ = function (sel, root) { return Array.prototype.slice.call((root || document).querySelectorAll(sel)); };

  // Theme: light / dark, remembered in this browser.
  $$('[data-theme-toggle]').forEach(function (b) {
    b.addEventListener('click', function () {
      var root = document.documentElement;
      var dark = root.dataset.theme ? root.dataset.theme === 'dark' : matchMedia('(prefers-color-scheme: dark)').matches;
      root.dataset.theme = dark ? 'light' : 'dark';
      try { localStorage.setItem('relay-theme', root.dataset.theme); } catch (e) {}
    });
  });

  // Mobile menu.
  $$('[data-open-menu]').forEach(function (b) { b.addEventListener('click', function () { document.body.classList.add('menu-open'); }); });
  $$('[data-close-menu]').forEach(function (b) { b.addEventListener('click', function () { document.body.classList.remove('menu-open'); }); });
  document.addEventListener('keydown', function (e) { if (e.key === 'Escape') document.body.classList.remove('menu-open'); });

  // Progress bars.
  var bars = function (root) {
    $$('.bar[data-p]', root).forEach(function (b) { var s = b.firstElementChild; if (s) s.style.width = Math.min(100, +b.dataset.p || 0) + '%'; });
  };
  bars();

  // Close messages.
  $$('[data-dismiss]').forEach(function (b) { b.addEventListener('click', function () { b.parentElement.remove(); }); });

  // Dangerous buttons ask twice: the first click arms them for 4 seconds.
  $$('[data-confirm]').forEach(function (b) {
    var label = b.querySelector('span'), original = label ? label.textContent : '', timer;
    b.addEventListener('click', function (e) {
      if (b.classList.contains('armed')) return;
      e.preventDefault();
      b.classList.add('armed');
      if (label) label.textContent = b.dataset.confirm;
      timer = setTimeout(function () { b.classList.remove('armed'); if (label) label.textContent = original; }, 4000);
    });
  });

  // Row actions (on document, so rows swapped in by live updates work too):
  // icon buttons with data-ask ask first; switches with data-submit send
  // their form (data-ask-off asks before turning something off).
  document.addEventListener('click', function (e) {
    var b = e.target.closest && e.target.closest('[data-ask]');
    if (b && !window.confirm(b.dataset.ask)) e.preventDefault();
  });
  document.addEventListener('change', function (e) {
    var sw = e.target;
    if (!sw.matches || !sw.matches('[data-submit]')) return;
    if (!sw.checked && sw.dataset.askOff && !window.confirm(sw.dataset.askOff)) { sw.checked = true; return; }
    var form = document.getElementById(sw.dataset.submit);
    if (!form) return;
    sw.disabled = true;
    if (form.requestSubmit) form.requestSubmit(); else form.submit();
  });

  // Show that a form is being sent, and stop double clicks.
  document.addEventListener('submit', function (e) {
    var b = e.submitter;
    if (b && b.hasAttribute('data-busy')) {
      setTimeout(function () { b.classList.add('busy'); }, 0);
    }
  });

  // Selects that filter a list right away.
  $$('[data-autosubmit]').forEach(function (s) { s.addEventListener('change', function () { s.form.submit(); }); });

  // Copy a text straight from a button (customer rows): data-copy-text.
  document.addEventListener('click', function (e) {
    var b = e.target.closest && e.target.closest('[data-copy-text]');
    if (!b) return;
    var text = b.dataset.copyText, done = function () {
      b.classList.add('copied'); b.title = 'Copied'; setTimeout(function () { b.classList.remove('copied'); b.title = 'Copy subscription link'; }, 1500);
    };
    var fallback = function () {
      var t = document.createElement('textarea'); t.value = text; t.setAttribute('readonly', ''); t.style.position = 'fixed'; t.style.opacity = '0';
      document.body.appendChild(t); t.select(); try { document.execCommand('copy'); done(); } catch (x) {} t.remove();
    };
    if (navigator.clipboard && window.isSecureContext) navigator.clipboard.writeText(text).then(done, fallback); else fallback();
  });

  // Copy buttons.
  $$('[data-copy]').forEach(function (b) {
    b.addEventListener('click', function () {
      var input = document.getElementById(b.dataset.copy);
      if (!input) return;
      var label = b.querySelector('span'), original = label ? label.textContent : '';
      var done = function () { if (label) { label.textContent = 'Copied'; setTimeout(function () { label.textContent = original; }, 1500); } };
      if (navigator.clipboard && window.isSecureContext) {
        navigator.clipboard.writeText(input.value).then(done, function () { input.select(); document.execCommand('copy'); done(); });
      } else { input.select(); document.execCommand('copy'); done(); }
    });
  });

  // Quick-fill chips.
  $$('[data-fill]').forEach(function (b) {
    b.addEventListener('click', function () {
      var input = document.getElementById(b.dataset.fill);
      input.value = b.dataset.value;
      input.dispatchEvent(new Event('input', { bubbles: true }));
    });
  });
  // Reseller plan: "+30 days" buttons move the end date.
  $$('[data-add-days]').forEach(function (b) {
    b.addEventListener('click', function () {
      var input = document.getElementById(b.dataset.target);
      var base = input.value ? new Date(input.value) : new Date();
      if (isNaN(base) || base < new Date()) base = new Date();
      base.setDate(base.getDate() + (+b.dataset.addDays));
      var pad = function (n) { return String(n).padStart(2, '0'); };
      input.value = base.getFullYear() + '-' + pad(base.getMonth() + 1) + '-' + pad(base.getDate()) + 'T' + pad(base.getHours()) + ':' + pad(base.getMinutes());
    });
  });

  // Customer form: time as days + hours; keep / set new / add; preview of the end.
  var timeBox = $('[data-time-box]');
  if (timeBox) {
    var days = $('#days'), hours = $('#hours'), wait = $('#first-use'), preview = $('#ends-preview');
    var fields = $('[data-time-fields]', timeBox), modes = $$('[data-time-mode]', timeBox);
    var currentEnd = timeBox.dataset.currentEnd === '' ? null : +timeBox.dataset.currentEnd;
    var mode = function () { var m = modes.filter(function (r) { return r.checked; })[0]; return m ? m.value : 'new'; };
    var span = function (sec) {
      var d = Math.floor(sec / 86400), h = Math.round((sec % 86400) / 3600);
      var p = function (n, w) { return n + ' ' + w + (n === 1 ? '' : 's'); };
      return d && h ? p(d, 'day') + ' ' + p(h, 'hour') : d ? p(d, 'day') : p(h, 'hour');
    };
    var when = function (ms) {
      return new Date(ms).toLocaleString(undefined, { weekday: 'short', year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit' });
    };
    var show = function () {
      var m = mode();
      fields.hidden = m === 'keep';
      var sec = Math.max(0, parseInt(days.value, 10) || 0) * 86400 + Math.max(0, parseInt(hours.value, 10) || 0) * 3600;
      if (m === 'keep') { preview.textContent = ''; return; }
      if (sec < 3600) { preview.textContent = 'Enter at least 1 hour.'; return; }
      var now = Date.now(), text;
      if (m === 'add' && currentEnd !== null) {
        if (currentEnd < 0) text = 'Lasts ' + span(-currentEnd / 1000 + sec) + ' from the first connection';
        else if (currentEnd === 0) text = 'Never ends, so there is nothing to add to';
        else text = 'Ends ' + when(Math.max(currentEnd, now) + sec * 1000);
      } else if (wait && wait.checked) {
        text = 'Lasts ' + span(sec) + ' from the first connection';
      } else {
        text = 'Ends ' + when(now + sec * 1000);
      }
      preview.textContent = text;
    };
    $$('[data-days]', timeBox).forEach(function (b) { b.addEventListener('click', function () { days.value = b.dataset.days; hours.value = 0; show(); }); });
    $$('[data-hours]', timeBox).forEach(function (b) { b.addEventListener('click', function () { days.value = 0; hours.value = b.dataset.hours; show(); }); });
    [days, hours, wait].concat(modes).forEach(function (el) { if (el) { el.addEventListener('input', show); el.addEventListener('change', show); } });
    show();
  }
  var volume = $('#volume');
  if (volume && volume.dataset.left !== '') {
    var left = parseFloat(volume.dataset.left) || 0, current = parseFloat(volume.dataset.current) || 0;
    var fmt = function (n) { return (Math.round(n * 100) / 100).toLocaleString() + ' GB'; };
    var update = function () {
      var want = parseFloat(volume.value) || 0, cost = Math.max(0, want - current);
      var back = current > want ? current - want : 0;
      $('#cost').textContent = cost ? fmt(cost) : (back ? 'none (up to ' + fmt(back) + ' back)' : '—');
      $('#after').textContent = fmt(left - cost);
      $('#quota-warn').hidden = cost <= left;
    };
    volume.addEventListener('input', update);
    update();
  }
  var group = $('[data-inbounds]');
  if (group) {
    var boxes = $$('input[type=checkbox]', group);
    var limit = function () {
      var chosen = boxes.filter(function (b) { return b.checked; });
      var proto = chosen.length ? chosen[0].dataset.protocol : '';
      boxes.forEach(function (b) { b.disabled = !!proto && b.dataset.protocol !== proto && !b.checked; });
    };
    boxes.forEach(function (b) { b.addEventListener('change', limit); });
    limit();
  }

  // "Select all" for a group of checkboxes.
  $$('[data-check-all]').forEach(function (b) {
    b.addEventListener('click', function () {
      var boxes = $$('input[name="' + b.dataset.checkAll + '"]');
      var all = boxes.every(function (x) { return x.checked; });
      boxes.forEach(function (x) { x.checked = !all; });
    });
  });

  // Customer list: pick customers for a bulk change.
  var pickForm = $('#pick-form');
  if (pickForm) {
    var picks = $$('input[name="ids"]', pickForm), bar = $('[data-selection]'), all = $('[data-select-all]');
    var refresh = function () {
      var n = picks.filter(function (p) { return p.checked; }).length;
      bar.hidden = n === 0;
      $('[data-selected-count]').textContent = n;
      if (all) all.checked = n === picks.length && n > 0;
    };
    picks.forEach(function (p) { p.addEventListener('change', refresh); });
    if (all) all.addEventListener('change', function () { picks.forEach(function (p) { p.checked = all.checked; }); refresh(); });
    $('[data-clear-selection]').addEventListener('click', function () { picks.forEach(function (p) { p.checked = false; }); refresh(); });
    refresh();
  }

  // Bulk page: show the explanation for the chosen action; inbounds only when needed.
  var actions = $$('[data-action]');
  if (actions.length) {
    var show = function () {
      var a = (actions.filter(function (r) { return r.checked; })[0] || {}).value;
      $$('[data-explain]').forEach(function (p) { p.hidden = p.dataset.explain !== a; });
      var need = $('[data-needs-inbounds]');
      if (need) need.hidden = a === 'enable' || a === 'disable' || a === 'time' || a === 'data';
      var needTime = $('[data-needs-time]');
      if (needTime) needTime.hidden = a !== 'time';
      var needData = $('[data-needs-data]');
      if (needData) needData.hidden = a !== 'data';
    };
    actions.forEach(function (r) { r.addEventListener('change', show); });
    show();
  }

  // Bulk page: find, tick and count customers.
  var bulk = $('[data-bulk]');
  if (bulk) {
    var rows = $$('.pick-row', bulk), count = $('[data-bulk-count]'), find = $('[data-bulk-search]');
    var tally = function () { count.textContent = rows.filter(function (r) { return r.firstElementChild.checked; }).length; };
    var shown = function () { return rows.filter(function (r) { return !r.hidden; }); };
    if (find) find.addEventListener('input', function () {
      var q = find.value.trim().toLowerCase();
      rows.forEach(function (r) { r.hidden = q !== '' && r.dataset.find.toLowerCase().indexOf(q) < 0; });
    });
    var all = $('[data-bulk-all]'), none = $('[data-bulk-none]');
    if (all) all.addEventListener('click', function () { shown().forEach(function (r) { r.firstElementChild.checked = true; }); tally(); });
    if (none) none.addEventListener('click', function () { rows.forEach(function (r) { r.firstElementChild.checked = false; }); tally(); });
    rows.forEach(function (r) { r.firstElementChild.addEventListener('change', tally); });
    // Enter in the search box finds; it must not send the form.
    if (find) find.addEventListener('keydown', function (e) { if (e.key === 'Enter') e.preventDefault(); });
  }

  // Live pages: every 10 seconds, while the tab is visible, fetch this page
  // again and swap in the parts marked data-live (usage, online, status).
  // Nothing else on the page changes, so ticked boxes, typing and scroll stay.
  // Relay answers from memory; it never asks 3X-UI because a page is open.
  if (document.body.hasAttribute('data-live-page') && window.fetch && window.DOMParser) {
    var busy = false, stopped = false;
    var tick = function () {
      if (busy || stopped || document.hidden) return;
      busy = true;
      fetch(location.href, { headers: { 'X-Relay-Live': '1' }, credentials: 'same-origin', cache: 'no-store' })
        .then(function (r) {
          if (!r.ok || r.redirected) { stopped = true; return null; } // signed out or an error: stop, the next click shows why
          return r.text();
        })
        .then(function (html) {
          if (!html) return;
          var doc = new DOMParser().parseFromString(html, 'text/html');
          $$('[data-live]').forEach(function (el) {
            var fresh = doc.querySelector('[data-live="' + el.dataset.live + '"]');
            if (fresh && fresh.innerHTML !== el.innerHTML) {
              el.innerHTML = fresh.innerHTML;
              bars(el);
            }
          });
        })
        .catch(function () {})
        .then(function () { busy = false; });
    };
    setInterval(tick, 10000);
    document.addEventListener('visibilitychange', function () { if (!document.hidden) tick(); });
  }

  // Pages that follow a running job reload themselves.
  var reload = $('[data-reload]');
  if (reload) setTimeout(function () { location.reload(); }, (+reload.dataset.reload || 2) * 1000);
})();
