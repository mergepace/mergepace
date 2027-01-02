// A refresh that fills a form in by itself (Customize, 3 seconds after it
// opens) is marked data-skip-if-editing="<form id>": when someone has
// focus in that form or has typed something not sent yet, it doesn't swap,
// so nothing they typed is lost.
document.addEventListener("htmx:beforeSwap", function (e) {
  var el = e.detail && e.detail.requestConfig && e.detail.requestConfig.elt;
  var id = el && el.getAttribute && el.getAttribute("data-skip-if-editing");
  var form = id && document.getElementById(id);
  if (!form) return;
  var busy = form.contains(document.activeElement) && document.activeElement !== form;
  if (busy || mpTyped(form)) e.detail.shouldSwap = false;
});
// mpTyped says whether some text in root was changed and not sent yet.
function mpTyped(root) {
  var fields = root.querySelectorAll("input:not([type=hidden]):not([type=checkbox]):not([type=radio]), textarea");
  for (var i = 0; i < fields.length; i++) if (fields[i].value !== fields[i].defaultValue) return true;
  return false;
}

// mpShow brings el on screen when it isn't all there: to the middle, or from
// its top when it is taller than the screen. On a phone the repository's
// tabs cover the bottom.
function mpShow(el) {
  if (!mpInView(el)) el.scrollIntoView({ block: el.getBoundingClientRect().height < mpBottom() ? "center" : "start" });
}
function mpInView(el) { var r = el.getBoundingClientRect(); return r.top >= 0 && r.bottom <= mpBottom(); }
function mpBottom() {
  var tabs = document.querySelector(".appbar > nav");
  return tabs && getComputedStyle(tabs).position === "fixed" ? tabs.getBoundingClientRect().top : innerHeight;
}
// mpNoFocus: nothing on the page has the focus.
function mpNoFocus() { return !document.activeElement || document.activeElement === document.body; }
// mpAsk gives the part of root marked data-focus the focus, so it is read
// out and answered, and brings it on screen: a question asked first
// ("Looser:"), what went wrong, a secret shown once, the rule a button
// changed.
function mpAsk(root) {
  var q = root && root.querySelector("[data-focus]");
  if (!q) return;
  q.focus({ preventScroll: true });
  mpShow(q);
}

// mpInPanel says a problem in the open side panel, over what it holds, and
// gives it the focus: the page's own places for one are behind the panel, out
// of the keyboard's reach. false when no panel is open.
function mpInPanel(text) {
  var box = document.querySelector("#panel:not([hidden]) > .mp-panel-box");
  if (!box) return false;
  mpPanelQuiet();
  var said = document.createElement("div");
  said.id = "panel-said";
  said.className = "ui-notice bad";
  said.setAttribute("role", "alert");
  said.tabIndex = -1;
  var p = document.createElement("p");
  p.textContent = text;
  said.appendChild(p);
  box.querySelector(".mp-panel-head").after(said);
  said.focus({ preventScroll: true });
  mpShow(said);
  return true;
}
function mpPanelQuiet() { var said = document.getElementById("panel-said"); if (said) said.remove(); }

// data-replace-url: a page that answered a post and shows something once (a
// secret) takes this address in the bar, so a reload asks for that page
// with a get and does not send the post again.
(function () {
  var q = document.querySelector("[data-replace-url]");
  if (q && window.history && history.replaceState) history.replaceState(null, "", q.getAttribute("data-replace-url"));
})();

// Copy buttons: <button data-copy="input-id">.
document.addEventListener("click", function (e) {
  var b = e.target.closest("[data-copy]");
  if (!b) return;
  var el = document.getElementById(b.getAttribute("data-copy"));
  if (!el) return;
  el.select();
  var done = function () { b.textContent = "Copied"; setTimeout(function () { b.textContent = "Copy"; }, 2000); };
  if (navigator.clipboard) navigator.clipboard.writeText(el.value).then(done, function () { document.execCommand("copy"); done(); });
  else { document.execCommand("copy"); done(); }
});

// Header menus: the button opens and closes its menu (aria-expanded
// follows); Escape closes it and puts focus back on the button; so does a
// click outside.
(function () {
  function buttons() { return document.querySelectorAll(".menu-button[aria-controls]"); }
  function set(b, open) {
    var m = document.getElementById(b.getAttribute("aria-controls"));
    if (!m) return;
    m.hidden = !open;
    b.setAttribute("aria-expanded", open ? "true" : "false");
    if (open) { var f = m.querySelector("input, a, button"); if (f) f.focus(); }
  }
  function isOpen(b) { return b.getAttribute("aria-expanded") === "true"; }
  function closeAll(except) {
    buttons().forEach(function (b) { if (b !== except && isOpen(b)) set(b, false); });
  }
  document.addEventListener("click", function (e) {
    var b = e.target.closest(".menu-button[aria-controls]");
    if (b) { var open = !isOpen(b); closeAll(b); back = null; set(b, open); if (open) opened(b); return; }
    if (!e.target.closest(".menu")) closeAll(null);
  });
  document.addEventListener("keydown", function (e) {
    if (e.key !== "Escape") return;
    buttons().forEach(function (b) {
      if (!isOpen(b)) return;
      set(b, false);
      (back && back.isConnected ? back : b).focus();
      back = null;
    });
  });
  // Find (findbox.go): /find answers what is typed with the features, tasks,
  // people and places it means, and nothing typed with where one can go.
  // Listened for on the document: a page swapped in without a reload brings a
  // new header.
  //
  // back is where the keyboard was when a key opened the box: Escape puts it
  // back there.
  var back = null;
  var mac = /Mac|iPhone|iPad/.test(navigator.platform || "");
  function typed(find) { return find.value.trim().replace(/\s+/g, " "); }
  function results() { return document.getElementById("find-results"); }
  // answered says the results shown are for the text in the box now.
  function answered(find) { var got = results() && results().firstElementChild; return !!got && got.getAttribute("data-q") === typed(find); }
  function opened(b) {
    var find = document.getElementById("find-box");
    if (!find || !b.classList.contains("find-button")) return;
    find.select();
    if (!answered(find) && window.htmx) htmx.trigger(find, "mp:find");
  }
  // Ctrl K, or ⌘ K on a Mac, opens the box from every page. A field that uses
  // that key itself keeps it (it prevents the event, or is an editor), and so
  // does a page behind an open panel or dialog.
  document.addEventListener("keydown", function (e) {
    if ((e.key || "").toLowerCase() !== "k" || e.altKey || e.shiftKey || e.isComposing || e.defaultPrevented) return;
    if (mac ? !e.metaKey || e.ctrlKey : !e.ctrlKey || e.metaKey) return;
    var at = document.activeElement, b = document.querySelector(".find-button");
    if (!b || b.closest("[inert]") || (at && at.isContentEditable)) return;
    e.preventDefault();
    if (!isOpen(b)) { closeAll(b); back = at && at !== document.body ? at : null; set(b, true); }
    else document.getElementById("find-box").focus();
    opened(b);
  });
  if (mac) document.addEventListener("htmx:load", macKeys);
  function macKeys() {
    document.querySelectorAll(".find-button").forEach(function (b) {
      b.setAttribute("aria-keyshortcuts", "Meta+K");
      b.querySelector(".find-key").setAttribute("data-key", "⌘ K");
    });
  }
  if (mac) macKeys();
  // sum tells a screen reader how many answers there are.
  function sum(find) {
    var n = matches().length, none = results().querySelector("[data-find-none]"), said = document.getElementById("find-said");
    if (said) said.textContent = !typed(find) ? "" : n ? n + (n === 1 ? " result" : " results") : none ? none.textContent : "";
  }
  document.addEventListener("input", function (e) {
    if (!e.target || e.target.id !== "find-box") return;
    document.getElementById("find-failed").hidden = true;
    mark(null);
  });
  document.addEventListener("htmx:afterSwap", function (e) {
    var find = document.getElementById("find-box");
    if (!find || !e.detail || e.detail.target !== results()) return;
    mark(null);
    sum(find);
  });
  ["htmx:responseError", "htmx:sendError", "htmx:timeout"].forEach(function (name) {
    document.addEventListener(name, function (e) {
      if (!e.detail || !e.detail.elt || e.detail.elt.id !== "find-box") return;
      results().replaceChildren();
      document.getElementById("find-failed").hidden = false;
      document.getElementById("find-said").textContent = document.getElementById("find-failed").textContent;
    });
  });
  // Down and Up move through the answers, Enter opens the highlighted one, or
  // the first; before the answer is in, it opens the page of results. The
  // input keeps focus; aria-activedescendant tells screen readers which one
  // is highlighted.
  function matches() { return Array.prototype.slice.call(document.querySelectorAll("#find-results li a")); }
  function mark(a) {
    document.querySelectorAll("#find-results a.active").forEach(function (x) { x.classList.remove("active"); });
    var find = document.getElementById("find-box");
    if (a) { a.classList.add("active"); a.scrollIntoView({ block: "nearest" }); }
    if (find) find.setAttribute("aria-activedescendant", a ? a.id : "");
  }
  document.addEventListener("keydown", function (e) {
    if (!e.target || e.target.id !== "find-box" || e.isComposing) return;
    var list = matches(), cur = list.indexOf(document.querySelector("#find-results a.active"));
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      if (!list.length) return;
      e.preventDefault();
      var n = e.key === "ArrowDown" ? cur + 1 : cur < 0 ? list.length - 1 : cur - 1;
      mark(list[(n + list.length) % list.length]);
    } else if (e.key === "Enter") {
      var pick = cur >= 0 ? list[cur] : typed(e.target) && answered(e.target) ? list[0] : null;
      if (pick || !typed(e.target)) e.preventDefault();
      if (pick) pick.click();
    }
  });
})();

