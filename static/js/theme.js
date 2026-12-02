/* The light/dark toggle, as org42.net does it (org42.net repo,
   assets/js/main.js, "Dark mode toggle"): keep the two in sync.
   The inline script in each page's <head> applies the saved theme before
   first paint; this wires the button and keeps its label and the
   theme-color meta in step. */
(function () {
  'use strict';

  // ---------- Dark mode toggle ----------
  var darkToggle = document.getElementById('darkModeToggle');
  var prefersDark = window.matchMedia('(prefers-color-scheme: dark)');
  var themeColorMeta = document.querySelector('meta[name="theme-color"]');

  function applyTheme(dark) {
    document.documentElement.setAttribute('data-theme', dark ? 'dark' : 'light');
    if (darkToggle) {
      darkToggle.setAttribute('aria-label', dark ? 'Switch to light mode' : 'Switch to dark mode');
    }
    if (themeColorMeta) {
      themeColorMeta.setAttribute('content', dark ? '#0B1622' : '#0F2A3F');
    }
  }

  var savedTheme = localStorage.getItem('theme');
  applyTheme(savedTheme ? savedTheme === 'dark' : prefersDark.matches);

  if (darkToggle) {
    darkToggle.addEventListener('click', function () {
      var isDark = document.documentElement.getAttribute('data-theme') === 'dark';
      var next = !isDark;
      localStorage.setItem('theme', next ? 'dark' : 'light');
      applyTheme(next);
    });
  }
})();
