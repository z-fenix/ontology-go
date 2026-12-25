// Replaces the console with a notice when the browser engine is too old for it. The page loads this file as it is, ahead
// of the bundle, and the engines it is for can be very old: use nothing newer than ES3.
(function () {
  var minimum = 111; // build.target in vite.config.ts
  var ua = navigator.userAgent;
  var chromium = /Chrom(?:e|ium)\/(\d+)/.exec(ua);
  // Many Chinese browsers have a compatibility mode, which runs pages in the engine of Internet Explorer.
  var explorer = /MSIE |Trident\//.test(ua);
  if (!explorer && !(chromium && Number(chromium[1]) < minimum)) return;

  var engine = explorer ? "Internet Explorer" : "Chromium " + chromium[1];
  document.title = "浏览器版本过旧 / Browser too old";
  // This also takes away #root, where the console would go.
  document.body.innerHTML =
    '<div id="browser-too-old" style="max-width:640px;margin:64px auto;padding:0 24px;font:15px/1.7 sans-serif;color:#1f2937">' +
    '<h1 style="font-size:22px">浏览器版本过旧</h1>' +
    "<p>当前浏览器内核：<b>" + engine + "</b>。控制台需要 <b>Chromium " + minimum + "</b> 或更高版本的内核。</p>" +
    "<p>请换用以下任一浏览器：</p>" +
    "<ul>" +
    "<li>Chrome 或 Edge 的最近两个主版本</li>" +
    "<li>内核为 Chromium " + minimum + " 及以上的国产浏览器（360、奇安信、红莲花等）</li>" +
    "</ul>" +
    (explorer ? "<p>如果当前浏览器有“极速模式”，请先从“兼容模式”切换到“极速模式”。</p>" : "") +
    '<hr style="margin:32px 0;border:0;border-top:1px solid #d1d5db">' +
    '<div lang="en">' +
    '<h1 style="font-size:22px">Your browser is too old</h1>' +
    "<p>Current browser engine: <b>" + engine + "</b>. The console needs <b>Chromium " + minimum + "</b> or later.</p>" +
    "<p>Use one of these browsers:</p>" +
    "<ul>" +
    "<li>One of the last two major versions of Chrome or Edge</li>" +
    "<li>A Chinese browser (360, Qi An Xin, Honglianhua and others) whose engine is Chromium " + minimum + " or later</li>" +
    "</ul>" +
    (explorer ? "<p>If your browser has a speed mode (极速模式), switch from compatibility mode to it first.</p>" : "") +
    "</div></div>";
})();