// htmx doesn't show 4xx bodies; show a 401's message (the session ended)
// at the top of the page, or in the panel that is open over it.
document.addEventListener("htmx:responseError", function (e) {
  var xhr = e.detail && e.detail.xhr;
  if (!xhr || xhr.status !== 401) return;
  var text = (xhr.responseText || "").trim() || "Your session has ended. Reload the page to sign in again.";
  if (mpInPanel(text)) return;
  var box = document.getElementById("session-alert");
  if (!box) return;
  box.textContent = text;
  box.hidden = false;
});

// A part that loads after the page opens (data-load-part) says so when its
// request fails: an error answer, no answer, or none within its timeout.
// Its "Loading…" lines (data-loading) go and its messages saying what to do
// (data-load-failed) show, so the page never stays on "Loading…" (#3214).
(function () {
  function failed(e) {
    var el = e.detail && e.detail.elt;
    if (!el || !el.hasAttribute || !el.hasAttribute("data-load-part")) return;
    el.querySelectorAll("[data-loading]").forEach(function (x) { x.remove(); });
    el.querySelectorAll("[data-load-failed]").forEach(function (x) { x.hidden = false; });
    el.querySelectorAll("[aria-busy]").forEach(function (x) { x.removeAttribute("aria-busy"); });
  }
  // A fold that loads when it opens (lazyfold) says so in its place.
  function foldFailed(e) {
    var el = e.detail && e.detail.elt;
    var body = el && el.matches && el.matches("details[hx-get]") && el.querySelector(".fold-body");
    if (!body) return;
    var p = document.createElement("p");
    p.className = "error";
    p.setAttribute("role", "alert");
    p.textContent = "Couldn't read this just now. Reload the page in a minute.";
    body.replaceChildren(p);
  }
  ["htmx:responseError", "htmx:sendError", "htmx:timeout"].forEach(function (name) {
    document.addEventListener(name, failed);
    document.addEventListener(name, foldFailed);
  });
})();

// Hidden tabs and changes (#3503). A tab that stays hidden for 2 minutes
// stops asking: its polling parts send nothing and its stream closes. Shown
// again, it asks once. After a shorter time away it asks only if something
// changed meanwhile (#769). A page with data-changes holds one light stream
// (server-sent events) that says when something changed; its parts that
// listen (hx-trigger "mp:changed") then ask again, and only then. Their
// slow poll (every 60 s) is the backstop for when the stream drops.
(function () {
  var hiddenStop = 120000;
  var hiddenSince = 0;
  var source = null;
  var timer = null;
  var asked = null;
  var missed = false; // something changed while the tab was hidden
  function stopped() { return document.hidden && hiddenSince && Date.now() - hiddenSince >= hiddenStop; }
  function ask() {
    document.querySelectorAll("[hx-trigger*='mp:changed']").forEach(function (el) { htmx.trigger(el, "mp:changed"); });
  }
  // The answer to Pause, Resume or Change when it ends: what else on the page
  // speaks of the pause asks again at once.
  document.addEventListener("mp:paused", function () { if (window.htmx) ask(); });
  function changed() {
    if (document.hidden) { missed = true; return; }
    if (!window.htmx || asked) return;
    // A burst of changes asks once.
    asked = setTimeout(function () {
      asked = null;
      if (document.hidden) { missed = true; return; }
      ask();
    }, 1000);
  }
  // open holds the stream the page asks for: after a page swapped in
  // without a reload, the old repository's stream closes, and a page
  // without data-changes holds none.
  var sourceURL = null;
  function open() {
    var el = document.querySelector("[data-changes]");
    var url = el && el.getAttribute("data-changes");
    if (source && sourceURL === url) return;
    close();
    if (!url || !window.EventSource) return;
    sourceURL = url;
    source = new EventSource(url);
    source.addEventListener("changed", changed);
  }
  function close() {
    if (source) { source.close(); source = null; sourceURL = null; }
  }
  document.addEventListener("htmx:beforeRequest", function (e) {
    var el = e.detail && e.detail.elt;
    if (!el || !stopped()) return;
    if ((el.getAttribute("hx-trigger") || "").indexOf("every") >= 0) e.preventDefault();
  });
  // A list that refreshes itself (a connection under Testing…) waits while
  // a Change form in it is open: the swap would reset what was typed (#3932).
  document.addEventListener("htmx:beforeRequest", function (e) {
    var el = e.detail && e.detail.elt;
    if (!el || (el.getAttribute("hx-trigger") || "").indexOf("every") < 0) return;
    if (el.querySelector(".conn-change[open]")) e.preventDefault();
  });
  document.addEventListener("visibilitychange", function () {
    if (document.hidden) {
      hiddenSince = Date.now();
      clearTimeout(timer);
      timer = setTimeout(close, hiddenStop);
      return;
    }
    var wasStopped = stopped();
    hiddenSince = 0;
    clearTimeout(timer);
    open();
    if (wasStopped && window.htmx) {
      document.querySelectorAll("[hx-trigger*='mp:visible']").forEach(function (el) { htmx.trigger(el, "mp:visible"); });
    } else if (missed) {
      changed();
    }
    missed = false;
  });
  document.addEventListener("htmx:afterSettle", open);
  open();
})();

// Pages without reloads (#2971). The header's links and the repository's
// tabs are boosted (hx-boost): htmx swaps in the next page's body and keeps
// the address and Back working. They are sent as plain page loads, without
// HX-Request, so the server answers the whole page as without script (a
// signed-out session is sent to Sign in, not answered as a part). A page
// that comes back from somewhere else (a redirect, such as to Sign in) or
// with an error, or doesn't come back, is loaded the usual way instead, so
// it is always shown.
document.addEventListener("htmx:configRequest", function (e) {
  var d = e.detail;
  if (d && d.boosted && d.headers && String(d.verb).toLowerCase() === "get") delete d.headers["HX-Request"];
});
(function () {
  function boostedGet(d) { return d && d.boosted && d.requestConfig && String(d.requestConfig.verb).toLowerCase() === "get"; }
  function load(d) {
    var to = d.requestConfig && d.requestConfig.path;
    if (to) window.location.assign(to);
  }
  document.addEventListener("htmx:beforeSwap", function (e) {
    var d = e.detail;
    if (!boostedGet(d) || !d.xhr) return;
    var asked = new URL(d.requestConfig.path, window.location.href);
    var got = d.xhr.responseURL ? new URL(d.xhr.responseURL) : asked;
    if (d.xhr.status >= 400 || got.pathname + got.search !== asked.pathname + asked.search) {
      d.shouldSwap = false;
      window.location.assign(d.xhr.status >= 400 ? asked.href : got.href);
    }
  });
  // A new page opened: move focus to the page's main part, so keyboard users
  // start at its top and screen readers read the new page, and make sure the
  // tab title is the new page's (htmx sets it from the answer). A page that
  // asks something first has the focus there, as on a full load, once htmx
  // has scrolled the new page to its top.
  document.addEventListener("htmx:afterSettle", function (e) {
    var d = e.detail;
    if (!d || !d.boosted) return;
    if (document.querySelector("[data-focus]")) { setTimeout(function () { mpAsk(document); }); return; }
    var main = document.getElementById("main");
    if (!main) return;
    if (!main.hasAttribute("tabindex")) main.setAttribute("tabindex", "-1");
    main.focus({ preventScroll: true });
  });
  document.addEventListener("htmx:sendError", function (e) { if (boostedGet(e.detail)) load(e.detail); });
  document.addEventListener("htmx:timeout", function (e) { if (boostedGet(e.detail)) load(e.detail); });
})();

// Boosted forms (#3106): Sign in, Sign out and the CLI sign-in pages post
// with htmx and swap in the page that comes back, as the browser would
// show it without script: a redirect htmx followed (Sign in, then the page
// asked for; Sign out, then the Sign in page) and a whole page saying what
// went wrong (a wrong password). htmx shows neither error answers nor
// short text ones, so a problem in plain text (Sign out when the database
// can't be reached) is said at the top of the page instead. The post is
// never sent again: it may have been done already. A form whose answer
// leaves Mergepace's pages (the code host's sign-in, the terminal's own
// address after mergepace login) isn't boosted (hx-boost="false"): the
// browser posts it itself.
(function () {
  function boostedPost(d) { return d && d.boosted && d.requestConfig && String(d.requestConfig.verb).toLowerCase() !== "get"; }
  function say(text) {
    if (mpInPanel(text)) return;
    var box = document.getElementById("session-alert");
    if (!box) {
      box = document.createElement("div");
      box.id = "session-alert";
      box.className = "error-card card";
      box.setAttribute("role", "alert");
      var main = document.querySelector("main") || document.body;
      main.insertBefore(box, main.firstChild);
    }
    box.textContent = text;
    box.hidden = false;
    box.scrollIntoView({ block: "nearest" });
  }
  document.addEventListener("htmx:beforeSwap", function (e) {
    var d = e.detail, x = d && d.xhr;
    if (!boostedPost(d) || !x || x.status < 400) return;
    d.isError = false;
    var type = x.getResponseHeader("Content-Type") || "";
    if (type.indexOf("text/html") === 0 && /<body[\s>]/i.test(x.responseText || "")) {
      d.shouldSwap = true;
      return;
    }
    d.shouldSwap = false;
    say((x.responseText || "").trim() || "Something went wrong. Reload the page and try again.");
  });
  var noAnswer = function (e) { if (boostedPost(e.detail)) say("Mergepace didn't answer. Check your connection, then press the button again."); };
  document.addEventListener("htmx:sendError", noAnswer);
  document.addEventListener("htmx:timeout", noAnswer);
})();

