"use strict";
const $ = (s) => document.querySelector(s);
const esc = (v) =>
  String(v ?? "").replace(
    /[&<>"']/g,
    (c) =>
      ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" })[
        c
      ],
  );
const safeURL = (v) => {
  try {
    const u = new URL(v, location.origin);
    return ["http:", "https:"].includes(u.protocol) ? u.href : "#";
  } catch {
    return "#";
  }
};
const clock = (n) => {
  n = Math.max(0, Math.floor(Number(n) || 0));
  return (
    (n >= 3600 ? Math.floor(n / 3600) + ":" : "") +
    String(Math.floor(n / 60) % 60).padStart(2, "0") +
    ":" +
    String(n % 60).padStart(2, "0")
  );
};
const count = (n) =>
  n == null
    ? "—"
    : new Intl.NumberFormat("zh-TW", {
        notation: "compact",
        maximumFractionDigits: 1,
      }).format(n);
const statusLabels = {
  queued: "等待節點",
  running: "分析中",
  complete: "已完成",
  failed: "失敗",
  expired: "租約到期",
  cancelled: "已取消",
  interrupted: "已中止",
};
const status = (s) =>
  `<span class="status ${esc(s)}">${esc(statusLabels[s] || s)}</span>`;
let identity = { authenticated: false, can_write: false },
  generation = 0,
  currentVideo = null,
  currentTab = "summary",
  visible = 24,
  videoRows = [],
  terms = [],
  ytPlayer = null;
