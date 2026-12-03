(function () {
  'use strict';

  // Login: show or hide the password.
  var toggle = document.getElementById('toggle-password');
  var field = document.getElementById('password');
  if (toggle && field) {
    toggle.addEventListener('click', function () {
      var show = field.type === 'password';
      field.type = show ? 'text' : 'password';
      toggle.setAttribute('aria-pressed', show ? 'true' : 'false');
    });
  }

  // Dashboard: manual refresh only; there is no polling.
  var btn = document.getElementById('refresh-btn');
  if (!btn) return;
  var icon = document.getElementById('refresh-icon');
  var label = document.getElementById('refresh-label');
  var dash = document.getElementById('dash');
  var notice = document.getElementById('notice');

  function showNotice(text) {
    notice.textContent = '';
    var box = document.createElement('div');
    box.className = 'notice';
    var span = document.createElement('span');
    span.textContent = text;
    box.appendChild(span);
    notice.appendChild(box);
  }

  function setBusy(busy) {
    btn.disabled = busy;
    icon.classList.toggle('spin', busy);
    label.textContent = busy ? '刷新中…' : btn.getAttribute('data-label');
  }

  btn.addEventListener('click', function () {
    if (btn.disabled) return;
    setBusy(true);
    var hadResult = !!document.getElementById('last-checked-time');
    var failure = hadResult ? '刷新失败，正在显示上次检查结果' : '刷新失败，暂无可显示的检查结果';

    fetch('/admin/refresh', { method: 'POST', credentials: 'same-origin', cache: 'no-store' })
      .then(function (res) {
        if (res.status === 401) { window.location.reload(); return null; }
        if (!res.ok) throw new Error('refresh failed');
        return res.text();
      })
      .then(function (html) {
        if (html === null) return;
        // Keep the expanded/collapsed state of Box MCP across the swap.
        var open = {};
        dash.querySelectorAll('details').forEach(function (d, i) { open[i] = d.open; });
        dash.innerHTML = html;
        dash.querySelectorAll('details').forEach(function (d, i) { if (i in open) d.open = open[i]; });
        notice.textContent = '';
      })
      .catch(function () { showNotice(failure); })
      .then(function () { setBusy(false); });
  });
})();