// A form marked data-drop-late (Customize) redraws itself with htmx as it
// changes. Once the person submits it, an answer to a redraw still on its
// way is dropped, and the request cancelled: it would swap the old view in
// over what the submit is saving (#3424). A newer redraw cancelling an
// older one is hx-sync="this:replace" on the form. Enter in a box submits
// "show", which the change's own redraw already answers.
(function () {
  document.addEventListener("submit", function (e) {
    var f = e.target;
    if (!f || !f.hasAttribute || !f.hasAttribute("data-drop-late")) return;
    if (window.htmx && e.submitter && e.submitter.value === "show") { e.preventDefault(); return; }
    f._mpSubmitted = true;
    if (window.htmx) window.htmx.trigger(f, "htmx:abort");
  }, true);
  document.addEventListener("htmx:beforeSwap", function (e) {
    var el = e.detail && e.detail.elt;
    if (el && el._mpSubmitted) e.detail.shouldSwap = false;
  });
  // Back to the page from the browser's cache: the form is live again.
  window.addEventListener("pageshow", function (e) {
    if (!e.persisted) return;
    document.querySelectorAll("[data-drop-late]").forEach(function (f) { f._mpSubmitted = false; });
  });
})();

// What a press did (#said, in the layout): it stays on screen, wherever the
// page is scrolled to and whatever refreshes, until it is closed or the next
// press is answered. A press that fails says so there too: htmx shows
// nothing for an error, so the button would look dead.
(function () {
  function said() { return document.getElementById("said"); }
  function press(d) {
    var c = d && d.requestConfig;
    return !!c && !d.boosted && String(c.verb).toLowerCase() !== "get";
  }
  function tell(text) {
    if (mpInPanel(text)) return;
    var box = said();
    if (!box) return;
    var p = document.createElement("p");
    p.className = "error card error-card";
    p.setAttribute("role", "alert");
    p.textContent = text + " ";
    var b = document.createElement("button");
    b.type = "button";
    b.className = "secondary";
    b.setAttribute("data-said-close", "");
    b.textContent = "Close";
    p.appendChild(b);
    box.replaceChildren(p);
  }
  document.addEventListener("htmx:responseError", function (e) {
    var d = e.detail, x = d && d.xhr;
    if (!press(d) || !x || x.status === 401) return; // 401: said at the top (above)
    var plain = (x.getResponseHeader("Content-Type") || "").indexOf("text/plain") === 0;
    var text = plain ? (x.responseText || "").trim() : "";
    tell(text && text.length <= 600 ? text : "Something went wrong. Reload the page and try again.");
  });
  var noAnswer = function (e) { if (press(e.detail)) tell("Mergepace didn't answer. Check your connection, then press the button again."); };
  document.addEventListener("htmx:sendError", noAnswer);
  document.addEventListener("htmx:timeout", noAnswer);
  // The next press is answered: what the last one said goes. An answer with
  // something to say puts it there itself (out of band).
  document.addEventListener("htmx:beforeSwap", function (e) {
    if (!press(e.detail) || !e.detail.shouldSwap) return;
    if (said()) said().replaceChildren();
    mpPanelQuiet();
  });
  document.addEventListener("click", function (e) {
    var b = e.target.closest && e.target.closest("[data-said-close]");
    if (!b) return;
    e.preventDefault();
    if (said() && said().contains(b)) { said().replaceChildren(); return; }
    if (b.closest("#panel-said")) { mpPanelQuiet(); var h = document.querySelector("#panel h2"); if (h) h.focus(); return; }
    // The same message drawn in the page itself: that one goes.
    var own = b.closest("[role=alert], [role=status]");
    if (own) own.remove();
  });
  // What a press in a panel left in #said shows in the panel, which covers it.
  function inPanel(d) {
    var head = press(d) && said() && said().firstElementChild && document.querySelector("#panel:not([hidden]) .mp-panel-head");
    if (!head) return;
    mpPanelQuiet();
    var here = document.createElement("div");
    here.id = "panel-said";
    here.tabIndex = -1;
    here.append.apply(here, said().childNodes);
    head.after(here);
    here.focus({ preventScroll: true });
    mpShow(here);
  }
  document.addEventListener("htmx:afterSettle", function (e) {
    inPanel(e.detail);
    var q = said() && said().querySelector("[data-focus]");
    if (q && !said().contains(document.activeElement)) q.focus({ preventScroll: true });
  });
})();

