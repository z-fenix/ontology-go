// Replaces the console with a notice when the browser engine is too old for it. The page loads this file as it is, ahead
// of the bundle, and the engines it is for can be very old: use nothing newer than ES3.
(function () {
  var minimum = 111; // build.target in vite.config.ts
  var ua = navigator.userAgent || "";
  var chromium = /Chrom(?:e|ium)\/(\d+)/.exec(ua);
  // Many Chinese browsers have a compatibility mode, which runs pages in the engine of Internet Explorer.
  var explorer = /MSIE |Trident\//.test(ua);
  if (!explorer && !(chromium && Number(chromium[1]) < minimum)) return;

  var savedLang = "";
  try {
    savedLang = window.localStorage ? window.localStorage.getItem("ontology_console_lang") || "" : "";
  } catch (e) {
    savedLang = "";
  }
  var preferEn = /^en\b/i.test(savedLang);
  var engine = explorer ? "Internet Explorer" : (chromium && chromium[1] ? "Chromium " + chromium[1] : "");

  var fallbackCopy = function (text, done) {
    try {
      var ta = document.createElement("textarea");
      ta.value = text;
      ta.setAttribute("readonly", "readonly");
      ta.style.position = "fixed";
      ta.style.opacity = "0";
      document.body.appendChild(ta);
      ta.select();
      document.execCommand("copy");
      document.body.removeChild(ta);
      done();
    } catch (e) {
      // Ignore copy failure on locked-down legacy browsers.
    }
  };

  var copyUrl = function (btn, copiedLabel) {
    var href = window.location.href;
    var markCopied = function () {
      btn.innerHTML = copiedLabel;
    };
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(href).then(markCopied, function () {
        fallbackCopy(href, markCopied);
      });
      return;
    }
    fallbackCopy(href, markCopied);
  };

  var zhSection =
    '<h1 style="font-size:22px">浏览器版本过旧</h1>' +
    (engine
      ? "<p>当前浏览器内核：<b>" + engine + "</b>。控制台需要 <b>Chromium " + minimum + "</b> 或更高版本的内核。</p>"
      : "<p>控制台需要 <b>Chromium " + minimum + "</b> 或更高版本的内核。</p>") +
    "<p>请换用以下任一浏览器：</p>" +
    "<ul>" +
    "<li>Chrome 或 Edge 的最近两个主版本</li>" +
    "<li>内核为 Chromium " + minimum + " 及以上的国产浏览器（360、奇安信、红莲花等）</li>" +
    "</ul>" +
    (explorer ? "<p>如果当前浏览器有“极速模式”，请先从“兼容模式”切换到“极速模式”。</p>" : "") +
    '<p style="margin-top:16px"><button id="copy-page-url-zh" type="button" style="height:32px;padding:0 12px;border-radius:4px;border:1px solid #0f766e;background:#0f766e;color:#ffffff;cursor:pointer;font-size:13px">复制本页地址</button></p>';

  var enSection =
    '<div lang="en">' +
    '<h1 style="font-size:22px">Your browser is too old</h1>' +
    (engine
      ? "<p>Current browser engine: <b>" + engine + "</b>. The console needs <b>Chromium " + minimum + "</b> or later.</p>"
      : "<p>The console needs <b>Chromium " + minimum + "</b> or later.</p>") +
    "<p>Use one of these browsers:</p>" +
    "<ul>" +
    "<li>One of the last two major versions of Chrome or Edge</li>" +
    "<li>A Chinese browser (360, Qi An Xin, Honglianhua and others) whose engine is Chromium " + minimum + " or later</li>" +
    "</ul>" +
    (explorer ? "<p>If your browser has a speed mode (极速模式), switch from compatibility mode to it first.</p>" : "") +
    '<p style="margin-top:16px"><button id="copy-page-url-en" type="button" style="height:32px;padding:0 12px;border-radius:4px;border:1px solid #0f766e;background:#0f766e;color:#ffffff;cursor:pointer;font-size:13px">Copy page URL</button></p>' +
    "</div>";

  document.title = preferEn ? "Browser too old / 浏览器版本过旧" : "浏览器版本过旧 / Browser too old";
  // This also takes away #root, where the console would go.
  document.body.innerHTML =
    '<div id="browser-too-old" style="max-width:640px;margin:64px auto;padding:0 24px;font:15px/1.7 sans-serif;color:#1f2937">' +
    (preferEn ? enSection : zhSection) +
    '<hr style="margin:32px 0;border:0;border-top:1px solid #d1d5db">' +
    (preferEn ? zhSection : enSection) +
    "</div>";

  var btnZh = document.getElementById("copy-page-url-zh");
  if (btnZh) {
    btnZh.onclick = function () {
      copyUrl(btnZh, "已复制本页地址");
    };
  }
  var btnEn = document.getElementById("copy-page-url-en");
  if (btnEn) {
    btnEn.onclick = function () {
      copyUrl(btnEn, "Page URL copied");
    };
  }
})();