async function api(path, options = {}) {
  const headers = {
    ...(options.body ? { "Content-Type": "application/json" } : {}),
    ...(options.method && options.method !== "GET"
      ? { "X-CSRF-Token": identity.csrf_token }
      : {}),
    ...options.headers,
  };
  const response = await fetch(path, {
    ...options,
    headers,
    credentials: "same-origin",
  });
  if (response.status === 204) return null;
  const data = await response.json();
  if (!response.ok) throw new Error(data.detail || "暫時無法讀取資料");
  return data;
}
function notice(message, error = false) {
  $("#notice").textContent = message;
  $("#notice").className = error ? "error" : "";
}
function heading(label, title, description, extra = "") {
  return `<header class="page-head"><div><p class="eyebrow">${label}</p><h1>${title}</h1><p class="intro">${description}</p></div>${extra}</header>`;
}
function cover(v) {
  const file = v.cover?.file;
  return file && /^assets\/covers\/[A-Za-z0-9_.-]+\.jpg$/.test(file)
    ? "/" + file
    : `https://i.ytimg.com/vi/${encodeURIComponent(v.id)}/hqdefault.jpg`;
}
function videoLink(v) {
  return v.slug
    ? `/interviews/${encodeURIComponent(v.slug)}/`
    : `/#video/${encodeURIComponent(v.id)}`;
}
function card(v) {
  return `<article class="card"><a href="${videoLink(v)}"><img class="cover" src="${esc(cover(v))}" alt="${esc(v.title)}" loading="lazy"><div class="card-content"><div class="meta"><span class="date">${esc(v.date || "等待取得日期")}</span><span>${esc(v.category || "待分析")}</span>${v.status !== "complete" ? status(v.status) : ""}</div><h2>${esc(v.title)}</h2><p class="lead">${esc(v.article?.lead || v.stage || "等待可用分析節點")}</p><div class="meta"><span>${esc(v.channel || "YouTube")}</span><span>${count(v.statistics?.views)} 次觀看</span><span>${v.duration ? clock(v.duration) : ""}</span></div><div class="tags">${(
    v.keywords || []
  )
    .slice(0, 4)
    .map((k) => `<span class="tag">${esc(k)}</span>`)
    .join(
      "",
    )}</div>${v.status === "running" ? `<progress max="100" value="${Number(v.progress) || 0}"></progress>` : ""}</div></a></article>`;
}
function formData(form) {
  return Object.fromEntries(new FormData(form));
}
async function action(button, fn) {
  button.disabled = true;
  try {
    await fn();
  } catch (e) {
    notice(e.message, true);
  } finally {
    button.disabled = false;
  }
}
async function render() {
  filterGeneration++;
  const token = ++generation;
  notice("");
  currentVideo = null;
  ytPlayer = null;
  const hash = location.hash.slice(1) || "";
  const [route, raw] = hash.split("?");
  const page =
    location.pathname === "/english-press/"
      ? "press"
      : route.split("/")[0] || "videos";
  document.querySelectorAll("[data-route]").forEach((a) => {
    a.classList.toggle("active", a.dataset.route === page);
    if (a.dataset.route === page) a.setAttribute("aria-current", "page");
    else a.removeAttribute("aria-current");
  });
  $("#view").innerHTML = '<p class="empty">正在讀取資料…</p>';
  try {
    if (["channels", "nodes", "runs"].includes(page) && !identity.can_write) {
      $("#view").innerHTML =
        heading("CONTENT MANAGEMENT", "內容管理", "此頁限管理員使用。") +
        '<p class="empty">請以具管理權限的 Google 帳號登入。</p>';
      return;
    }
    const pathMatch = location.pathname.match(/^\/interviews\/([^/]+)\/?$/);
    if (page === "video" || pathMatch) {
      const id = pathMatch
        ? decodeURIComponent(pathMatch[1])
        : decodeURIComponent(route.slice(6));
      const v = await api("/api/videos/" + encodeURIComponent(id));
      if (token !== generation) return;
      detail(v, new URLSearchParams(raw || location.search.slice(1)));
      return;
    }
    if (page === "archive") {
      await archive(token);
      return;
    }
    if (page === "knowledge") {
      await knowledge(route, token);
      return;
    }
    if (page === "press") {
      await press(token);
      return;
    }
    if (page === "channels") {
      await channels(token);
      return;
    }
    if (page === "nodes") {
      await nodes(token);
      return;
    }
    if (page === "runs") {
      await runs(token);
      return;
    }
    const params = new URLSearchParams(raw || location.search.slice(1));
    const data = await api("/api/videos");
    if (token !== generation) return;
    videoRows = data.videos;
    visible = 24;
    $("#view").innerHTML =
      heading(
        "CONVERSATIONS / SOURCES",
        "從一場對話，認識沈伯洋。",
        "閱讀摘要、對照逐字稿，回到每一句話的來源。專訪、活動、剪輯與音樂作品皆依影片分別收錄。",
        `<span class="count">${data.total} 部影片持續被看見</span>`,
      ) +
      (identity.can_write
        ? `<div class="stats">${["complete", "queued", "running", "failed"].map((s) => `<div><strong>${videoRows.filter((v) => v.status === s).length}</strong>${statusLabels[s]}</div>`).join("")}</div><form id="add-video" class="panel actions"><label style="flex:1">新增影片<input name="url" placeholder="YouTube 網址或影片 ID" required></label><button>加入分析佇列</button></form>`
        : "") +
      `<form id="filters" class="filters"><input type="search" name="q" placeholder="搜尋標題、頻道或逐字稿" aria-label="搜尋影片" value="${esc(params.get("q") || "")}"><select name="category" aria-label="分類"><option value="">所有分類</option>${data.categories.map((c) => `<option${params.get("category") === c ? " selected" : ""}>${esc(c)}</option>`).join("")}</select><select name="sort" aria-label="排序"><option value="newest">最新優先</option><option value="oldest">最早優先</option><option value="views">最多觀看</option><option value="comments">最多留言</option></select><select name="status" aria-label="分析狀態"><option value="">所有狀態</option>${Object.entries(
        statusLabels,
      )
        .slice(0, 4)
        .map(([v, k]) => `<option value="${v}">${k}</option>`)
        .join(
          "",
        )}</select><select name="format" aria-label="影片形式"><option value="">所有形式</option><option>車掃</option></select><input type="hidden" name="keyword" value="${esc(params.get("keyword") || "")}"></form><div id="result-line" class="result-line"></div><div id="cards" class="grid"></div><button id="more" class="load-more secondary">載入更多影片</button>`;
    ["sort", "status", "format"].forEach((k) => {
      const val = params.get(k);
      if (val) $(`#filters [name=${k}]`).value = val;
    });
    const filters = $("#filters");
    let filterTimer;
    filters.oninput = () => {
      clearTimeout(filterTimer);
      filterTimer = setTimeout(
        () => filterVideos().catch((e) => notice(e.message, true)),
        220,
      );
    };
    filters.onsubmit = (e) => {
      e.preventDefault();
      filterVideos();
    };
    $("#more").onclick = () => {
      visible += 24;
      filterVideos(false);
    };
    if ($("#add-video"))
      $("#add-video").onsubmit = (e) => {
        e.preventDefault();
        action(e.submitter, async () => {
          const v = await api("/api/videos", {
            method: "POST",
            body: JSON.stringify(formData(e.target)),
          });
          location.href = "/#video/" + v.id;
        });
      };
    await filterVideos();
  } catch (e) {
    if (token === generation) {
      $("#view").innerHTML = '<p class="empty">' + esc(e.message) + "</p>";
      notice(e.message, true);
    }
  }
}
let filterGeneration = 0;
async function filterVideos(reset = true) {
  if (!$("#filters")) return;
  if (reset) visible = 24;
  const g = ++filterGeneration;
  const params = new URLSearchParams(new FormData($("#filters")));
  const data = await api("/api/videos?" + params);
  if (g !== filterGeneration || !$("#cards")) return;
  videoRows = data.videos;
  $("#cards").innerHTML = videoRows.length
    ? videoRows.slice(0, visible).map(card).join("")
    : '<p class="empty">找不到符合條件的影片，請調整搜尋或分類。</p>';
  $("#result-line").textContent =
    `${data.total} 部符合條件的影片${params.get("keyword") ? " · 主題：" + params.get("keyword") : ""}`;
  $("#more").hidden = visible >= data.total;
  history.replaceState(null, "", "/#videos?" + params);
}
function detail(v, params) {
  currentVideo = v;
  currentTab = params.get("tab") || "summary";
  if (
    (currentTab === "runs" && !identity.can_write) ||
    (currentTab === "files" && !identity.authenticated)
  )
    currentTab = "summary";
  document.title = v.title + "｜PUMA TALKS";
  const t = Math.max(0, Number(params.get("t")) || 0);
  $("#view").innerHTML =
    heading(
      "BACK TO THE SOURCE",
      esc(v.title),
      `${esc(v.channel || "YouTube")} · ${esc(v.date || "日期尚未取得")} · ${clock(v.duration)} · ${status(v.status)}`,
    ) +
    `<div class="detail-grid"><div><div class="player-shell"><iframe id="player" title="${esc(v.title)}" src="https://www.youtube.com/embed/${encodeURIComponent(v.id)}?enablejsapi=1&origin=${encodeURIComponent(location.origin)}&start=${Math.floor(t)}" allow="accelerometer; autoplay; clipboard-write; encrypted-media; gyroscope; picture-in-picture" allowfullscreen></iframe></div><div class="source-strip">${esc(v.article?.sourceScopeNote || v.sourceScopeNote || v.description || "AI 整理內容，請搭配原片核對。")}<p><a href="https://www.youtube.com/watch?v=${encodeURIComponent(v.id)}" target="_blank" rel="noopener">觀看完整原片 ↗</a>　<a href="https://github.com/rickhw/puma-talk/tree/main/data/${encodeURIComponent(v.slug || "")}" target="_blank" rel="noopener">檢視來源／建議修正 ↗</a></p></div><div class="tags">${(v.keywords || []).map((k) => `<a class="tag" href="/#knowledge/${encodeURIComponent(k)}">${esc(k)}</a>`).join("")}</div><div class="actions" style="margin-top:20px"><button class="secondary" id="share">複製摘要與連結</button>${identity.can_write && v.status === "failed" ? '<button id="retry">重新分析</button>' : ""}</div><div id="job-status" aria-live="polite">${v.status !== "complete" ? `<p>${esc(v.stage)}</p>${v.error ? "<p>" + esc(v.error) + "</p>" : ""}<progress max="100" value="${Number(v.progress) || 0}"></progress>` : ""}</div></div><div><div class="tabs" role="tablist" aria-label="影片內容">${[["summary", v.contentType === "music" ? "作品資訊" : "摘要與重點"], ["transcript", "逐字稿"], ...(identity.authenticated ? [["files", "原始檔案"]] : []), ...(identity.can_write ? [["runs", "分析履歷"]] : [])].map(([k, label]) => `<button role="tab" data-tab="${k}" aria-selected="${k === currentTab}">${label}</button>`).join("")}</div><section id="detail-content" class="panel" role="tabpanel"></section></div></div>`;
  document.querySelectorAll("[data-tab]").forEach(
    (b) =>
      (b.onclick = () => {
        currentTab = b.dataset.tab;
        document
          .querySelectorAll("[data-tab]")
          .forEach((x) => x.setAttribute("aria-selected", String(x === b)));
        showTab();
        const url = new URL(location.href);
        if (url.pathname.startsWith("/interviews/"))
          url.searchParams.set("tab", currentTab);
        else url.hash = "video/" + v.id + "?tab=" + currentTab;
        history.replaceState(null, "", url);
      }),
  );
  showTab();
  $("#share").onclick = (e) =>
    action(e.currentTarget, async () => {
      await navigator.clipboard.writeText(
        [
          v.title,
          v.article?.lead,
          ...(v.article?.highlights || []).map((h) => "・" + h.title),
          location.origin + videoLink(v),
        ]
          .filter(Boolean)
          .join("\n\n"),
      );
      notice("已複製摘要與連結。");
    });
  if ($("#retry"))
    $("#retry").onclick = (e) =>
      action(e.currentTarget, async () => {
        await api("/api/videos/" + v.id + "/retry", { method: "POST" });
        notice("已加入重新分析佇列。");
      });
  if (window.YT?.Player) attachPlayer();
  else if (!$("#youtube-api")) {
    const script = document.createElement("script");
    script.id = "youtube-api";
    script.src = "https://www.youtube.com/iframe_api";
    document.head.append(script);
  }
}
window.onYouTubeIframeAPIReady = () => attachPlayer();
function attachPlayer() {
  if ($("#player") && window.YT?.Player) ytPlayer = new YT.Player("player");
}
function seek(t) {
  if (ytPlayer?.seekTo) {
    ytPlayer.seekTo(Number(t), true);
    ytPlayer.playVideo();
  } else
    $("#player")?.contentWindow.postMessage(
      JSON.stringify({
        event: "command",
        func: "seekTo",
        args: [Number(t), true],
      }),
      "https://www.youtube.com",
    );
  const u = new URL(location.href);
  if (u.pathname.startsWith("/interviews/")) u.searchParams.set("t", t);
  else u.hash = "video/" + currentVideo.id + "?tab=" + currentTab + "&t=" + t;
  history.replaceState(null, "", u);
}
function bindSeeks() {
  document
    .querySelectorAll("[data-seek]")
    .forEach((b) => (b.onclick = () => seek(b.dataset.seek)));
}
function showTab() {
  const v = currentVideo,
    el = $("#detail-content");
  if (!v || !el) return;
  if (currentTab === "transcript") {
    el.innerHTML = `<div class="transcript-tools"><input type="search" id="transcript-search" aria-label="搜尋本篇逐字稿" placeholder="搜尋這篇逐字稿"></div><p class="muted">我們使用 AI 技術校對，請搭配原片核對說話者與辨識不清處。</p><div class="cues" id="cues"></div>`;
    const draw = () => {
      const q = $("#transcript-search").value;
      const cues = (v.transcript || []).filter((c) => !q || c.text.includes(q));
      $("#cues").innerHTML = cues.length
        ? cues
            .map(
              (c) =>
                `<div class="cue"><button class="time" data-seek="${Number(c.start)}" aria-label="跳轉至 ${clock(c.start)}">${clock(c.start)}</button><div><p>${esc(c.text)}</p><button class="time" data-clip="${Number(c.start)}">複製片段連結</button></div></div>`,
            )
            .join("")
        : "<p>這個範圍沒有逐字稿；音樂作品請閱讀作品資訊。</p>";
      bindSeeks();
      document.querySelectorAll("[data-clip]").forEach(
        (b) =>
          (b.onclick = () =>
            action(b, async () => {
              await navigator.clipboard.writeText(
                location.origin +
                  videoLink(v) +
                  (v.slug ? "?t=" : "?t=") +
                  b.dataset.clip,
              );
              notice("已複製片段連結。");
            })),
      );
    };
    $("#transcript-search").oninput = draw;
    draw();
    return;
  }
  if (currentTab === "files") {
    el.innerHTML =
      (v.files || [])
        .map(
          (f) =>
            `<div class="data-row"><a href="/api/videos/${encodeURIComponent(v.id)}/files/${f.path.split("/").map(encodeURIComponent).join("/")}">${esc(f.path)}</a><small>${count(f.bytes)} bytes</small></div>`,
        )
        .join("") || "<p>此影片沒有可下載的原始檔案。</p>";
    return;
  }
  if (currentTab === "runs") {
    el.innerHTML = runHTML(v.runs || []);
    return;
  }
  const a = v.article || {};
  el.innerHTML = `<p>${esc(a.lead || v.stage || "等待分析")}</p>${(a.highlights || []).map((h) => `<article class="highlight"><h3>${esc(h.title)}</h3><p>${esc(h.text)}</p>${h.evidence ? `<blockquote>${esc(h.evidence)}</blockquote>` : ""}${h.start != null ? `<button class="time" data-seek="${Number(h.start)}">${clock(h.start)} 回看原片 ↗</button>` : ""}</article>`).join("")}${a.conclusion ? `<p>${esc(a.conclusion)}</p>` : ""}<p class="muted" style="font-size:11px">來源：${esc(a.provenance?.model || "既有作品資訊")} · ${v.review?.humanReviewed ? "已記錄人工覆核" : "AI 整理，未完成全篇人工覆核"}</p>`;
  bindSeeks();
}
async function knowledge(route, token) {
  const data = await api("/api/terms");
  if (token !== generation) return;
  terms = data.terms;
  const key = decodeURIComponent(route.slice("knowledge/".length));
  if (route.startsWith("knowledge/")) {
    const term = terms.find((t) => t.key === key);
    $("#view").innerHTML =
      heading(
        "TOPIC / SOURCES",
        esc(key),
        "這是文章主題索引；每筆紀錄連回原片，摘要中有對應引證時一併提供。",
      ) +
      (term
        ? term.mentions
            .map(
              (v) =>
                `<article class="panel"><p class="eyebrow">${esc(v.category)}</p><h2><a href="${videoLink(v)}">${esc(v.title)}</a></h2><p>${esc(v.lead)}</p>${(v.evidence || []).map((e) => `<blockquote>${esc(e.evidence)} <a href="${videoLink(v)}?t=${Number(e.start)}">${clock(e.start)} ↗</a></blockquote>`).join("")}</article>`,
            )
            .join("")
        : '<p class="empty">找不到這個主題。</p>');
    return;
  }
  $("#view").innerHTML =
    heading(
      "TOPICS ACROSS CONVERSATIONS",
      "沿著主題，找到相關對話。",
      "從文章支持的關鍵字探索跨影片內容。數字為含有這個主題的影片數，同片重複只計一次。",
    ) +
    '<div class="filters"><input id="topic-search" type="search" aria-label="搜尋主題" placeholder="搜尋主題，如：民主、國防預算、閱讀"></div><div id="topics" class="topic-grid"></div>';
  const draw = () => {
    const q = $("#topic-search").value.trim().toLowerCase();
    $("#topics").innerHTML =
      terms
        .filter((t) => t.name.toLowerCase().includes(q))
        .map(
          (t) =>
            `<a class="topic" href="/#knowledge/${encodeURIComponent(t.key)}">${esc(t.name)}<span>${t.count}</span></a>`,
        )
        .join("") || '<p class="empty">尚無符合的主題。</p>';
  };
  $("#topic-search").oninput = draw;
  draw();
}
async function press(token) {
  const data = await api("/api/press");
  if (token !== generation) return;
  const reports = data.reports || [];
  const publishers = [...new Set(reports.map((r) => r.publisher))];
  $("#view").innerHTML =
    heading(
      "PUMA IN THE ENGLISH PRESS",
      "從世界的提問，看見更多面向。",
      esc(data.scopeNote || "英文報導選錄；完整原文與著作權屬原媒體。"),
    ) +
    `<form id="press-filters" class="filters"><input type="search" name="q" placeholder="搜尋中英文標題、媒體或主題" aria-label="搜尋英文報導"><select name="publisher" aria-label="媒體"><option value="">所有媒體</option>${publishers.map((p) => `<option>${esc(p)}</option>`).join("")}</select><select name="type" aria-label="報導類型"><option value="">所有類型</option>${[...new Set(reports.map((r) => r.type))].map((p) => `<option>${esc(p)}</option>`).join("")}</select></form><div id="press-list"></div>`;
  const draw = () => {
    const f = formData($("#press-filters"));
    $("#press-list").innerHTML =
      reports
        .filter(
          (r) =>
            (!f.q ||
              JSON.stringify(r).toLowerCase().includes(f.q.toLowerCase())) &&
            (!f.publisher || r.publisher === f.publisher) &&
            (!f.type || r.type === f.type),
        )
        .map(
          (r) =>
            `<article class="panel press"><div class="meta"><span>${esc(r.publisher)}</span><span class="date">${esc(r.publishedOn)}</span><span>${esc(r.type)}</span></div><h2>${esc(r.titleZh)}</h2><p class="english">${esc(r.title)}</p><p>${esc(r.summaryZh || r.summary || "")}</p><div class="tags">${(r.topics || []).map((k) => `<span class="tag">${esc(k)}</span>`).join("")}</div><p><a href="${esc(safeURL(r.url))}" target="_blank" rel="noopener">閱讀原文 ↗</a></p></article>`,
        )
        .join("") || '<p class="empty">找不到符合條件的報導。</p>';
  };
  $("#press-filters").oninput = draw;
  $("#press-filters").onsubmit = (e) => e.preventDefault();
  draw();
}
function runHTML(rows) {
  return rows.length
    ? rows
        .map(
          (v) =>
            `<article class="data-row"><div>${status(v.status)} <a href="/#video/${encodeURIComponent(v.video_id)}">${esc(v.video_id)}</a><p class="meta">${esc(v.started_at)} · ${esc(v.node_id)}</p><p class="meta">文字模型 ${esc(v.model || "尚未回報")} · 語音模型 ${esc(v.asr_model || "尚未回報")}</p>${v.error ? `<p>${esc(v.error)}</p>` : ""}</div><div><small>節點耗時 ${v.elapsed_seconds == null ? "—" : Number(v.elapsed_seconds).toFixed(1) + " 秒"}</small><p class="meta">${esc(v.prompt_version || "—")}</p></div></article>`,
        )
        .join("")
    : '<p class="muted">尚無節點執行紀錄。舊資料的模型來源保留於各篇摘要，沒有追補不存在的耗時。</p>';
}
async function runs(token) {
  const data = await api("/api/runs");
  if (token !== generation) return;
  $("#view").innerHTML =
    heading(
      "ANALYSIS HISTORY",
      "每次處理，都留下依據。",
      "查看節點、模型、執行狀態及耗時。分析失敗後，可回影片頁重試。",
    ) + `<section class="panel">${runHTML(data.runs)}</section>`;
}
async function channels(token) {
  const [data, history] = await Promise.all([
    api("/api/channels"),
    api("/api/channels/scans/history"),
  ]);
  if (token !== generation) return;
  $("#view").innerHTML =
    heading(
      "SOURCES / SCHEDULES",
      "讓新的對話，進入資料庫。",
      "設定來源頻道與掃描時間；已存在的影片會自動略過。停機後僅補掃一次。",
    ) +
    `<form id="channel-form" class="panel form-grid"><label class="full">YouTube 頻道網址<input name="url" required placeholder="https://www.youtube.com/@channel"></label><label>顯示名稱<input name="name" required></label><label>搜尋關鍵字（任一符合）<input name="keywords" value="沈伯洋,Puma Shen" required></label><label>時區<input name="timezone" value="Asia/Taipei" required></label><label>每日時段（逗號分隔）<input name="times" value="06:00" required></label><label>星期（0 日、1 一…6 六）<input name="weekdays" value="0,1,2,3,4,5,6" required></label><label>回溯天數<input name="lookback_days" type="number" min="1" max="365" value="7" required></label><label>每次最多收錄<input name="scan_limit" type="number" min="1" max="100" value="20" required></label><input type="hidden" name="id"><div class="actions full"><button>儲存頻道</button><button type="reset" class="secondary">清空表單</button></div></form><section class="panel">${data.channels.length ? data.channels.map((c) => `<div class="data-row"><div><strong>${esc(c.name)}</strong><p class="meta">${esc(c.times.join("、"))} · ${esc(c.timezone)} · ${c.enabled ? "已啟用" : "已停用"}</p><small>下次 ${esc(c.next_scan)}</small></div><div class="actions"><button data-scan="${c.id}">立即掃描</button><button class="secondary" data-edit="${c.id}">編輯</button><button class="secondary" data-toggle="${c.id}">${c.enabled ? "停用" : "啟用"}</button><button class="secondary" data-delete-channel="${c.id}">刪除來源</button></div></div>`).join("") : '<p class="muted">尚未設定頻道。新增後會依排程掃描新影片。</p>'}</section><section class="panel"><h2>最近掃描</h2>${history.scans.map((v) => `<div class="data-row"><div>${status(v.status)} <small>${esc(v.started_at)}</small><p>${esc(v.error || "")}</p></div><span>發現 ${v.discovered ?? "—"}／加入 ${v.queued ?? "—"}</span></div>`).join("") || '<p class="muted">尚無掃描紀錄。</p>'}</section>`;
  const byID = (id) => data.channels.find((c) => c.id === id);
  $("#channel-form").onsubmit = (e) => {
    e.preventDefault();
    action(e.submitter, async () => {
      const f = formData(e.target),
        id = f.id;
      const body = {
        ...f,
        keywords: f.keywords
          .split(",")
          .map((x) => x.trim())
          .filter(Boolean),
        times: f.times.split(",").map((x) => x.trim()),
        weekdays: f.weekdays.split(",").map(Number),
        lookback_days: Number(f.lookback_days),
        scan_limit: Number(f.scan_limit),
        enabled: id ? byID(id).enabled : true,
      };
      delete body.id;
      await api("/api/channels" + (id ? "/" + id : ""), {
        method: id ? "PUT" : "POST",
        body: JSON.stringify(body),
      });
      await render();
      notice("頻道設定已儲存。");
    });
  };
  document.querySelectorAll("[data-scan]").forEach(
    (b) =>
      (b.onclick = () =>
        action(b, async () => {
          await api("/api/channels/" + b.dataset.scan + "/scan", {
            method: "POST",
          });
          notice("已開始掃描，完成後更新紀錄。");
        })),
  );
  document.querySelectorAll("[data-edit]").forEach(
    (b) =>
      (b.onclick = () => {
        const c = byID(b.dataset.edit);
        const form = $("#channel-form");
        Object.entries(c).forEach(([k, v]) => {
          const field = form.elements.namedItem(k);
          if (field) field.value = Array.isArray(v) ? v.join(",") : v;
        });
        form.scrollIntoView({ behavior: "smooth" });
      }),
  );
  document.querySelectorAll("[data-toggle]").forEach(
    (b) =>
      (b.onclick = () =>
        action(b, async () => {
          const c = byID(b.dataset.toggle);
          await api("/api/channels/" + c.id, {
            method: "PUT",
            body: JSON.stringify({ ...c, enabled: !c.enabled }),
          });
          render();
        })),
  );
  document.querySelectorAll("[data-delete-channel]").forEach(
    (b) =>
      (b.onclick = () =>
        action(b, async () => {
          await api("/api/channels/" + b.dataset.deleteChannel, {
            method: "DELETE",
          });
          render();
        })),
  );
}
async function nodes(token) {
  const data = await api("/api/nodes");
  if (token !== generation) return;
  $("#view").innerHTML =
    heading(
      "LOCAL ANALYSIS NODES",
      "模型留在 Mac，資料集中保存。",
      "節點主動連線領取工作。每個節點一次處理一部影片，模型設定會在手上工作結束後套用。",
    ) +
    `<form id="node-form" class="panel actions"><label style="flex:1">新增 Mac 節點<input name="name" placeholder="節點顯示名稱" required></label><button>產生註冊碼</button></form><section class="panel">${data.nodes.length ? data.nodes.map((n) => `<div class="data-row"><div><h3>${esc(n.name)}</h3><p>${status(n.enabled ? (n.online ? (n.capabilities.ready ? "complete" : "queued") : "離線") : "已停用")} ${esc(n.capabilities.reason || "等待節點註冊與心跳")}</p><p class="meta">${esc(n.capabilities.model || "尚無模型資訊")} · ${esc(n.capabilities.asr_model || "")}</p><p class="meta">最後連線 ${esc(n.last_seen || "尚未連線")} · 模型版本 ${n.applied_model_version}/${n.desired_model_version}</p></div><div class="actions"><button data-rotate="${n.id}" class="secondary">重新註冊</button><button data-enable="${n.id}" class="secondary">${n.enabled ? "停用" : "啟用"}</button><button data-model="${n.id}">模型設定</button></div></div>`).join("") : '<p class="muted">尚無分析節點。新增節點後，在 Apple Silicon Mac 完成註冊。</p>'}</section><section id="model-panel" class="panel" hidden></section>`;
  $("#node-form").onsubmit = (e) => {
    e.preventDefault();
    action(e.submitter, async () =>
      enrollment(
        await api("/api/nodes", {
          method: "POST",
          body: JSON.stringify(formData(e.target)),
        }),
      ),
    );
  };
  document
    .querySelectorAll("[data-rotate]")
    .forEach(
      (b) =>
        (b.onclick = () =>
          action(b, async () =>
            enrollment(
              await api("/api/nodes/" + b.dataset.rotate + "/enrollment", {
                method: "POST",
              }),
            ),
          )),
    );
  document.querySelectorAll("[data-enable]").forEach(
    (b) =>
      (b.onclick = () =>
        action(b, async () => {
          const n = data.nodes.find((n) => n.id === b.dataset.enable);
          await api("/api/nodes/" + n.id, {
            method: "PUT",
            body: JSON.stringify({ enabled: !n.enabled }),
          });
          render();
        })),
  );
  document.querySelectorAll("[data-model]").forEach(
    (b) =>
      (b.onclick = () =>
        action(b, async () => {
          const id = b.dataset.model,
            history = await api("/api/nodes/" + id + "/models/history");
          const panel = $("#model-panel");
          panel.hidden = false;
          panel.innerHTML = `<h2>模型設定</h2><p class="muted">沿用目前模型，或指定節點上的模型目錄。新設定不會中斷目前影片。</p><form id="models" class="form-grid">${["model", "whisper"].map((k) => `<label>${k === "model" ? "文字模型" : "語音模型"}<input name="${k}" placeholder="留空沿用目前模型；或填寫 Mac 上的絕對路徑"></label>`).join("")}<div class="full"><button>套用到後續影片</button></div></form><h3>設定紀錄</h3>${history.commands.map((c) => `<div class="data-row">v${c.version} · ${esc(c.status)}<small>${esc(c.detail)} · ${esc(c.requested_by)}</small></div>`).join("") || '<p class="muted">尚無設定變更。</p>'}`;
          $("#models").onsubmit = (e) => {
            e.preventDefault();
            action(e.submitter, async () => {
              const f = formData(e.target);
              const configuration = Object.fromEntries(
                ["model", "whisper"].map((k) => [
                  k,
                  f[k]
                    ? { source: "local", path: f[k] }
                    : { source: "current" },
                ]),
              );
              await api("/api/nodes/" + id + "/models", {
                method: "PUT",
                body: JSON.stringify({ configuration }),
              });
              notice("模型設定已送出；節點會在空閒時套用。");
            });
          };
          panel.scrollIntoView({ behavior: "smooth" });
        })),
  );
}
function enrollment(result) {
  $("#enrollment-code").textContent =
    `python scripts/register_node.py --server ${location.origin} \\\n  --node ${result.node_id} --code ${result.code} \\\n  --model /path/to/text-model --whisper /path/to/whisper-model`;
  $("#enrollment").showModal();
}
$("#close-dialog").onclick = () => {
  $("#enrollment-code").textContent = "";
  $("#enrollment").close();
};
window.addEventListener("hashchange", () => {
  if (location.pathname !== "/") {
    location.href = "/" + location.hash;
    return;
  }
  document.title = "PUMA TALKS｜對話研究室";
  render();
});
async function start() {
  try {
    identity = await api("/auth/me");
    $("#admin-nav").hidden = !identity.can_write;
    $("#archive-nav").hidden = !identity.authenticated;
    $("#account").innerHTML = identity.authenticated
      ? `<span class="email">${esc(identity.user.email)}</span> <button id="logout" class="secondary">登出</button>`
      : identity.login_available
        ? '<a class="button" href="/auth/google/login">Google 登入</a>'
        : "<span>公開閱讀</span>";
    if ($("#logout"))
      $("#logout").onclick = (e) =>
        action(e.currentTarget, async () => {
          await api("/auth/logout", { method: "POST" });
          location.href = "/";
        });
    await render();
  } catch (e) {
    notice(e.message, true);
  }
}
setInterval(async () => {
  if (
    document.hidden ||
    !currentVideo ||
    currentVideo.status === "complete" ||
    $("#enrollment").open
  )
    return;
  try {
    const v = await api("/api/videos/" + currentVideo.id);
    if (!currentVideo || v.id !== currentVideo.id) return;
    currentVideo = v;
    const el = $("#job-status");
    if (el)
      el.innerHTML = `<p>${status(v.status)} ${esc(v.stage)} ${esc(v.error || "")}</p>`;
    if (v.status === "complete") showTab();
  } catch {}
}, 5000);
start();