// A refresh never undoes what a person did on the page. For every part of
// every page, with no mark needed on any of them:
// - a fold they opened stays open, and one they closed stays closed;
// - a list they scrolled sideways stays there, and the focus stays put;
// - a part they are typing in, or pressing on, waits to be redrawn.
// An answer to their own press keeps the other folds too, but may close or
// open the one the press came from (a form that saved).
(function () {
  var folds = ".ui-fold, .more-item, .card, .fold, .limit-group";
  var before = null, down = 0, up = 0, presses = 0, waiting = 0;
  function press(d) { return !!d.requestConfig && String(d.requestConfig.verb).toLowerCase() !== "get"; }
  // byItself: a refresh nobody pressed for (a timer, an event, a load).
  function byItself(d) {
    var ev = d.requestConfig && d.requestConfig.triggeringEvent;
    return !press(d) && !(ev && /^(click|submit|change|input|key|toggle)/.test(ev.type));
  }
  // redraws: a form that shows what it would do as it is filled in
  // (Customize) isn't answered yet: the page stays where the person is.
  function redraws(d) {
    var el = d.requestConfig && d.requestConfig.elt;
    return !!(el && el.hasAttribute && el.hasAttribute("data-drop-late"));
  }
  function repeats(el) { return /every |mp:changed/.test((el && el.getAttribute && el.getAttribute("hx-trigger")) || ""); }
  function words(el) {
    if (!el) return "";
    var c = el.cloneNode(true);
    c.querySelectorAll("time").forEach(function (t) { t.remove(); });
    return c.textContent.trim().replace(/\s+/g, " ");
  }
  // place names an element by where it is, so the one drawn in its stead is
  // found again: its id, or the part and the row it is in, and its words
  // (less their numbers, which a refresh changes).
  function place(el, label) {
    if (el.id) return "#" + el.id;
    var up = el.parentElement, part = up && up.closest("[id]"), row = up && up.closest("li, tr");
    return [part ? part.id : "", row ? words(row.querySelector(".ui-row-title, a, strong") || row.firstElementChild) : "",
      label.replace(/\d+/g, "#")].join("|");
  }
  function each(sel, label, fn) {
    var seen = {};
    document.querySelectorAll(sel).forEach(function (el) {
      var k = place(el, label(el));
      seen[k] = (seen[k] || 0) + 1;
      fn(k + "|" + seen[k], el);
    });
  }
  function foldWords(d) { var s = d.querySelector("summary"); return s ? s.getAttribute("aria-label") || words(s) : ""; }
  function ownWords(el) { return el.tagName + (el.getAttribute("aria-label") || (el.matches("select, input") ? el.name : words(el))); }
  var scrolls = "[role=region][tabindex], pre", focusable = "summary, a, button, select, input:not([type=hidden])";
  function keep(d) {
    var b = { folds: {}, scrolls: {}, at: null, focus: null, mine: null, said: null, old: new Set(), byItself: byItself(d) };
    each("details", foldWords, function (k, el) {
      b.folds[k] = { open: el.open, touched: !!el._mpTouched };
      b.old.add(el);
    });
    each(scrolls, function (el) { return el.getAttribute("aria-label") || ""; }, function (k, el) {
      if (el.scrollLeft || el.scrollTop) b.scrolls[k] = [el.scrollLeft, el.scrollTop];
      b.old.add(el);
    });
    if (!b.byItself && !redraws(d)) b.said = answerLines().map(function (a) { return a[0]; });
    var at = document.activeElement, sent = d.requestConfig && d.requestConfig.elt;
    if (mpNoFocus()) at = sent && sent._mpAt;
    if (at) {
      if (at.matches(focusable) && !at.id) each(focusable, ownWords, function (k, el) { if (el === at) b.focus = k; });
      anchoring(false); // before it is measured, so the browser has let go
      b.at = { el: at, value: at.value, from: at.selectionStart, to: at.selectionEnd, top: at.getBoundingClientRect().top, y: scrollY };
    }
    if (!b.byItself && d.requestConfig && d.requestConfig.elt && d.requestConfig.elt.closest) {
      var own = d.requestConfig.elt.closest("details");
      if (own && (!own.matches(folds) || own.closest(".ui-row"))) each("details", foldWords, function (k, el) { if (el === own) b.mine = k; });
    }
    return b;
  }
  // back puts it all back on what was drawn. A fold that asks for its body
  // when it opens waits until htmx has set it up (settled).
  function back(settled) {
    var b = before;
    if (!b) return;
    each("details", foldWords, function (k, el) {
      var was = b.folds[k];
      if (!was || b.old.has(el) || k === b.mine) return;
      if (el.hasAttribute("hx-get") && !settled) return;
      b.old.add(el);
      if (was.touched) el._mpTouched = true;
      if (was.open && !el.open) el.open = true;
      else if (!was.open && was.touched && b.byItself && el.open) el.open = false;
    });
    each(scrolls, function (el) { return el.getAttribute("aria-label") || ""; }, function (k, el) {
      if (!b.scrolls[k] || b.old.has(el)) return;
      b.old.add(el);
      el.scrollLeft = b.scrolls[k][0];
      el.scrollTop = b.scrolls[k][1];
    });
    var at = b.at, f = at && again(b);
    if (!f) return;
    // htmx puts the focus back on an id too, but not into a fold it has just
    // drawn closed: the text a person selected there would be let go.
    if (mpNoFocus() && (!f.id || f.value === at.value)) {
      f.focus({ preventScroll: true });
      if (typeof at.from === "number" && f.value === at.value && document.activeElement === f) f.setSelectionRange(at.from, at.to);
    }
    // It stays where it is on screen: what is drawn above it pushes it away.
    // A scroll since it was measured moved it on screen by itself: that is
    // the person's (the browser's own is off, below), and is not scrolled
    // back. An answer that changes several parts comes here once for each.
    if (settled || at.top < 0 || at.top >= innerHeight || !f.getClientRects().length) return;
    var by = f.getBoundingClientRect().top - (at.top - (scrollY - at.y));
    if (Math.abs(by) >= 1) scrollBy(0, by);
    at.top = f.getBoundingClientRect().top;
    at.y = scrollY;
  }
  // Browsers follow something of their own choice when what is above it
  // changes (scroll anchoring), often what the answer replaced: not while the
  // page is held to what the person has the focus on.
  // (On <body>: Chrome doesn't listen to it on <html>.)
  function anchoring(on) { document.body.classList.toggle("mp-held", !on); }
  // again is what had the focus, or the one drawn in its stead.
  function again(b) {
    var was = b.at.el, now = null;
    if (was.isConnected) return was;
    if (was.id) return document.getElementById(was.id);
    if (b.focus) each(focusable, ownWords, function (k, el) { if (k === b.focus) now = el; });
    return now;
  }
  function editing(part) {
    var at = document.activeElement;
    return (at && part.contains(at) && at.matches("input:not([readonly]):not([type=checkbox]):not([type=radio]), textarea:not([readonly]), select")) || mpTyped(part);
  }
  document.addEventListener("click", function (e) {
    var s = e.target.closest && e.target.closest("summary");
    if (s && s.parentElement) s.parentElement._mpTouched = true;
  }, true);
  // A tap is a press and a release: redrawn in between, the button under the
  // finger is gone and the tap does nothing.
  document.addEventListener("pointerdown", function () { down = Date.now(); }, true);
  ["pointerup", "pointercancel"].forEach(function (n) {
    document.addEventListener(n, function () { down = 0; up = Date.now(); }, true);
  });
  document.addEventListener("htmx:beforeRequest", function (e) {
    var d = e.detail;
    if (!d || !d.elt) return;
    if (press(d)) presses++;
    d.elt._mpPresses = presses;
  });
  document.addEventListener("htmx:beforeSend", function (e) { if (press(e.detail)) waiting++; });
  document.addEventListener("htmx:afterRequest", function (e) { if (press(e.detail) && waiting) waiting--; });
  document.addEventListener("htmx:beforeSwap", function (e) {
    var d = e.detail;
    before = null;
    if (d && d.boosted) mpHashOpened = null; // another page: its #part opens
    if (!d || d.boosted || !d.shouldSwap) return;
    var el = d.requestConfig && d.requestConfig.elt;
    if (byItself(d) && repeats(el)) {
      // Asked before a press that has been sent since, or while one waits
      // for its answer: it shows the page as it was before that press.
      var old = waiting > 0 || el._mpPresses !== presses;
      // A release outside the window is never told: 5 s is no tap.
      var tapping = (down && Date.now() - down < 5000) || Date.now() - up < 400;
      if (old || tapping || (d.target && editing(d.target))) {
        d.shouldSwap = false;
        if (old || tapping) setTimeout(function () { if (el.isConnected && window.htmx) htmx.trigger(el, "mp:changed"); }, 600);
        return;
      }
    }
    before = keep(d);
  });
  // What a press answers with is brought on screen when it was drawn above or
  // below it: a long form's Save is often far from where the page says so.
  var answers = "[role=alert], .ui-notice, .ui-looser, .ui-saved, .saved-line, #saved-line, .error, .ok[role=status], .card[role=status], .save-bar [role=status]";
  function shown(el) { return el.checkVisibility ? el.checkVisibility() : el.offsetParent !== null; }
  function answerLines() {
    var out = [];
    document.querySelectorAll(answers).forEach(function (el) {
      var t = shown(el) && !el.closest("#said") ? words(el) : "";
      if (t) out.push([t, el]);
    });
    return out;
  }
  function bringAnswer() {
    var b = before;
    if (!b || b.byItself || !b.said) return;
    var had = b.said, box = document.getElementById("said");
    b.said = null;
    if (box && box.firstElementChild) return;
    var fresh = answerLines().filter(function (a) { return had.indexOf(a[0]) < 0; })[0];
    if (!fresh) return;
    // A question takes the focus too, so it is read out and answered next.
    var q = fresh[1].closest("[data-focus]");
    if (q) q.focus({ preventScroll: true });
    if (!q && fresh[1].getAttribute("role") === "status" && !mpInView(fresh[1])) toast(fresh[1]);
    else mpShow(fresh[1]);
  }
  // toast shows what was done, drawn above or below the screen, in #said: the
  // page stays where the person is. Its buttons keep what they take from the
  // parts around them (htmx reads hx-* from there).
  function toast(line) {
    var box = document.getElementById("said"), card = document.createElement("div");
    if (!box) { mpShow(line); return; }
    ["hx-target", "hx-swap", "hx-select", "hx-select-oob", "hx-include"].forEach(function (n) {
      var from = line.closest("[" + n + "]");
      if (!from) return;
      var v = from.getAttribute(n);
      if (v !== "this") card.setAttribute(n, v);
      else if (from.id) card.setAttribute(n, "#" + from.id);
    });
    card.className = "card mp-toast";
    var at = mpNoFocus() ? null : document.activeElement, top = at && at.getBoundingClientRect().top;
    card.appendChild(line); // what was under it moves up
    if (at && at.isConnected) scrollBy(0, at.getBoundingClientRect().top - top);
    var b = document.createElement("button");
    b.type = "button";
    b.className = "secondary";
    b.setAttribute("data-said-close", "");
    b.textContent = "Close";
    card.appendChild(b);
    box.replaceChildren(card);
    if (window.htmx) htmx.process(card);
  }
  document.addEventListener("htmx:oobAfterSwap", function () { back(false); });
  document.addEventListener("htmx:afterSwap", function () { back(false); });
  document.addEventListener("htmx:afterSettle", function () { back(true); bringAnswer(); requestAnimationFrame(function () { anchoring(true); }); });
})();

// A page that couldn't be built at once shows its frame (data-page-soon,
// soon.go): it asks for the page itself, which waits for the build under
// way, and shows it in place, as a link would.
mpInit(function (root) { mpEach(root, "[data-page-soon]", function (el) {
  var url = el.getAttribute("data-page-soon");
  function failed() {
    if (!el.isConnected) return;
    el.querySelectorAll("[data-loading], .ui-skeleton").forEach(function (x) { x.remove(); });
    el.querySelectorAll("[data-load-failed]").forEach(function (x) { x.hidden = false; });
  }
  function ask(left) {
    fetch(url, { headers: { "Mp-Page-Soon": "1" }, credentials: "same-origin" }).then(function (r) {
      if (r.status === 202) return left > 0 && el.isConnected ? ask(left - 1) : failed();
      return r.text().then(function (html) {
        if (!el.isConnected) return; // they went elsewhere meanwhile
        var doc = new DOMParser().parseFromString(html, "text/html");
        if (!doc.querySelector("main") || !window.htmx) { window.location.reload(); return; }
        if (r.redirected) history.replaceState(history.state, "", r.url + location.hash);
        document.title = doc.title;
        document.body.className = doc.body.className;
        mpHashOpened = null;
        htmx.swap(document.body, html, { swapStyle: "innerHTML" });
      });
    }).catch(failed);
  }
  ask(3);
}); });

// Where every box saves by itself ([data-autosave]: Team › How much › More
// limits), one save goes at a time and its answer draws the part again. A box
// changed meanwhile keeps what was typed and saves next: when it is left, or
// at once when it already was. While a question ("Looser:") waits for its
// answer it stays in its box and nothing more is sent.
(function () {
  var boxes = "[data-autosave] input:not([type=hidden])", left = [], back = [];
  function changed(b) { return b.type === "checkbox" ? b.checked !== b.defaultChecked : b.value !== b.defaultValue; }
  function send(b) {
    if (!b.isConnected || !changed(b) || !b.form.checkValidity() || document.querySelector("[data-autosave] .ui-looser")) return false;
    b.dispatchEvent(new Event("change", { bubbles: true }));
    return true;
  }
  document.addEventListener("htmx:beforeSwap", function (e) {
    var d = e.detail, sent = d && d.requestConfig && d.requestConfig.elt;
    left = [];
    if (!d || d.boosted || !d.shouldSwap || !d.target) return;
    d.target.querySelectorAll(boxes).forEach(function (b) {
      if (changed(b) && !(sent && sent.contains(b))) left.push({ name: b.name, value: b.value, checked: b.checked });
    });
  });
  document.addEventListener("htmx:afterSwap", function () {
    left.forEach(function (w) {
      document.querySelectorAll(boxes).forEach(function (b) {
        if (b.name !== w.name) return;
        b.value = w.value;
        b.checked = w.checked;
        back.push(b);
      });
    });
    left = [];
  });
  // Sent once htmx has set the new part up.
  document.addEventListener("htmx:afterSettle", function () {
    var kept = back, sent = false;
    back = [];
    kept.forEach(function (b) {
      if (b !== document.activeElement) sent = sent || send(b);
      else b.addEventListener("blur", function () { setTimeout(function () { send(b); }); }, { once: true });
    });
  });
})();

