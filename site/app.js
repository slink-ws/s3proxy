(function () {
  "use strict";

  var root = document.documentElement;
  var THEME_KEY = "s3proxy-theme";
  var modes = ["auto", "light", "dark"];
  var labels = { auto: "авто", light: "светлая", dark: "тёмная" };
  var themeBtn = document.getElementById("theme");

  function currentMode() {
    var m = root.getAttribute("data-theme");
    return modes.indexOf(m) >= 0 ? m : "auto";
  }

  function applyTheme(mode) {
    root.setAttribute("data-theme", mode);
    if (themeBtn) {
      themeBtn.setAttribute("aria-label", "Тема: " + labels[mode]);
      themeBtn.title = "Тема: " + labels[mode];
    }
    try { localStorage.setItem(THEME_KEY, mode); } catch (e) { /* нет storage */ }
  }

  if (themeBtn) {
    var start = currentMode();
    themeBtn.setAttribute("aria-label", "Тема: " + labels[start]);
    themeBtn.title = "Тема: " + labels[start];
    themeBtn.addEventListener("click", function () {
      var next = modes[(modes.indexOf(currentMode()) + 1) % modes.length];
      applyTheme(next);
    });
  }

  /* Tabs */
  var tablist = document.querySelector('[role="tablist"]');
  if (tablist) {
    var tabs = Array.prototype.slice.call(tablist.querySelectorAll('[role="tab"]'));

    function selectTab(tab, focus) {
      tabs.forEach(function (t) {
        var selected = t === tab;
        t.setAttribute("aria-selected", selected ? "true" : "false");
        t.tabIndex = selected ? 0 : -1;
        var panel = document.getElementById(t.getAttribute("aria-controls"));
        if (panel) panel.hidden = !selected;
      });
      if (focus) tab.focus();
    }

    tabs.forEach(function (tab, i) {
      tab.addEventListener("click", function () { selectTab(tab, false); });
      tab.addEventListener("keydown", function (e) {
        var idx = i;
        if (e.key === "ArrowRight") idx = (i + 1) % tabs.length;
        else if (e.key === "ArrowLeft") idx = (i - 1 + tabs.length) % tabs.length;
        else if (e.key === "Home") idx = 0;
        else if (e.key === "End") idx = tabs.length - 1;
        else return;
        e.preventDefault();
        selectTab(tabs[idx], true);
      });
    });
  }

  /* Copy */
  var status = document.getElementById("copy-status");

  function announce(msg) {
    if (!status) return;
    status.textContent = "";
    window.setTimeout(function () { status.textContent = msg; }, 30);
  }

  function fallbackCopy(text) {
    var area = document.createElement("textarea");
    area.value = text;
    area.setAttribute("readonly", "");
    area.style.position = "fixed";
    area.style.top = "-1000px";
    document.body.appendChild(area);
    area.select();
    var ok = false;
    try { ok = document.execCommand("copy"); } catch (e) { ok = false; }
    document.body.removeChild(area);
    return ok;
  }

  Array.prototype.forEach.call(document.querySelectorAll(".copy"), function (btn) {
    btn.addEventListener("click", function () {
      var panel = btn.closest(".panel");
      var code = panel ? panel.querySelector("code") : null;
      if (!code) return;
      var text = code.textContent;
      var label = btn.getAttribute("aria-label") || "Копировать";
      var timer = 0;

      function done(ok) {
        announce(ok ? "Скопировано" : "Не удалось скопировать");
        btn.classList.toggle("copied", ok);
        btn.title = ok ? "Скопировано" : "Не удалось скопировать";
        window.clearTimeout(timer);
        timer = window.setTimeout(function () {
          btn.classList.remove("copied");
          btn.title = label;
        }, 1500);
      }

      if (navigator.clipboard && navigator.clipboard.writeText) {
        navigator.clipboard.writeText(text).then(function () {
          done(true);
        }, function () {
          done(fallbackCopy(text));
        });
      } else {
        done(fallbackCopy(text));
      }
    });
  });
})();
