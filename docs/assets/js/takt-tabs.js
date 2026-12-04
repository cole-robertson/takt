// Install boxes: tabs switch the command and its notes, Copy copies the
// command shown. A tab marked data-os opens first on that system.
(function () {
  var ua = navigator.userAgent;
  var os = /Windows/.test(ua) ? 'windows' : /Mac OS X/.test(ua) ? 'macos' : /Linux|X11/.test(ua) ? 'linux' : '';
  document.querySelectorAll('[data-tabs]').forEach(function (box) {
    var tabs = box.querySelectorAll('[data-tab]');
    function select(tab) {
      tabs.forEach(function (t) { t.setAttribute('aria-selected', String(t === tab)); });
      box.querySelectorAll('[data-pane]').forEach(function (p) { p.hidden = p.dataset.pane !== tab.dataset.tab; });
    }
    tabs.forEach(function (tab) { tab.addEventListener('click', function () { select(tab); }); });
    var mine = os && box.querySelector('[data-tab][data-os~="' + os + '"]');
    if (mine) select(mine);
    var copy = box.querySelector('.tk-copy');
    if (!copy) return;
    copy.addEventListener('click', function () {
      var code = box.querySelector('code[data-pane]:not([hidden])').textContent;
      if (!navigator.clipboard) return;
      navigator.clipboard.writeText(code).then(function () {
        copy.textContent = 'Copied';
        setTimeout(function () { copy.textContent = 'Copy'; }, 1500);
      });
    });
  });
})();