// A whole page came instead (a question of its own): it is shown whatever
// its code. Here, before the listener that copies the body's class.
document.addEventListener("htmx:beforeSwap", function (e) {
  var d = e.detail, x = d && d.xhr;
  if (!x || d.boosted || x.status < 400 || x.getResponseHeader("HX-Retarget") !== "body") return;
  d.shouldSwap = true;
  d.isError = false;
});

// A page swapped in whole (boosted) brings its own look: the Sign in and
// CLI pages are plain pages (<body class="plain">), the others aren't.
// htmx swaps only what is inside <body>, so its class is copied over.
// Only for a swap that happens: a refused one (an error said instead) has
// no afterSwap, so its class would land on the next, unrelated swap.
(function () {
  var next = null;
  document.addEventListener("htmx:beforeSwap", function (e) {
    var d = e.detail;
    next = null;
    if (!d || !d.boosted || !d.xhr || !d.shouldSwap) return;
    var body = /<body\b([^>]*)>/i.exec(d.xhr.responseText || "");
    if (!body) return;
    var c = /\bclass="([^"]*)"/i.exec(body[1]);
    next = c ? c[1] : "";
  });
  document.addEventListener("htmx:afterSwap", function () {
    if (next === null) return;
    document.body.className = next;
    next = null;
  });
})();

// A button that posts with htmx is disabled, and shown busy, until its
// answer comes, so a second tap doesn't post twice. Every hx-post gets it
// here, so no page has to add hx-disabled-elt. htmx swaps the answer in
// place without moving the page, so the scroll position is kept. Not a form
// that redraws itself as it changes (data-drop-late, above): what is on its
// way then is no press, and Save or a second + pressed meanwhile counts.
(function () {
  function buttons(el) {
    if (el.matches("button, input[type=submit]")) return [el];
    if (el.tagName !== "FORM") return [];
    var out = Array.prototype.slice.call(el.querySelectorAll("button, input[type=submit]"));
    if (el.id) out = out.concat(Array.prototype.slice.call(document.querySelectorAll('[form="' + el.id + '"]')));
    return out;
  }
  // beforeSend, not beforeRequest: a request another listener cancels
  // never ends, so its buttons would stay disabled.
  document.addEventListener("htmx:beforeSend", function (e) {
    var d = e.detail, el = d && d.elt;
    if (!el || !el.matches || !d.requestConfig || String(d.requestConfig.verb).toLowerCase() === "get") return;
    if (el.hasAttribute("data-drop-late")) return;
    var busy = buttons(el).filter(function (b) { return !b.disabled; });
    // A button that is disabled lets the focus go: it has it back with the
    // answer, or on the button drawn in its place (keep, above).
    el._mpAt = busy.indexOf(document.activeElement) >= 0 ? document.activeElement : null;
    busy.forEach(function (b) { b.disabled = true; b.setAttribute("aria-busy", "true"); });
    el._mpBusy = busy;
  });
  document.addEventListener("htmx:afterRequest", function (e) {
    var el = e.detail && e.detail.elt;
    if (!el || !el._mpBusy) return;
    el._mpBusy.forEach(function (b) { b.disabled = false; b.removeAttribute("aria-busy"); });
    if (el._mpAt && el._mpAt.isConnected && mpNoFocus()) el._mpAt.focus({ preventScroll: true });
    el._mpBusy = el._mpAt = null;
  });
})();

// A plain form marked data-once posts once: a second tap while it's on
// its way does nothing: its buttons are disabled, and the pressed one is
// shown busy (#3179). They're disabled just after the submit, so the button
// that sent it still counts in what's sent; coming back to the page (Back)
// turns them on again.
(function () {
  document.addEventListener("submit", function (e) {
    var f = e.target;
    if (!f || !f.matches || !f.matches("form[data-once]") || e.defaultPrevented) return;
    if (f._mpSent) { e.preventDefault(); return; }
    f._mpSent = true;
    setTimeout(function () {
      f._mpOff = Array.prototype.filter.call(f.querySelectorAll("button, input[type=submit]"), function (b) { return !b.disabled; });
      f._mpOff.forEach(function (b) {
        b.disabled = true;
        if (!e.submitter || b === e.submitter) b.setAttribute("aria-busy", "true");
      });
    }, 0);
  });
  window.addEventListener("pageshow", function () {
    Array.prototype.forEach.call(document.querySelectorAll("form[data-once]"), function (f) {
      if (!f._mpSent) return;
      f._mpSent = false;
      (f._mpOff || []).forEach(function (b) { b.disabled = false; b.removeAttribute("aria-busy"); });
    });
  });
})();

// Parts of a page that need script are set up when it loads and again
// when htmx swaps in new content (a page reached without a reload); each
// is set up once.
function mpInit(fn) {
  fn(document);
  document.addEventListener("htmx:load", function (e) { if (e.detail && e.detail.elt) fn(e.detail.elt); });
}
function mpEach(root, sel, fn) {
  var all = Array.prototype.slice.call(root.querySelectorAll ? root.querySelectorAll(sel) : []);
  if (root.matches && root.matches(sel)) all.unshift(root);
  var key = "_mp " + sel;
  all.forEach(function (el) {
    if (el[key]) return;
    el[key] = true;
    fn(el);
  });
}

// The guide's "Search this page": shows only the parts of the page that
// contain what's typed (a section whose heading matches shows whole).
mpInit(function (root) { mpEach(root, "#docs-find", function (input) {
  var body = document.getElementById("docs-body");
  if (!body) return;
  input.closest(".docs-find").hidden = false;
  var found = document.getElementById("docs-found");
  var blocks = "p, li, pre, blockquote, h3";
  input.addEventListener("input", function () {
    var q = input.value.trim().toLowerCase();
    var shown = 0;
    body.querySelectorAll("section").forEach(function (sec) {
      var head = sec.querySelector("h1, h2");
      var all = !q || (head && head.textContent.toLowerCase().indexOf(q) >= 0);
      var any = false;
      sec.querySelectorAll(blocks).forEach(function (el) {
        var hit = all || el.textContent.toLowerCase().indexOf(q) >= 0;
        el.hidden = !hit;
        if (hit && el.tagName !== "BLOCKQUOTE") any = true;
      });
      sec.querySelectorAll("ul, ol").forEach(function (l) { l.hidden = !all && !l.querySelector("li:not([hidden])"); });
      sec.querySelectorAll("blockquote").forEach(function (b) { if (b.querySelector("p:not([hidden])")) b.hidden = false; });
      sec.hidden = !(all || any);
      if (!sec.hidden && q) shown++;
    });
    found.textContent = !q ? "" : shown ? "" : "Nothing on this page matches. Try other words, or see all help pages.";
  });
}); });

// Pause: times picked are in the viewer's time zone, sent as
// minutes east of UTC (without this, the server reads them as UTC).
mpInit(function (root) { mpEach(root, "input[data-tz]", function (el) {
  el.value = String(-new Date().getTimezoneOffset());
}); });
// The date field shows only once a date is what ends the pause: picked from
// the banner's list, or from the choices of the panel Pause.
mpInit(function (root) { mpEach(root, "label[data-pause-date]", function (label) {
  var form = label.closest("form");
  if (!form || !form.elements.until) return;
  var show = function () { label.hidden = form.elements.until.value !== "date"; };
  form.addEventListener("change", show);
  show();
}); });

// The button of the panel Pause says what will happen: "Pause until Sat 9:00"
// (#1787). Its words follow the choice picked: the day and time it means, or
// its own words without "Until".
mpInit(function (root) { mpEach(root, "button[data-pause-button]", function (button) {
  var form = button.closest("form");
  if (!form) return;
  var say = function () {
    var on = form.querySelector("input[name=until]:checked, select[name=until]");
    if (!on) return;
    var label = on.closest("label"), line = label && label.querySelector(".choice-line"), title = label && label.querySelector(".choice-title");
    var text = line ? line.textContent : (title ? title.textContent : "").replace(/^Until /, "");
    var date = form.elements.date;
    if (on.value === "date" && date && date.value) text = date.value.replace("T", " ");
    button.textContent = "Pause until " + text;
  };
  form.addEventListener("change", say);
  say();
}); });

