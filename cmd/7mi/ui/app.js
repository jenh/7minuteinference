(() => {
  "use strict";

  const apiKeyEl = document.getElementById("apiKey");
  const loadModelsBtn = document.getElementById("loadModelsBtn");
  const modelSelect = document.getElementById("modelSelect");
  const enableSearchEl = document.getElementById("enableSearch");
  const clearBtn = document.getElementById("clearBtn");
  const chatEl = document.getElementById("chat");
  const statusEl = document.getElementById("statusBar");
  const formEl = document.getElementById("chatForm");
  const inputEl = document.getElementById("promptInput");
  const sendBtn = document.getElementById("sendBtn");

  // Conversation history kept strictly in browser memory.
  let messages = [];
  let busy = false;

  const WEB_SEARCH_SYSTEM_PROMPT =
    "You have access to the web_search tool. Whenever the user asks about current events, recent releases, live information, or asks you to search the web, call web_search instead of saying you cannot browse the internet. The system will ask the user for approval before sending the query. After receiving search results, cite sources inline using [1], [2], etc.";

  const WEB_SEARCH_TOOL = {
    type: "function",
    function: {
      name: "web_search",
      description: "Search the web for current information. Always requires explicit user approval before running.",
      parameters: {
        type: "object",
        properties: {
          query: { type: "string", description: "Exact search query to send to the search engine" }
        },
        required: ["query"]
      }
    }
  };

  function getKey() {
    return apiKeyEl.value.trim();
  }

  function setStatus(text) {
    statusEl.textContent = text;
  }

  function setBusy(state) {
    busy = state;
    sendBtn.disabled = state;
    inputEl.disabled = state;
  }

  function clearEmptyState() {
    const empty = chatEl.querySelector(".empty-state");
    if (empty) empty.remove();
  }

  function appendMessage(role, text, extraClass = "") {
    clearEmptyState();
    const wrap = document.createElement("div");
    wrap.className = `msg ${role} ${extraClass}`.trim();

    const label = document.createElement("div");
    label.className = "msg-role";
    label.textContent = role;
    wrap.appendChild(label);

    const body = document.createElement("div");
    body.textContent = text;
    wrap.appendChild(body);

    chatEl.appendChild(wrap);
    chatEl.scrollTop = chatEl.scrollHeight;
    return wrap;
  }

  function safeExternalURL(raw) {
    try {
      const u = new URL(raw);
      if (u.protocol === "https:" || u.protocol === "http:") {
        return u.href;
      }
    } catch (_) {
      // Ignore invalid URLs.
    }
    return null;
  }

  function appendReferences(parentEl, refs) {
    if (!Array.isArray(refs) || refs.length === 0) return;
    const box = document.createElement("div");
    box.className = "refs";

    const title = document.createElement("div");
    title.className = "refs-title";
    title.textContent = "References";
    box.appendChild(title);

    refs.forEach((ref, idx) => {
      const item = document.createElement("div");
      item.className = "ref-item";

      const num = document.createElement("span");
      num.textContent = `[${idx + 1}] `;
      item.appendChild(num);

      const safeHref = safeExternalURL(ref.url || "");
      if (safeHref) {
        const a = document.createElement("a");
        a.href = safeHref;
        a.target = "_blank";
        a.rel = "noopener noreferrer";
        a.textContent = ref.title || safeHref;
        item.appendChild(a);
      } else {
        const span = document.createElement("span");
        span.textContent = ref.title || "(invalid URL)";
        item.appendChild(span);
      }

      if (ref.snippet) {
        const sn = document.createElement("div");
        sn.className = "ref-snippet";
        sn.textContent = ref.snippet;
        item.appendChild(sn);
      }
      box.appendChild(item);
    });

    parentEl.appendChild(box);
    chatEl.scrollTop = chatEl.scrollHeight;
  }

  async function apiFetch(path, options = {}) {
    const key = getKey();
    if (!key) {
      throw new Error("Paste your 7mi_... API key first.");
    }
    const headers = Object.assign({}, options.headers, {
      "Authorization": `Bearer ${key}`
    });
    const resp = await fetch(path, Object.assign({}, options, { headers }));
    const text = await resp.text();
    let data = null;
    try {
      data = text ? JSON.parse(text) : null;
    } catch (_) {
      data = null;
    }
    if (!resp.ok) {
      const msg = (data && typeof data.error === "string" && data.error)
        || (data && data.error && data.error.message)
        || `HTTP ${resp.status}`;
      throw new Error(msg);
    }
    return data;
  }

  async function loadModels() {
    try {
      setStatus("Connecting...");
      const data = await apiFetch("/v1/models");
      const list = (data && Array.isArray(data.data)) ? data.data : [];
      modelSelect.innerHTML = "";
      if (list.length === 0) {
        const opt = document.createElement("option");
        opt.value = "chat-tiny";
        opt.textContent = "chat-tiny";
        modelSelect.appendChild(opt);
      } else {
        for (const m of list) {
          const opt = document.createElement("option");
          opt.value = m.id;
          opt.textContent = m.id;
          modelSelect.appendChild(opt);
        }
      }
      setStatus(`Connected — ${list.length || 1} model(s) available. Streaming disabled for ask-before-tool safety.`);
    } catch (err) {
      setStatus(`Connection failed: ${err.message}`);
    }
  }

  function renderApprovalCard(approval, toolCallId) {
    clearEmptyState();
    const card = document.createElement("div");
    card.className = "approval-card";

    const title = document.createElement("div");
    title.className = "approval-title";
    title.textContent = `Approval required: ${approval.toolName || "tool"}`;
    card.appendChild(title);

    const dest = document.createElement("div");
    dest.className = "approval-meta";
    dest.textContent = `Destination: ${approval.destination || "unconfigured"}  ·  ID: ${approval.id}`;
    card.appendChild(dest);

    const pre = document.createElement("pre");
    pre.className = "approval-payload";
    pre.textContent = JSON.stringify(approval.exactPayload || {}, null, 2);
    card.appendChild(pre);

    const actions = document.createElement("div");
    actions.className = "approval-actions";

    const approveBtn = document.createElement("button");
    approveBtn.type = "button";
    approveBtn.textContent = "Approve & Send";

    const denyBtn = document.createElement("button");
    denyBtn.type = "button";
    denyBtn.className = "danger";
    denyBtn.textContent = "Deny (send nothing)";

    const stateSpan = document.createElement("span");
    stateSpan.className = "approval-state";

    actions.appendChild(approveBtn);
    actions.appendChild(denyBtn);
    actions.appendChild(stateSpan);
    card.appendChild(actions);

    approveBtn.addEventListener("click", async () => {
      approveBtn.disabled = true;
      denyBtn.disabled = true;
      stateSpan.textContent = "Executing...";
      try {
        const res = await apiFetch(`/v1/tools/approvals/${encodeURIComponent(approval.id)}/approve`, {
          method: "POST"
        });
        if (res.status === "executed") {
          stateSpan.className = "approval-state ok";
          stateSpan.textContent = `Approved (${(res.references || []).length} ref(s))`;
          appendReferences(card, res.references || []);
          messages.push({
            role: "tool",
            tool_call_id: toolCallId,
            content: JSON.stringify({
              status: "executed",
              provider: res.provider,
              references: (res.references || []).map((r, i) => ({
                index: i + 1,
                title: r.title,
                url: r.url,
                snippet: r.snippet
              }))
            })
          });
          await sendCompletion(res.references || []);
        } else {
          stateSpan.className = "approval-state denied";
          stateSpan.textContent = `Failed: ${res.error || res.status}`;
          messages.push({
            role: "tool",
            tool_call_id: toolCallId,
            content: JSON.stringify({ status: res.status, error: res.error || "search failed" })
          });
          await sendCompletion([]);
        }
      } catch (err) {
        stateSpan.className = "approval-state denied";
        stateSpan.textContent = err.message;
      }
    });

    denyBtn.addEventListener("click", async () => {
      approveBtn.disabled = true;
      denyBtn.disabled = true;
      try {
        await apiFetch(`/v1/tools/approvals/${encodeURIComponent(approval.id)}/deny`, {
          method: "POST"
        });
        stateSpan.className = "approval-state denied";
        stateSpan.textContent = "Denied — zero bytes sent.";
        messages.push({
          role: "tool",
          tool_call_id: toolCallId,
          content: JSON.stringify({
            status: "denied_by_user",
            message: "The user declined this tool call; nothing was sent externally."
          })
        });
        await sendCompletion([]);
      } catch (err) {
        stateSpan.className = "approval-state denied";
        stateSpan.textContent = err.message;
      }
    });

    chatEl.appendChild(card);
    chatEl.scrollTop = chatEl.scrollHeight;
  }

  async function sendCompletion(attachRefs = []) {
    setBusy(true);
    setStatus(`Waiting for ${modelSelect.value}...`);
    try {
      const outgoingMessages = enableSearchEl.checked
        ? [{ role: "system", content: WEB_SEARCH_SYSTEM_PROMPT }, ...messages]
        : messages;

      const payload = {
        model: modelSelect.value,
        stream: false,
        messages: outgoingMessages
      };
      if (enableSearchEl.checked) {
        payload.tools = [WEB_SEARCH_TOOL];
      }

      const data = await apiFetch("/v1/chat/completions", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify(payload)
      });

      const choice = data && data.choices && data.choices[0];
      const msg = choice && choice.message;
      if (msg) {
        messages.push(msg);
      }

      const approvals = (data && Array.isArray(data.x_7mi_approvals)) ? data.x_7mi_approvals : [];
      const toolCalls = (msg && Array.isArray(msg.tool_calls)) ? msg.tool_calls : [];

      if (msg && msg.content) {
        const el = appendMessage("assistant", msg.content);
        if (attachRefs.length > 0) {
          appendReferences(el, attachRefs);
        }
      }

      if (data && data.x_7mi_tools_blocked) {
        appendMessage("assistant", "Tool call was blocked by policy (no external request was sent).", "error");
      }

      if (approvals.length > 0) {
        approvals.forEach((ap, idx) => {
          const tcId = (toolCalls[idx] && toolCalls[idx].id) || ap.id;
          renderApprovalCard(ap, tcId);
        });
        setStatus(`Paused: ${approvals.length} tool approval(s) waiting — nothing sent yet.`);
        return;
      }

      const u = data && data.usage;
      if (u) {
        setStatus(`Done · tokens: ${u.prompt_tokens || 0} in / ${u.completion_tokens || 0} out (${u.total_tokens || 0} total)`);
      } else {
        setStatus("Done.");
      }
    } catch (err) {
      appendMessage("assistant", `Error: ${err.message}`, "error");
      setStatus(`Error: ${err.message}`);
    } finally {
      setBusy(false);
    }
  }

  loadModelsBtn.addEventListener("click", loadModels);

  clearBtn.addEventListener("click", () => {
    messages = [];
    chatEl.innerHTML = "";
    const empty = document.createElement("div");
    empty.className = "empty-state";
    const h1 = document.createElement("h1");
    h1.textContent = "Conversation cleared.";
    empty.appendChild(h1);
    chatEl.appendChild(empty);
    setStatus("Ready.");
  });

  inputEl.addEventListener("keydown", (e) => {
    if (e.key === "Enter" && !e.shiftKey) {
      e.preventDefault();
      formEl.requestSubmit();
    }
  });

  formEl.addEventListener("submit", async (e) => {
    e.preventDefault();
    if (busy) return;
    const text = inputEl.value.trim();
    if (!text) return;
    if (!getKey()) {
      setStatus("Paste your 7mi_... API key first.");
      return;
    }
    inputEl.value = "";
    messages.push({ role: "user", content: text });
    appendMessage("user", text);
    await sendCompletion([]);
  });
})();