async function archive(token) {
  if (!identity.authenticated) {
    $("#view").innerHTML = '<p class="empty">請先登入後下載原始資料。</p>';
    return;
  }
  const data = await api("/api/archive");
  if (token !== generation) return;
  $("#view").innerHTML =
    heading(
      "SOURCE LIBRARY",
      "每一份整理，都保留來源。",
      "逐字稿、原始資料及處理檔案；舊收錄內容保留原有 JSON，未補造未留存的音訊或影片。",
    ) +
    '<div class="filters"><input id="archive-search" type="search" placeholder="搜尋影片或檔名" aria-label="搜尋原始資料"></div><div id="archive-list"></div>';
  const draw = () => {
    const q = $("#archive-search").value.toLowerCase();
    $("#archive-list").innerHTML =
      data.videos
        .filter((v) => JSON.stringify(v).toLowerCase().includes(q))
        .map(
          (v) =>
            '<article class="panel"><h2>' +
            esc(v.title) +
            "</h2>" +
            v.files
              .map(
                (f) =>
                  '<div class="data-row"><a href="/api/videos/' +
                  encodeURIComponent(v.id) +
                  "/files/" +
                  f.path.split("/").map(encodeURIComponent).join("/") +
                  '">' +
                  esc(f.path) +
                  "</a><small>" +
                  count(f.bytes) +
                  " bytes</small></div>",
              )
              .join("") +
            "</article>",
        )
        .join("") || '<p class="empty">找不到原始檔案。</p>';
  };
  $("#archive-search").oninput = draw;
  draw();
}