// Customize your rules: drag a rule onto another to move it there. It posts
// the move as Move up / Move down do (they work without script), so the
// page redraws with "Moved:" under "Before you save".
(function () {
  var from = null;
  function line(e) { return e.target.closest ? e.target.closest("li[data-line]") : null; }
  document.addEventListener("dragstart", function (e) {
    var li = line(e);
    if (!li) return;
    from = li.getAttribute("data-line");
    e.dataTransfer.effectAllowed = "move";
    e.dataTransfer.setData("text/plain", from);
  });
  document.addEventListener("dragover", function (e) {
    if (from && line(e)) e.preventDefault();
  });
  document.addEventListener("drop", function (e) {
    var li = line(e);
    if (!from || !li) return;
    e.preventDefault();
    var to = li.getAttribute("data-line"), form = document.getElementById("customize-form");
    var was = from;
    from = null;
    if (to === was || !form) return;
    var a = document.createElement("input");
    a.type = "hidden";
    a.name = "action";
    a.value = "move:" + was + ":" + to;
    form.appendChild(a);
    form.submit();
  });
  document.addEventListener("dragend", function () { from = null; });
  // A picker opens as a panel under its line, one at a time, without a
  // post (without script the button posts pick:<line>:<kind> instead).
  // open_pick goes with the next post, so a redraw keeps it open.
  document.addEventListener("click", function (e) {
    var b = e.target.closest ? e.target.closest("button[data-pick]") : null;
    var form = b && b.closest("#customize-form");
    if (!form) return;
    var panel = document.getElementById(b.getAttribute("aria-controls"));
    if (!panel) return;
    e.preventDefault();
    var open = panel.hidden;
    form.querySelectorAll("button[data-pick]").forEach(function (o) {
      var p = document.getElementById(o.getAttribute("aria-controls"));
      if (!p || o === b) return;
      // A picker with nothing picked yet stays open: it still needs a pick.
      if (p.querySelector("input:checked")) { p.hidden = true; o.setAttribute("aria-expanded", "false"); }
    });
    panel.hidden = !open;
    b.setAttribute("aria-expanded", open ? "true" : "false");
    form.querySelectorAll("li[data-line]").forEach(function (li) {
      li.classList.toggle("picking", !!li.querySelector(".picker-panel:not([hidden])"));
    });
    var keep = form.querySelector("input[name=open_pick]");
    if (keep) keep.value = open ? b.getAttribute("data-pick") : "";
    if (open) { var f = panel.querySelector("input, button"); if (f) f.focus(); }
  });
  // After a redraw, a question the page asks first ("Looser:", a problem)
  // takes the focus.
  document.addEventListener("htmx:afterSettle", function () { mpAsk(document.getElementById("customize")); });
})();

// Steppers (− value +, the "stepper" block): − and + step the box by its
// step, within its min and max, and tell the page as typing does (a
// "change", so Customize redraws its preview); at either end a button is
// marked aria-disabled and does nothing. Arrow keys step the box itself. A stepper that saves at once
// (Team › How much) posts its own forms instead and has no data-step.
(function () {
  function box(g) { return g && g.querySelector('input[type="number"]'); }
  function sync(g) {
    var b = box(g);
    if (!b) return;
    var v = parseFloat(b.value), lo = parseFloat(b.min), hi = parseFloat(b.max);
    g.querySelectorAll("[data-step]").forEach(function (s) {
      var down = s.getAttribute("data-step") === "-1";
      var end = !isNaN(v) && (down ? !isNaN(lo) && v <= lo : !isNaN(hi) && v >= hi);
      if (end) s.setAttribute("aria-disabled", "true"); else s.removeAttribute("aria-disabled");
    });
  }
  document.addEventListener("click", function (e) {
    var s = e.target.closest("[data-step]");
    if (!s) return;
    var g = s.closest(".stepper"), b = box(g);
    if (!b || b.disabled || b.readOnly || s.getAttribute("aria-disabled") === "true") return;
    var step = parseFloat(b.step) || 1, lo = parseFloat(b.min), hi = parseFloat(b.max);
    var v = parseFloat(b.value);
    if (isNaN(v)) v = isNaN(lo) ? 0 : lo;
    else v += step * Number(s.getAttribute("data-step"));
    if (!isNaN(lo)) v = Math.max(lo, v);
    if (!isNaN(hi)) v = Math.min(hi, v);
    var places = (String(step).split(".")[1] || "").length;
    b.value = String(Number(v.toFixed(places)));
    b.removeAttribute("aria-invalid");
    b.dispatchEvent(new Event("input", { bubbles: true }));
    b.dispatchEvent(new Event("change", { bubbles: true }));
    sync(g);
  });
  document.addEventListener("input", function (e) {
    var g = e.target.closest && e.target.closest(".stepper");
    if (g) sync(g);
  });
  // A stepper that saves at once also saves a typed number when it changes
  // (its form's hx-trigger "change"). An emptied box goes back to the saved
  // number and one out of range says why in place: neither posts. The small
  // forms of [data-autosave] do the same.
  document.addEventListener("change", function (e) {
    var b = e.target;
    if (!b.matches || !b.matches('.stepper form input[type="number"], [data-autosave] form input')) return;
    if (b.value.trim() === "") {
      b.value = b.defaultValue;
      var g = b.closest(".stepper");
      if (g) sync(g);
      e.stopPropagation();
    } else if (!b.form.checkValidity()) {
      b.form.reportValidity();
      e.stopPropagation();
    }
  }, true);
})();

// A link to #something opens every closed fold around it and scrolls to it,
// on a full load, on a page reached without a reload (htmx) and when only
// the #part of the address changes.
// Each address is opened once: a part of the page that refreshes later
// leaves the folds and the scroll position as the person has them.
var mpHashOpened = null, mpRowOpened = null;
function mpOpenHash() {
  var id = location.hash.slice(1);
  if (!id || mpHashOpened === location.href) return;
  try { id = decodeURIComponent(id); } catch (err) { return; }
  var el = document.getElementById(id);
  // A part of a page as it was before (Rules, Team): only the browser knows a link's
  // #part, and the page says where each is now. An address that opened a panel
  // itself stays.
  var moved = !el && document.querySelector("#panel[hidden]") && document.querySelector("div[data-parts]");
  if (moved && (moved = JSON.parse(moved.dataset.parts || "{}")) && Object.hasOwn(moved, id)) { location.replace(moved[id]); return; }
  if (!el) {
    // Not on the page yet: it may be inside a fold that fills when opened
    // (lazyfold). Opening those asks for their bodies, and htmx:load
    // comes back here once they are in.
    document.querySelectorAll("details[hx-trigger~='toggle']:not([open])").forEach(function (f) { f.open = true; });
    // Or it is in the panel of a row that says so (an old link to a part of
    // the Report): that opens it, once.
    var row = document.querySelector('a.mp-feature[data-parts~="' + CSS.escape(id) + '"]');
    if (row && window.htmx && mpRowOpened !== location.hash) { mpRowOpened = location.hash; window.htmx.process(row); row.click(); }
    return;
  }
  for (var d = el; d; d = d.parentElement) {
    if (d.tagName === "DETAILS" && !d.open) d.open = true;
  }
  el.scrollIntoView();
  mpHashOpened = location.href;
}
mpOpenHash();
// A form that posts as a whole page is answered with one the browser shows
// from its top: what it asks is often far below that.
if (!location.hash) mpAsk(document.getElementById("main"));
window.addEventListener("hashchange", mpOpenHash);
document.addEventListener("htmx:load", mpOpenHash);

// The invite page (data-invite): the link's token is after "#", which no
// server sees, so it is read here. Signed in, the page asks the People API
// what the link gives and names it ("Join acme as Member", how many
// repositories) before Join, which posts the token. A link that isn't
// open any more says so instead, with what to do. The token waits in this
// tab while they sign in.
mpInit(function (root) { mpEach(root, "[data-invite]", function (page) {
  var $ = function (id) { return document.getElementById(id); };
  var token = location.hash.slice(1), key = "mergepace-invite";
  try {
    if (token) { sessionStorage.setItem(key, token); history.replaceState(null, "", location.pathname); }
    else token = sessionStorage.getItem(key) || "";
  } catch (e) {}
  var fail = function (text) { $("invite-problem").textContent = text; $("invite-problem").hidden = false; };
  if (!$("invite-ask")) return;
  if (!token) { $("invite-none").hidden = false; return; }
  $("invite-ask").hidden = false;
  var join = $("invite-join");
  if (!join) return;
  var post = function (path) {
    return fetch(path, { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ token: token }), credentials: "same-origin" })
      .then(function (r) { return r.json().then(function (j) { return { ok: r.ok, status: r.status, j: j }; }); });
  };
  join.disabled = true;
  post("/api/v1/invites/preview")
    .then(function (x) {
      if (x.ok) {
        $("invite-what").textContent = x.j.join + ". The link works once.";
        $("invite-sees").textContent = x.j.sees;
        $("invite-sees").hidden = false;
      } else if (x.status === 404 || x.status === 410) {
        try { sessionStorage.removeItem(key); } catch (e) {}
        $("invite-ask").hidden = true;
        fail(x.j.detail);
        return;
      }
      join.disabled = false;
    })
    .catch(function () { join.disabled = false; });
  join.addEventListener("click", function () {
    join.disabled = true;
    post("/api/v1/invites/accept")
      .then(function (x) {
        if (!x.ok) { fail(x.j.detail || "Mergepace couldn't use this link. Ask for a new one."); join.disabled = false; return; }
        try { sessionStorage.removeItem(key); } catch (e) {}
        $("invite-ask").hidden = true;
        $("invite-done").textContent = "You joined " + ((x.j.level || {}).name || "it") + " as " + (x.j.role || "").charAt(0).toUpperCase() + (x.j.role || "").slice(1) + ".";
        $("invite-done").hidden = false;
      })
      .catch(function () { fail("Mergepace couldn't be reached. Try again in a minute."); join.disabled = false; });
  });
}); });

