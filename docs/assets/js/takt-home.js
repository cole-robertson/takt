// Takt home page: install tabs, and the scenes that replay what Takt prints.
// A scene plays once, when it comes into view; seen again, it shows its last
// frame. Without JavaScript, or with reduced motion, every scene shows its
// last frame.
(function () {
  var root = document.querySelector('.tk');
  if (!root) return;

  // Install tabs and copy.
  var install = root.querySelector('[data-tabs]');
  if (install) {
    install.querySelectorAll('[data-tab]').forEach(function (tab) {
      tab.addEventListener('click', function () {
        install.querySelectorAll('[data-tab]').forEach(function (t) { t.setAttribute('aria-selected', String(t === tab)); });
        install.querySelectorAll('[data-pane]').forEach(function (p) { p.hidden = p.dataset.pane !== tab.dataset.tab; });
      });
    });
    var copy = install.querySelector('.tk-copy');
    copy.addEventListener('click', function () {
      var code = install.querySelector('[data-pane]:not([hidden])').textContent;
      if (!navigator.clipboard) return;
      navigator.clipboard.writeText(code).then(function () {
        copy.textContent = 'Copied';
        setTimeout(function () { copy.textContent = 'Copy'; }, 1500);
      });
    });
  }

  if (window.matchMedia('(prefers-reduced-motion: reduce)').matches) return;
  root.classList.add('js');

  var wide = window.matchMedia('(min-width: 1080px)');
  var panel = root.querySelector('.tk-panel');
  var sections = Array.prototype.slice.call(root.querySelectorAll('section[data-scene]'));
  var scenes = sections.map(function (s) { return s.querySelector('.tk-scene'); });

  // Each scene: its [data-d] elements in document order, each shown data-d ms
  // after the one before. A .cmd line types its command first.
  scenes.forEach(function (fig) {
    fig.querySelectorAll('.cmd .t').forEach(function (t) { t.dataset.text = t.textContent; });
  });

  function reset(fig) {
    fig.querySelectorAll('[data-d]').forEach(function (el) { el.classList.remove('on', 'typing'); });
    fig.querySelectorAll('.cmd .t').forEach(function (t) { t.textContent = ''; });
  }

  // Steps play in document order, or by data-seq when a scene gives one, so
  // a command and the job it puts on the dashboard can play one after the other.
  function ordered(fig) {
    var steps = Array.prototype.slice.call(fig.querySelectorAll('[data-d]'));
    if (!fig.querySelector('[data-seq]')) return steps;
    return steps.map(function (el, i) { return { el: el, i: i, seq: +(el.dataset.seq || 0) }; })
      .sort(function (a, b) { return a.seq - b.seq || a.i - b.i; })
      .map(function (s) { return s.el; });
  }

  // The dashboard summary counts the jobs and queue lines on screen.
  function count(fig) {
    var shown = function (sel) {
      return Array.prototype.filter.call(fig.querySelectorAll(sel), function (el) { return el.getClientRects().length > 0; }).length;
    };
    // An "until" element goes once a "flip" of its group (data-u = data-f) has played.
    var flipped = {};
    fig.querySelectorAll('.flip.on').forEach(function (el) { flipped[el.dataset.f || 'a'] = true; });
    fig.querySelectorAll('.until').forEach(function (el) { el.classList.toggle('gone', !!flipped[el.dataset.u || 'a']); });
    fig.querySelectorAll('[data-running]').forEach(function (el) { el.textContent = shown('.job'); });
    fig.querySelectorAll('[data-queued]').forEach(function (el) { el.textContent = shown('.tk-q'); });
  }

  // The last frame at once: every step shown, every command typed.
  function finish(fig) {
    run++;
    reset(fig);
    ordered(fig).forEach(function (el) {
      el.classList.add('on');
      var t = el.classList.contains('cmd') && el.querySelector('.t');
      if (t) t.textContent = t.dataset.text;
    });
    count(fig);
    fig.querySelectorAll('.tk-term').forEach(function (term) { term.scrollTop = term.scrollHeight; });
  }

  var run = 0;
  var played = [];
  function play(fig) {
    if (played.indexOf(fig) >= 0) return finish(fig);
    played.push(fig);
    var token = ++run;
    reset(fig);
    var steps = ordered(fig);
    count(fig);
    var i = 0;
    function next() {
      if (token !== run) return;
      if (i >= steps.length) return;
      var el = steps[i++];
      setTimeout(function () {
        if (token !== run) return;
        var t = el.classList.contains('cmd') && el.querySelector('.t');
        el.classList.add('on');
        count(fig);
        fig.querySelectorAll('.tk-term').forEach(function (term) { term.scrollTop = term.scrollHeight; });
        if (!t) return next();
        var text = t.dataset.text, n = 0;
        el.classList.add('typing');
        (function type() {
          if (token !== run) return;
          t.textContent = text.slice(0, ++n);
          if (n < text.length) setTimeout(type, 14 + Math.random() * 26);
          else setTimeout(function () { el.classList.remove('typing'); next(); }, 250);
        })();
      }, +el.dataset.d);
    }
    next();
  }

  // Wrap each scene's content in a header like the dashboard's, a body and its caption.
  var marks = Array.prototype.map.call(root.querySelectorAll('.tk-hero .tk-mark'), function (img) {
    return '<img class="' + img.className.replace('tk-mark', '').trim() + '" src="' + img.getAttribute('src') + '" alt="" width="18" height="18">';
  }).join('');
  scenes.forEach(function (fig) {
    var cap = fig.querySelector('figcaption');
    var body = document.createElement('div');
    body.className = 'tk-body';
    Array.prototype.slice.call(fig.children).forEach(function (c) { if (c !== cap) body.appendChild(c); });
    var head = document.createElement('div');
    head.className = 'tk-head';
    head.innerHTML = '<span class="tk-brand">' + marks + 'takt</span><span class="tk-title">' + fig.dataset.title + '</span><span class="tk-live"><i></i>live</span>';
    fig.insertBefore(head, cap);
    fig.insertBefore(body, cap);
  });

  var current = null;
  var panelSeen = false;
  function show(fig) {
    if (fig === current || root.hasAttribute('data-still')) return;
    if (current) current.classList.remove('active');
    current = fig;
    fig.classList.add('active');
    fit();
    // Desktop: wait until the pinned panel is on screen.
    if (wide.matches && !panelSeen) { reset(fig); count(fig); return; }
    play(fig);
  }

  new IntersectionObserver(function (entries) {
    entries.forEach(function (e) {
      if (!e.isIntersecting || panelSeen) return;
      panelSeen = true;
      if (wide.matches && current) play(current);
    });
  }, { threshold: 0.4 }).observe(panel);

  // Desktop: scale the pinned panel down when its scene is taller than the
  // room under the nav, so every scene shows whole on a short screen.
  function fit() {
    panel.style.transform = '';
    if (!wide.matches || !current || current.parentNode !== panel) return;
    var top = parseFloat(getComputedStyle(panel).top) || 0;
    var room = window.innerHeight - top - 12;
    var h = current.offsetHeight;
    if (h > room) panel.style.transform = 'scale(' + (room / h).toFixed(4) + ')';
  }
  window.addEventListener('resize', fit);

  // Desktop: the scene follows the section whose heading has passed a line a
  // third of the way down the viewport. Switching needs the heading to clear
  // the line by a margin, so scrolling slowly near a boundary doesn't flicker.
  var LINE = 0.33, MARGIN = 40;
  var heads = sections.map(function (s) { return s.querySelector('h2'); });
  var index = 0, ticking = false;
  function pick() {
    ticking = false;
    var line = window.innerHeight * LINE;
    var cand = 0;
    heads.forEach(function (h, i) { if (h.getBoundingClientRect().top <= line) cand = i; });
    if (cand > index && heads[cand].getBoundingClientRect().top > line - MARGIN) cand = index;
    if (cand < index && heads[index].getBoundingClientRect().top < line + MARGIN) cand = index;
    if (cand !== index || !current) { index = cand; show(scenes[index]); }
  }
  function onScroll() { if (!ticking) { ticking = true; requestAnimationFrame(pick); } }

  var observer;
  function layout() {
    if (observer) observer.disconnect();
    window.removeEventListener('scroll', onScroll);
    run++;
    current = null;
    if (wide.matches) {
      scenes.forEach(function (fig) { panel.appendChild(fig); });
      index = 0;
      window.addEventListener('scroll', onScroll, { passive: true });
      pick();
    } else {
      // Phones: each scene sits in its own section and plays when it comes into view.
      sections.forEach(function (s, i) { s.insertBefore(scenes[i], s.firstChild); scenes[i].classList.remove('active'); });
      observer = new IntersectionObserver(function (entries) {
        entries.forEach(function (e) { if (e.isIntersecting) show(e.target); });
      }, { threshold: 0.6 });
      scenes.forEach(function (fig) { observer.observe(fig); });
    }
  }
  window.taktScene = function () { return current ? current.dataset.title : ''; };

  layout();
  wide.addEventListener('change', layout);
})();