// Relative times ("33 minutes ago") stay current while a page is open: the
// server writes them as <time data-ago datetime="…"> (agoMark in server.go,
// the same words as setupcheck.Ago) and this redraws them every 30 seconds
// and when htmx swaps content in, so no page shows a frozen "33 min ago".
function mpAgoWords(ms) {
  var m = Math.floor(ms / 60000), h = Math.floor(ms / 3600000), d = Math.floor(ms / 86400000);
  if (m < 1) return "just now";
  if (m < 2) return "1 minute ago";
  if (m < 60) return m + " minutes ago";
  if (h < 2) return "1 hour ago";
  if (h < 24) return h + " hours ago";
  if (d < 2) return "1 day ago";
  return d + " days ago";
}
function mpRefreshAgo(root) {
  if (!root || !root.querySelectorAll) return;
  root.querySelectorAll("time[data-ago][datetime]").forEach(function (el) {
    var t = Date.parse(el.getAttribute("datetime"));
    if (!isNaN(t)) el.textContent = mpAgoWords(Math.max(0, Date.now() - t));
  });
}
document.addEventListener("htmx:load", function (e) { mpRefreshAgo(e.detail && e.detail.elt); });
mpRefreshAgo(document);
setInterval(function () { if (!document.hidden) mpRefreshAgo(document); }, 30000);
document.addEventListener("visibilitychange", function () { if (!document.hidden) mpRefreshAgo(document); });

// "Find" with nothing typed puts the person in the box, so the press has an
// answer; the list below shows everything meanwhile, as asked.
document.addEventListener("submit", function (e) {
  if (!e.target.matches || !e.target.matches("form[role=search]")) return;
  var box = e.target.querySelector("input[type=search]");
  if (box && !box.value.trim()) box.focus();
});

// A choice group that loads the page for its pick (Team's "How should
// agents start?"): <form data-autosubmit>. Without script, its button does.
document.addEventListener("change", function (e) {
  var f = e.target.closest && e.target.closest("form[data-autosubmit]");
  if (f && f.requestSubmit) f.requestSubmit();
});

// The browser names its time zone (cookie mp_zone), so the server draws
// hours on the person's own clock. A part that was drawn on another one (the
// first page ever opened, or after a trip: data-zone says which) is asked
// for again, once.
(function () {
  var zone = "";
  try { zone = Intl.DateTimeFormat().resolvedOptions().timeZone; } catch (err) {}
  if (!/^[\w+\/-]+$/.test(zone)) return;
  var known = ("; " + document.cookie + ";").indexOf("; mp_zone=" + zone + ";") >= 0;
  document.cookie = "mp_zone=" + zone + "; path=/; max-age=31536000; samesite=lax" + (location.protocol === "https:" ? "; secure" : "");
  // "Merged today" on Today and Work is this person's day.
  if (!known) window.addEventListener("load", function () {
    document.querySelectorAll("#junction, #work-board").forEach(function (el) { htmx.trigger(el, "mp:changed"); });
  });
  document.querySelectorAll("[data-zone]").forEach(function (part) {
    if (part.getAttribute("data-zone") === zone) return;
    var id = "#" + part.id;
    htmx.ajax("GET", location.pathname + location.search, { source: part, target: id, select: id, swap: "outerHTML" });
  });
})();

// Right now, the line to main (#190). The part swaps itself on the
// repository's events; this reads its summary (data-say) out from the page's
// one polite region (#junction-news), at most once a minute: a change inside
// the minute waits and only the newest is said.
(function () {
  var junctionSayEvery = 60000;
  var lastSaid = 0, said = null, wait = null;
  function say() {
    var news = document.getElementById("junction-news");
    var j = document.getElementById("junction");
    if (!news || !j) return;
    var text = j.getAttribute("data-say");
    if (!text || text === said) return;
    var left = lastSaid + junctionSayEvery - Date.now();
    if (left > 0) {
      clearTimeout(wait);
      wait = setTimeout(say, left);
      return;
    }
    lastSaid = Date.now();
    said = text;
    news.textContent = text;
  }
  document.addEventListener("htmx:afterSettle", function () { say(); });
  // The first summary is the page's own: it was there before anything changed.
  var j = document.getElementById("junction");
  if (j) said = j.getAttribute("data-say");
})();

// An error in this page's own scripts is reported once per page view to
// POST /client-error: the script's file name, its line and the error's type,
// nothing else (no message, address or stack). A script from a browser
// extension or another site is never reported.
(function () {
  var sent = false;
  var types = ["Error", "EvalError", "RangeError", "ReferenceError", "SyntaxError", "TypeError", "URIError"];
  function ownScript(src) {
    try {
      var u = new URL(src, location.href);
      if (u.origin !== location.origin || u.pathname.indexOf("/static/") !== 0) return "";
      return u.pathname.split("/").pop();
    } catch (_) { return ""; }
  }
  function report(script, line, type) {
    if (sent || !script) return;
    sent = true;
    var body = JSON.stringify({ script: script, line: line > 0 ? Math.floor(line) : 0, type: type });
    try {
      fetch("/client-error", { method: "POST", headers: { "Content-Type": "application/json" }, body: body, credentials: "same-origin", keepalive: true }).catch(function () {});
    } catch (_) {}
  }
  window.addEventListener("error", function (e) {
    var t = e.target;
    if (t && t !== window && t.tagName === "SCRIPT") { // a script the browser refused or couldn't load
      report(ownScript(t.src), 0, "ScriptLoad");
      return;
    }
    var type = e.error && e.error.name;
    report(ownScript(e.filename || ""), e.lineno, types.indexOf(type) >= 0 ? type : "Error");
  }, true);
})();

// The side panel (parts.html, "mp-panel"; docs/design/lean). A row asks for
// it with htmx and it takes the place of #panel. While it is open the page
// behind is inert, so the keyboard and a screen reader stay in it; Escape,
// Close and a press beside it close it, and the focus goes back to its row.
// It has an address (?open=<id>): opening one adds a step Back closes. A row
// whose panel can't be loaded opens the page with the panel in it instead.
(function () {
  var opener = null; // the row it opened from, by its ID (a save redraws it)
  var steps = 0;     // panel addresses this page added to the history
  var left = false;  // close went back over them itself
  var at = {};       // where each panel seen on this page is read from
  var asked = null;  // the link whose task's panel is on its way
  var beside = '.has-act > a[hx-target="#panel"]'; // a row's own button for a panel (Setup, on a workspace's Home)
  function panel() { return document.getElementById("panel"); }
  function openID() { var p = panel(); return p && !p.hidden ? p.getAttribute("data-panel") : ""; }
  function address(id) {
    var u = new URL(window.location.href);
    if (id) u.searchParams.set("open", id); else u.searchParams.delete("open");
    u.searchParams.delete("away"); // the old address of the panel Go away
    return u.pathname + u.search + u.hash;
  }
  // behind makes everything beside the panel inert, or live again. What a
  // press did (#said) stays live.
  function behind(inert) {
    var p = panel();
    Array.prototype.forEach.call(document.body.children, function (el) {
      if (el === p || el.id === "said" || el.tagName === "SCRIPT") return;
      if (inert) { if (!el.inert) { el.inert = true; el.setAttribute("data-behind", ""); } }
      else if (el.hasAttribute("data-behind")) { el.inert = false; el.removeAttribute("data-behind"); }
    });
    document.documentElement.classList.toggle("mp-panel-open", inert);
  }
  // A choice picked in the panel keeps the focus when the panel is drawn
  // again, so the arrow keys go on to the next one; what a pick changes below
  // (data-show) is brought into view without taking the focus.
  var picked = null;
  document.addEventListener("change", function (e) {
    var t = e.target, p = panel();
    picked = t && t.matches && t.matches("input[type=radio]") && p && p.contains(t) ? { name: t.name, value: t.value } : null;
  });
  function keepPick(p) {
    var k = picked, r;
    picked = null;
    if (k) r = Array.prototype.find.call(p.querySelectorAll("input[type=radio]"), function (el) { return el.name === k.name && el.value === k.value; });
    if (r) r.focus({ preventScroll: true });
    var s = p.querySelector("[data-show]");
    if (s) mpShow(s);
    return !!r;
  }
  function enter() {
    var p = panel();
    at[openID()] = p.getAttribute("data-self");
    behind(true);
    if (keepPick(p)) return;
    if (p.querySelector("[data-focus]")) { mpAsk(p); return; }
    if (p.contains(document.activeElement)) return;
    var h = p.querySelector("h2");
    if (h) h.focus({ preventScroll: true });
  }
  // An answer drawn inside the panel, over the button that was pressed.
  document.addEventListener("htmx:afterSettle", function (e) {
    var t = e.detail && e.detail.target;
    if (t && t.hasAttribute && t.hasAttribute("data-asks")) mpAsk(t);
  });
  // back is where the keyboard goes when it closes: what opened it, or the
  // link to the same task when a refresh drew it again meanwhile.
  function back() {
    if (!opener) return null;
    if (opener.isConnected) return opener;
    var again = opener.id && document.getElementById(opener.id);
    return again || document.querySelector('#main a[href="' + CSS.escape(opener.getAttribute("href") || "") + '"]');
  }
  // shut takes the panel away and gives the keyboard back to its row.
  function shut() {
    var p = panel();
    if (!p || p.hidden) return;
    if (window.htmx) window.htmx.trigger(p, "htmx:abort");
    if (window.htmx && p.hasAttribute("data-panel-loading") && opener) window.htmx.trigger(opener, "htmx:abort"); // its answer would open it again
    var empty = document.createElement("div");
    empty.id = "panel";
    empty.hidden = true;
    behind(false);
    p.replaceWith(empty);
    // Closed at a question: what became of what it asked about.
    var word = p.getAttribute("data-closed"), box = document.getElementById("said");
    if (word && box) {
      var note = document.createElement("p");
      note.className = "card";
      note.setAttribute("role", "status");
      note.textContent = word;
      box.replaceChildren(note);
    }
    var row = back();
    if (!row) { var main = document.getElementById("main"); if (main && !main.hasAttribute("tabindex")) main.setAttribute("tabindex", "-1"); row = main; }
    if (row) row.focus({ preventScroll: true });
    if (row && row !== document.getElementById("main")) mpShow(row);
    opener = null;
  }
  // close is shut by the person: the address loses the panel too.
  function close() {
    if (!openID()) return;
    if (steps > 0) { var n = steps; steps = 0; left = true; shut(); history.go(-n); return; }
    history.replaceState(history.state, "", address(""));
    shut();
  }
  // A link to a task or a pull request opens its panel, on the pages that say
  // so (tasksOpenOn): its own address answers htmx with the panel. A click
  // that asks for a new tab, and a browser without script, get the page.
  var task = /^\/r\/[^/]+\/[^/]+\/(pr\/\d+|task\/[^/]+)$/;
  document.addEventListener("click", function (e) {
    if (!window.htmx || e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    var a = e.target.closest && e.target.closest("a[href]");
    if (!a || a.target || a.hasAttribute("hx-get") || a.origin !== window.location.origin || a.search || !task.test(a.pathname)) return;
    if (!document.querySelector("main[data-task-panels]") || !a.closest("main, #panel")) return;
    e.preventDefault();
    e.stopPropagation(); // not htmx's boosted visit too
    if (!openID()) opener = a;
    asked = a;
    window.htmx.ajax("GET", a.pathname, { target: "#panel", swap: "outerHTML" }).catch(function () {}); // failed says it
  }, true);
  document.addEventListener("htmx:beforeRequest", function (e) {
    var el = e.detail && e.detail.elt;
    if (!el || !el.matches || !el.matches(".mp-feature, .panel-link, " + beside)) return;
    var p = panel();
    if (p && p.hasAttribute("data-panel-loading")) { e.preventDefault(); return; } // a press while it loads doesn't ask twice
    if (openID()) return;
    opener = el;
    loading(el);
  });
  // loading opens the panel at once with its row's title (or its button's words) and "Reading…", until
  // its own answer takes its place (a slow one never leaves the press blank).
  function loading(row) {
    var title = row.matches(beside) ? row : row.querySelector("strong"), p = panel();
    if (!title || !p || !row.matches(".mp-feature, " + beside)) return;
    var box = p; // filled in place: htmx swaps its answer over this very element
    box.hidden = false;
    box.className = "mp-panel";
    box.setAttribute("data-panel-loading", "");
    box.setAttribute("data-panel", row.id || "loading");
    box.innerHTML = '<section class="mp-panel-box" role="dialog" aria-modal="true" aria-labelledby="loading-panel-title" aria-busy="true"><header class="mp-panel-head"><h2 id="loading-panel-title" tabindex="-1"></h2><a class="button" href="#" data-panel-close>Close</a></header><p class="hint" role="status">Reading…</p></section>';
    box.querySelector("h2").textContent = title.textContent;
    behind(true);
    box.querySelector("h2").focus({ preventScroll: true });
  }
  document.addEventListener("htmx:afterSwap", function (e) {
    var t = e.detail && e.detail.target;
    if (!t || t.id !== "panel") return;
    asked = null;
    var id = openID();
    if (!id) return;
    if (new URL(window.location.href).searchParams.get("open") !== id) {
      steps++;
      history.pushState({ mpPanel: id, steps: steps }, "", address(id));
    }
    enter();
  });
  // Back and Forward move between the page and its panel without a reload.
  // Heard before htmx's own, which would load the page again.
  window.addEventListener("popstate", function (e) {
    if (left) { left = false; e.stopImmediatePropagation(); return; }
    // Back while a panel is still loading: it had no address step yet, so the
    // browser has left the page for the one before. Take the request back and
    // shut the panel; htmx's own handler goes on to show that page.
    var wait = panel();
    if (wait && wait.hasAttribute("data-panel-loading")) { steps = 0; shut(); return; }
    var id = new URL(window.location.href).searchParams.get("open") || "", open = openID();
    if (id === open) { if (open) e.stopImmediatePropagation(); return; }
    if (!open && !at[id]) return; // no panel's step: htmx's own
    e.stopImmediatePropagation();
    if (!id) { steps = 0; shut(); return; }
    steps = (e.state && e.state.steps) || 0; // how many are behind this one, going back or forward
    if (at[id] && window.htmx) window.htmx.ajax("GET", at[id], { target: "#panel", swap: "outerHTML" });
    else window.location.reload();
  }, true);
  document.addEventListener("click", function (e) {
    var p = panel();
    if (!p || p.hidden || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey) return;
    var link = e.target.closest && e.target.closest("[data-panel-close]");
    if (link && p.contains(link)) { e.preventDefault(); close(); return; }
    if (e.target === p) close(); // beside the box
  });
  document.addEventListener("keydown", function (e) {
    var p = panel();
    if (!p || p.hidden) return;
    if (e.key === "Escape") { e.preventDefault(); close(); return; }
    if (e.key !== "Tab") return;
    var stops = Array.prototype.filter.call(p.querySelectorAll("a[href], button, input:not([type=hidden]), textarea, select, summary"), function (el) {
      return !el.matches(":disabled") && el.checkVisibility() && (el.type !== "radio" || el.checked || !p.querySelector('input[name="' + CSS.escape(el.name) + '"]:checked'));
    });
    if (!stops.length) { e.preventDefault(); return; }
    var first = stops[0], last = stops[stops.length - 1], now = document.activeElement;
    if (e.shiftKey && (now === first || !stops.includes(now))) {
      e.preventDefault();
      // From a heading that took the focus: the nearest stop before it.
      var before = now !== first && p.contains(now) ? stops.filter(function (s) { return now.compareDocumentPosition(s) & 2; }).pop() : null;
      (before || last).focus();
    }
    // Forward from the last stop, or from a notice with no stop after it.
    else if (!e.shiftKey && (!p.contains(now) || !(now.compareDocumentPosition(last) & 4))) { e.preventDefault(); first.focus(); }
  });
  // The request for a panel failed: the page with the panel in it says what is
  // wrong, or works.
  function failed(e) {
    var el = e.detail && e.detail.elt, t = e.detail && e.detail.target;
    if (el && el.matches && el.matches("a.mp-feature, a.panel-link, #panel a[hx-get], " + beside)) window.location.assign(el.href);
    else if (asked && t && t.id === "panel") window.location.assign(asked.href);
  }
  ["htmx:responseError", "htmx:sendError", "htmx:timeout"].forEach(function (name) { document.addEventListener(name, failed); });
  // Nothing is behind a panel any more once a whole page came instead.
  document.addEventListener("htmx:afterSwap", function (e) {
    if (!e.detail || e.detail.target !== document.body) return;
    steps = 0; at = {}; opener = null;
    if (openID()) enter(); else behind(false);
  });
  // A page that opened with a panel in it.
  // Its address is the panel's own name for it, as when a link opened it, on
  // the page Close goes to: a panel's own address can draw that page too.
  function drawn() {
    var shutTo = panel().querySelector("[data-panel-close]");
    if (shutTo && shutTo.origin === window.location.origin && shutTo.pathname !== window.location.pathname) {
      var u = new URL(shutTo.href);
      u.searchParams.set("open", openID());
      history.replaceState(history.state, "", u.pathname + u.search + window.location.hash);
    }
    if (new URL(window.location.href).searchParams.get("open") !== openID()) history.replaceState(history.state, "", address(openID()));
    enter();
  }
  if (openID()) drawn();
  document.addEventListener("htmx:afterSettle", function (e) {
    if (e.detail && e.detail.boosted) { steps = 0; at = {}; opener = asked = null; if (openID()) drawn(); else behind(false); }
  });
})();

// A rule that is only told keeps no files: the add-rule panel hides "Only for
// these files" (applies_to) while "No, only tell them" (check=no) is picked,
// and shows it again for "Yes". A hidden field is disabled, so it sends nothing.
(function () {
  function sync(root) {
    (root.querySelectorAll ? root : document).querySelectorAll(".mp-panel-form").forEach(function (f) {
      var pick = f.querySelector("input[type=radio][name=check]:checked");
      var box = f.querySelector("input[name=applies_to]:not([type=hidden])");
      var field = box && box.closest(".mp-panel-field");
      if (!pick || !field) return;
      var told = pick.value === "no";
      field.hidden = told;
      box.disabled = told;
    });
  }
  document.addEventListener("change", function (e) {
    if (e.target.matches && e.target.matches("input[type=radio][name=check]")) sync(document);
  });
  document.addEventListener("htmx:afterSettle", function () { sync(document); });
  document.addEventListener("DOMContentLoaded", function () { sync(document); });
})();
